# Usage:
#
# 1. Create and activate virtual environment: `cd scripts && python3 -m venv .venv && source .venv/bin/activate`
# 2. Install requests: `pip3 install requests`
# 3. Set your identity header: `export IDENTITY_HEADER=<identity_header>`
# 4. Run: `python3 uploads.py upload <repo_uuid> <rpm1 rpm2 ...> --api <public | internal>`
#
# The "upload" is optional: `uploads.py <repo_uuid> <rpm1 rpm2 ...>` means the same thing.
#
# Simulating a Copr build:
#
#   python3 uploads.py copr-upload @nvidia/cuda/rhel-9-x86_64 foo.rpm
#
# uploads the rpms straight into the Copr project's repository in Pulp's Copr domain
# (clients.pulp.copr_domain, default cs-partner), publishes the new version the way Copr
# does, and sends a copr.build.end message to the Copr topic. The whole ingest path
# (consumer -> snapshot task -> repository) then runs against rpms you picked, instead of
# the fixtures 'make copr-pulp-setup' builds by syncing a remote. The domain, repository
# and distribution are created when they don't exist yet, so the first build of a project
# works the same as the tenth.
#
# No identity header is needed: nothing goes through the content-sources API. Pulp and
# Kafka are reached the way scripts/copr/create_repo.sh and 'make copr-send' reach them:
#
#   PULP_URL                 default https://localhost:8443
#   PULP_USER/PULP_PASS      default admin/password, used when PULP_CLIENT_CERT is unset
#   PULP_CLIENT_CERT/_KEY    cert auth, with PULP_CA_CERT for the CA
#   COPR_TOPIC               default copr.build.events, produced to with 'make kafka-produce-message'
#
# copr-upload options:
#
#   --copr-build-id 1234   the build id in the message (default: a unique, increasing number)
#   --copr-status 0        report an unsuccessful build (default 1, succeeded)
#   --cloudevent           wrap the build data in a CloudEvent. Without it the message is the
#                          one Copr's MsgBusKafka sends: the build data on its own, with the
#                          event type in a "topic: copr.build.end" record header
#   --copr-domain NAME     override the Pulp domain (default: clients.pulp.copr_domain)
#   --topic NAME           override the Kafka topic (default: $COPR_TOPIC)
#   --no-event             do the Pulp half and print the publication, don't send the message
#
# The debugging options below work for copr-upload too, against Pulp's own upload API, and
# --no-add stops before the rpms are added to the repository (so nothing is published or sent).
#
# See docs/workflows/partner_repositories/testing-copr-ingestion.md
#
# Debugging options:
#
#   --split 4              split each rpm into 4 chunks, working out the chunk size
#   --chunk-size 1M        or set the chunk size yourself (default 6M)
#   --chunks 0,1,1,2       upload an explicit sequence of chunks, by index. Ranges
#                          ("0-3") and "all" are supported. Repeating an index
#                          uploads the same chunk twice.
#   --no-add               stop after uploading chunks, don't touch the repository
#   --resumable            set resumable=true when creating the upload (public API)
#   --keep-chunks          keep chunk files after upload (default: delete them)
#   -v                     print each API call as a curl command you can copy-paste
#
# Each run writes its chunks to a temp directory and prints the path. By default they
# are deleted after the upload completes; use --keep-chunks to inspect them afterwards.
#
# For example, to split an rpm into 4 chunks and upload the first two twice, to see
# what the API does, without adding anything to a repository:
#
#   python3 uploads.py <repo_uuid> foo.rpm --split 4 --chunks 0,0,1,1,2,3 --no-add -v

import argparse
import hashlib
import io
import json as jsonlib
import math
import os
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import time
import uuid
from urllib.parse import quote

import requests

BASE_URL = 'http://localhost:8000/api/content-sources/v1.0'
# only the content-sources APIs need it, --send-build-event talks to Pulp and Kafka
IDENTITY_HEADER = os.environ.get('IDENTITY_HEADER')
# 'public' and 'internal' are the content-sources APIs, 'pulp' is Pulp itself (--send-build-event)
API = 'public'
VERBOSITY = False

# error messages in chunk summary are trimmed to this many characters
TRUNCATE_AT = 200

# how many bytes to flip when corrupting a chunk with --corrupt
CORRUPTION_BYTE_COUNT = 100

# --- Copr simulation ---------------------------------------------------------------------
#
# These mirror scripts/copr/create_repo.sh, which sets Pulp up the same way for the committed
# fixtures. Both have to agree with the app: the domain is clients.pulp.copr_domain, and the
# repository naming is what Copr itself uses, since the app resolves a build by its publication.

PULP_URL = os.environ.get('PULP_URL', 'https://localhost:8443').rstrip('/')
PULP_API_ROOT = '/api/pulp'
# the Pulp domain the app reads Copr builds from, filled in by resolve_copr_domain()
COPR_DOMAIN = None
# the event type the consumer acts on (BuildEndEventType in pkg/copr_ingest/build_event_handler.go)
COPR_EVENT_TYPE = 'copr.build.end'
DEFAULT_COPR_DOMAIN = 'cs-partner'
DEFAULT_COPR_TOPIC = 'copr.build.events'

# how long to wait for a Pulp task, in seconds, polling once a second
PULP_TASK_TIMEOUT = 300


class UsageError(ValueError):
    # raised for bad input discovered once a file is open, reported as a usage
    # error rather than a traceback
    pass


def sanitize(input):
    if not re.match(r'^[a-zA-Z0-9/.\-_ ]+$', input) and not re.match(r'[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}', input):
        raise ValueError(f'Invalid input: {input}')
    return input


def parse_size(value):
    # parse a size such as "6M", "500K" or "1048576" into bytes
    match = re.match(r'^(\d+)([KMG]?)$', value.strip(), re.IGNORECASE)
    if not match:
        raise argparse.ArgumentTypeError(f'invalid size: {value} (expected e.g. 1048576, 500K or 6M)')
    multiplier = {'': 1, 'k': 1024, 'm': 1024 ** 2, 'g': 1024 ** 3}[match.group(2).lower()]
    size = int(match.group(1)) * multiplier
    if size <= 0:
        raise argparse.ArgumentTypeError('size must be greater than 0')
    return size


def positive_int(value):
    if not value.isdigit() or int(value) <= 0:
        raise argparse.ArgumentTypeError(f'invalid count: {value} (expected a positive integer)')
    return int(value)


def parse_chunk_spec(spec, total_chunks):
    # parse "0,1,1,2" or "0-3" or "all" into an ordered list of chunk indexes
    if spec is None or spec.strip().lower() == 'all':
        return list(range(total_chunks))

    indexes = []
    for part in spec.split(','):
        part = part.strip()
        if not part:
            continue
        range_match = re.match(r'^(\d+)-(\d+)$', part)
        if range_match:
            start, end = int(range_match.group(1)), int(range_match.group(2))
            if start > end:
                raise UsageError(f'invalid chunk range: {part}')
            indexes += list(range(start, end + 1))
        elif part.isdigit():
            indexes += [int(part)]
        else:
            raise UsageError(f'invalid chunk spec: {part}')

    for index in indexes:
        if index >= total_chunks:
            raise UsageError(f'chunk {index} is out of range, the file has {total_chunks} chunk(s) (0-{total_chunks - 1})')

    if not indexes:
        raise UsageError('no chunks selected')

    return indexes


def read_chunk(rpm_file, index, chunk_size, chunk_dir):
    # read a single chunk of the rpm and write it into the run's temp directory, so that
    # it can be inspected or re-sent by hand afterwards. Returns offset, contents and path
    rpm_file = sanitize(rpm_file)
    offset = index * chunk_size
    with open(rpm_file, 'rb') as f:
        f.seek(offset)
        data = f.read(chunk_size)

    path = os.path.join(chunk_dir, f'chunk.{index}')
    with open(path, 'wb') as f:
        f.write(data)

    return offset, data, path


def generate_checksum(rpm_file):
    # generate the checksum for the rpm
    sha256_hash = hashlib.sha256()
    rpm_file = sanitize(rpm_file)
    with open(rpm_file, 'rb') as f:
        for byte_block in iter(lambda: f.read(4096), b''):
            sha256_hash.update(byte_block)
    return sha256_hash.hexdigest()


def checksum_bytes(data):
    return hashlib.sha256(data).hexdigest()


def oneline(text):
    return ' '.join(text.split())


def truncate(text):
    if len(text) > TRUNCATE_AT:
        return text[:TRUNCATE_AT] + '...'
    return text


def curl_command(method, url, headers, json_body=None, form=None, curl_file=None, curl_extra=()):
    # build a copy-pasteable curl equivalent of a request
    parts = [f'curl -X {method} {shlex.quote(url)}']
    parts += list(curl_extra)
    for key, value in headers.items():
        if key == 'x-rh-identity':
            parts += ['-H "x-rh-identity: $IDENTITY_HEADER"']
        else:
            parts += [f'-H {shlex.quote(f"{key}: {value}")}']
    if json_body is not None:
        parts += [f'-d {shlex.quote(jsonlib.dumps(json_body))}']
    if curl_file is not None:
        parts += [f'-F file=@{shlex.quote(curl_file)}']
    for key, value in (form or {}).items():
        parts += [f'-F {shlex.quote(f"{key}={value}")}']
    return (' \\\n  ').join(parts).split('\n')


def log_request(method, url, headers, json_body, form, curl_file, base, curl_extra=()):
    if not VERBOSITY:
        return

    path = url[len(base):] if base and url.startswith(base) else url
    print(f'# {method} {path}')
    for line in curl_command(method, url, headers, json_body, form, curl_file, curl_extra):
        print(line)


def log_response(response, elapsed_ms):
    if not VERBOSITY:
        return

    body = response.text or ''
    print(f'# => {response.status_code} ({elapsed_ms:.0f}ms)')
    if body:
        try:
            body = jsonlib.dumps(response.json(), indent=2)
        except ValueError:
            pass
        print(body)
    print()


def send_request(method, url, headers, json_body=None, form=None, file_part=None,
                 expect_ok=True, curl_file=None, curl_extra=(), request_kwargs=None, base=''):
    # every request goes through here, so that --verbose can report on all of them
    files = None
    if file_part is not None:
        file_name, file_data = file_part
        files = {'file': (file_name, io.BytesIO(file_data))}

    log_request(method, url, headers, json_body, form, curl_file, base, curl_extra)

    start = time.monotonic()
    response = requests.request(method, url, headers=headers, json=json_body, data=form,
                                files=files, **(request_kwargs or {}))
    log_response(response, (time.monotonic() - start) * 1000)

    if expect_ok:
        response.raise_for_status()
    return response


def api_request(method, path, json_body=None, form=None, file_part=None, extra_headers=None,
                expect_ok=True, curl_file=None):
    # a call to the content-sources API, authenticated with the identity header
    if not IDENTITY_HEADER:
        raise UsageError('set IDENTITY_HEADER to call the content-sources API, see the usage at the top of this file')

    headers = {'x-rh-identity': IDENTITY_HEADER}
    if json_body is not None:
        headers['Content-Type'] = 'application/json'
    if extra_headers:
        headers.update(extra_headers)

    return send_request(method, f'{BASE_URL}{path}', headers, json_body, form, file_part,
                        expect_ok, curl_file, base=BASE_URL)


def pulp_auth():
    # cert auth whenever PULP_CLIENT_CERT is set, basic auth otherwise, as create_repo.sh does.
    # Returns the requests keyword arguments and the equivalent curl arguments, which name the
    # environment variables rather than print a password.
    client_cert = os.environ.get('PULP_CLIENT_CERT')
    ca_cert = os.environ.get('PULP_CA_CERT')

    # the compose Pulp serves a self-signed certificate, so verification is off unless a CA is given
    kwargs = {'verify': ca_cert or False}
    if ca_cert:
        curl_extra = ['--cacert "$PULP_CA_CERT"']
    else:
        curl_extra = ['-k']
        requests.packages.urllib3.disable_warnings()  # not verifying is the point, don't say so once a request

    if client_cert:
        client_key = os.environ.get('PULP_CLIENT_KEY')
        kwargs['cert'] = (client_cert, client_key) if client_key else client_cert
        curl_extra += ['--cert "$PULP_CLIENT_CERT"']
        if client_key:
            curl_extra += ['--key "$PULP_CLIENT_KEY"']
    else:
        kwargs['auth'] = (os.environ.get('PULP_USER', 'admin'), os.environ.get('PULP_PASS', 'password'))
        # the same defaults, so the printed curl works whether or not they are set
        curl_extra += ['-u "${PULP_USER:-admin}:${PULP_PASS:-password}"']

    return kwargs, curl_extra


def pulp_request(method, path, json_body=None, form=None, file_part=None, extra_headers=None,
                 expect_ok=True, curl_file=None):
    # a call to Pulp itself, the way Copr makes them: no content-sources in the way
    headers = {}
    if json_body is not None:
        headers['Content-Type'] = 'application/json'
    if extra_headers:
        headers.update(extra_headers)

    kwargs, curl_extra = pulp_auth()
    return send_request(method, f'{PULP_URL}{path}', headers, json_body, form, file_part,
                        expect_ok, curl_file, curl_extra=curl_extra, request_kwargs=kwargs,
                        base=PULP_URL)


def pulp_path(*parts):
    # a path under the Copr domain, e.g. pulp_path('repositories/rpm/rpm/')
    return f'{PULP_API_ROOT}/{COPR_DOMAIN}/api/v3/' + ''.join(parts)


def pulp_find_href(path):
    # look a resource up by a filtered list call, returning its href or None
    results = pulp_request('GET', path).json()['results']
    return results[0]['pulp_href'] if results else None


def wait_for_task(task_href, what):
    # poll a Pulp task until it finishes, returning the resources it created
    deadline = time.monotonic() + PULP_TASK_TIMEOUT
    while True:
        task = pulp_request('GET', sanitize(task_href)).json()
        state = task['state']
        if state == 'completed':
            return task.get('created_resources') or []
        if state in ('failed', 'canceled', 'canceling', 'skipped'):
            error = task.get('error') or {}
            raise RuntimeError(f'{what}: pulp task {state}: {error.get("description") or error}')
        if time.monotonic() > deadline:
            raise RuntimeError(f'{what}: pulp task still {state} after {PULP_TASK_TIMEOUT}s: {task_href}')
        time.sleep(1)


def created_href(resources, kind, what):
    # pick the created resource of a kind out of a finished task, e.g. 'publications/rpm/rpm'
    hrefs = [href for href in resources if kind in href]
    if not hrefs:
        raise RuntimeError(f'{what}: the pulp task created no {kind}, only {resources or "nothing"}')
    return hrefs[0]


def create_upload(size, chunk_size, rpm_sha256, resumable):
    # create the upload
    data = {'size': size, 'chunk_size': chunk_size, 'sha256': rpm_sha256}
    if API == 'public':
        if resumable:
            data['resumable'] = True
        response = api_request('POST', '/repositories/uploads/', json_body=data)
        body = response.json()
        if body.get('artifact_href'):
            print(f'existing artifact: {body["artifact_href"]}')
        if body.get('completed_checksums'):
            print(f'completed checksums: {body["completed_checksums"]}')
        print("upload: " + body['upload_uuid'])
        return body['upload_uuid']
    elif API == 'internal':
        response = api_request('POST', '/pulp/uploads/', json_body=data)
        print("upload: " + response.json()['pulp_href'])
        return response.json()['pulp_href']
    elif API == 'pulp':
        # Pulp's own upload API only takes the size, the rest is checked chunk by chunk
        response = pulp_request('POST', pulp_path('uploads/'), json_body={'size': size})
        print("upload: " + response.json()['pulp_href'])
        return response.json()['pulp_href']


def upload_chunk(upload_id, chunk_index, offset, data, chunk_path, sha256, expect_ok=True, wrong_offset=None):
    # upload a chunk
    actual_offset = wrong_offset if wrong_offset is not None else offset
    final_byte = actual_offset + len(data) - 1
    headers = {'Content-Range': f'bytes {actual_offset}-{final_byte}/*'}
    form = {'sha256': sha256}
    file_part = (f'chunk.{chunk_index}', data)

    if wrong_offset is not None:
        print(f'!!! WRONG OFFSET for chunk {chunk_index}: using bytes {actual_offset}-{final_byte} instead of {offset}-{offset + len(data) - 1}')

    if API == 'public':
        upload_uuid = sanitize(upload_id)
        return api_request('POST', f'/repositories/uploads/{upload_uuid}/upload_chunk/',
                           form=form, file_part=file_part, extra_headers=headers,
                           expect_ok=expect_ok, curl_file=chunk_path)
    if API == 'internal':
        upload_id = sanitize(upload_id)
        return api_request('PUT', f'/pulp/uploads/{upload_id}',
                           form=form, file_part=file_part, extra_headers=headers,
                           expect_ok=expect_ok, curl_file=chunk_path)
    if API == 'pulp':
        # upload_id is a full Pulp href here, not a uuid
        return pulp_request('PUT', sanitize(upload_id),
                            form=form, file_part=file_part, extra_headers=headers,
                            expect_ok=expect_ok, curl_file=chunk_path)


def commit_upload(upload_href, sha256):
    # commit the upload
    data = {'sha256': sha256}
    upload_href = sanitize(upload_href)
    response = api_request('POST', f'/pulp/uploads/{upload_href}', json_body=data)
    return response.json()['task']


def get_artifact_href(task_href):
    # get either the artifact href or error from the task kicked off by the upload commit
    task_href = sanitize(task_href)
    while True:
        response = api_request('GET', f'/pulp/tasks/{task_href}')
        if not response.json()['state'] == 'completed' and not response.json()['state'] == 'failed':
            time.sleep(1)
            continue
        else:
            break
    if len(response.json()['created_resources']) == 0:
        raise ValueError(response.json()['error'])
    return response.json()['created_resources'][0]


def addArtifactsToRepository(repoUUID, artifacts):
    data = {
           'artifacts': []
    }
    for artifact in artifacts:
        data["artifacts"] += [{"href":artifact[1], "sha256": artifact[0]}]
    api_request('POST', f'/repositories/{repoUUID}/add_uploads/', json_body=data)


def addUploadsToRepository(repoUUID, uploads):
   data = {
           'uploads': []
   }
   for upload in uploads:
      if API == 'internal':
         data["uploads"] += [{"href":upload[1], "sha256": upload[0]}]
      elif API == 'public':
         data["uploads"] += [{"uuid":upload[1], "sha256": upload[0]}]

   api_request('POST', f'/repositories/{repoUUID}/add_uploads/', json_body=data)


def print_chunk_summary(results):
    print()
    print(f'{"idx":>4}  {"offset":>12}  {"len":>10}  {"sha256":10}  {"status":>6}  note')
    for result in results:
        print(f'{result["index"]:>4}  {result["offset"]:>12}  {result["length"]:>10}  '
              f'{result["sha256"][:8] + "..":10}  {result["status"]:>6}  {result["note"]}')
    print()


def chunk_size_for(rpm_size, chunk_size, split):
    # work out the chunk size, either from --chunk-size or by splitting the rpm --split ways
    if split is None:
        return chunk_size

    if rpm_size < split:
        raise UsageError(f'cannot split a {rpm_size} byte file into {split} chunks')

    size = math.ceil(rpm_size / split)

    # the count is ceil(size / chunk_size), which for very small files can skip over the
    # requested one: 5 bytes is 3 chunks at a chunk size of 2 and 5 chunks at 1, never 4
    actual = math.ceil(rpm_size / size)
    if actual != split:
        raise UsageError(f'cannot split a {rpm_size} byte file into {split} chunks, the closest is '
                         f'{actual}, use --chunk-size instead')

    return size


def corrupt_chunk(data, chunk_index, corrupt_chunks):
    # intentionally corrupt specific chunks for testing
    if corrupt_chunks and chunk_index in corrupt_chunks:
        corrupted = bytearray(data)
        # flip some bytes in the middle of the chunk
        mid = len(corrupted) // 2
        bytes_to_flip = min(CORRUPTION_BYTE_COUNT, len(corrupted) - mid)
        for i in range(bytes_to_flip):
            corrupted[mid + i] = (corrupted[mid + i] + 1) % 256
        print(f'!!! CORRUPTED chunk {chunk_index} (flipped {bytes_to_flip} bytes)')
        return bytes(corrupted)
    return data


def prepare_upload(rpm_file, chunk_size, split, resumable):
    # calculate sizes, generate checksum, create the upload, and prepare temp directory
    rpm_size = os.path.getsize(rpm_file)
    chunk_size = chunk_size_for(rpm_size, chunk_size, split)
    total_chunks = max(1, math.ceil(rpm_size / chunk_size))

    rpm_sha256 = generate_checksum(rpm_file)
    print(f'sha256 for rpm: {rpm_sha256}')

    print(f'rpm_size: {rpm_size}')
    print(f'chunk_size: {chunk_size} ({total_chunks} chunk(s))')
    upload_id = create_upload(rpm_size, chunk_size, rpm_sha256, resumable)
    print(f'upload href or uuid: {upload_id}')

    chunk_dir = tempfile.mkdtemp(prefix='uploads-')
    print(f'chunks: {chunk_dir}')

    return rpm_sha256, upload_id, chunk_dir, chunk_size, total_chunks


def upload_rpm(rpm_file, chunk_size, split, chunk_spec, resumable, debug_chunks, corrupt_chunks=None, wrong_offset_chunks=None):
    rpm_sha256, upload_id, chunk_dir, chunk_size, total_chunks = prepare_upload(
        rpm_file, chunk_size, split, resumable)

    chunk_indexes = parse_chunk_spec(chunk_spec, total_chunks)

    # convert wrong offset chunk positions to byte offsets
    wrong_offsets = None
    if wrong_offset_chunks:
        wrong_offsets = {}
        for chunk_idx, target_position in wrong_offset_chunks.items():
            if chunk_idx >= total_chunks:
                raise UsageError(f'wrong-offset chunk {chunk_idx} is out of range (file has {total_chunks} chunks: 0-{total_chunks-1})')
            if target_position >= total_chunks:
                raise UsageError(f'wrong-offset position {target_position} is out of range (file has {total_chunks} chunks: 0-{total_chunks-1})')
            target_offset = target_position * chunk_size
            wrong_offsets[chunk_idx] = target_offset

    # upload the chunks
    results = []
    attempted = set()
    succeeded = set()
    for chunk_index in chunk_indexes:
        offset, data, chunk_path = read_chunk(rpm_file, chunk_index, chunk_size, chunk_dir)

        # optionally corrupt the chunk data
        data = corrupt_chunk(data, chunk_index, corrupt_chunks)

        # save the potentially-corrupted chunk for inspection
        if corrupt_chunks and chunk_index in corrupt_chunks:
            corrupted_path = os.path.join(chunk_dir, f'chunk.{chunk_index}.corrupted')
            with open(corrupted_path, 'wb') as f:
                f.write(data)
            chunk_path = corrupted_path

        chunk_sha256 = checksum_bytes(data)
        # optionally use wrong offset for this chunk
        wrong_offset = wrong_offsets.get(chunk_index) if wrong_offsets else None
        # in chunk debugging mode a failing chunk is a result, not a reason to stop
        response = upload_chunk(upload_id, chunk_index, offset, data, chunk_path,
                                chunk_sha256, expect_ok=not debug_chunks, wrong_offset=wrong_offset)
        note = 'duplicate' if chunk_index in attempted else ''
        if response.ok:
            succeeded.add(chunk_index)
        else:
            note = (note + ' ' if note else '') + truncate(oneline(response.text))
        attempted.add(chunk_index)
        results += [{
            'index': chunk_index,
            'offset': offset,
            'length': len(data),
            'sha256': chunk_sha256,
            'status': response.status_code,
            'note': note,
        }]

    if debug_chunks or VERBOSITY:
        print_chunk_summary(results)

    failed = len([result for result in results if result['status'] >= 400])
    missing = sorted(set(range(total_chunks)) - succeeded)

    return rpm_sha256, upload_id, chunk_dir, failed, missing


# --- Copr simulation ---------------------------------------------------------------------
#
# Everything below stands in for Copr: it puts the rpms in Pulp the way a Copr build would,
# then announces the build on the topic the consumer reads, so content-sources does the rest.


def repo_root():
    return os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def config_copr_domain():
    # read clients.pulp.copr_domain out of configs/config.yaml, the way create_repo.sh does,
    # falling back to the example the config is copied from
    for name in ('config.yaml', 'config.yaml.example'):
        path = os.path.join(repo_root(), 'configs', name)
        if not os.path.isfile(path):
            continue
        with open(path) as f:
            for line in f:
                match = re.match(r'^\s*copr_domain:\s*["\']?([^"\'#\s]+)', line)
                if match:
                    return match.group(1)
    return None


def resolve_copr_domain(override):
    # the app's precedence, with the script's own overrides in front of it
    return (override or os.environ.get('COPR_DOMAIN') or os.environ.get('CLIENTS_PULP_COPR_DOMAIN')
            or config_copr_domain() or DEFAULT_COPR_DOMAIN)


def parse_copr_project(spec):
    # "@nvidia/cuda/rhel-9-x86_64" or "nvidia/cuda/rhel-9-x86_64" -> owner, project, chroot
    parts = spec.split('/')
    if len(parts) != 3 or not all(parts):
        raise UsageError(f'invalid Copr project {spec!r}, expected <owner>/<project>/<chroot>, '
                         'e.g. @nvidia/cuda/rhel-9-x86_64')
    owner, project, chroot = (sanitize(part.lstrip('@')) for part in parts)
    # Copr owners of groups keep their "@", and the message has to carry it: the app builds the
    # repository name and the catalog lookup key from owner + project
    return ('@' + owner if spec.startswith('@') else owner), project, chroot


def copr_repository_name(owner, project, chroot):
    # what create_repo.sh names them, e.g. "nvidia-cuda-rhel-9-x86_64"
    return f'{owner.lstrip("@")}-{project}-{chroot}'


def copr_base_path(owner, project, chroot):
    return f'{owner.lstrip("@")}/{project}/{chroot}'


def ensure_copr_domain():
    # the app creates the domain itself when it snapshots, but the upload needs it first
    href = pulp_find_href(f'{PULP_API_ROOT}/default/api/v3/domains/?name={quote(COPR_DOMAIN)}')
    if href:
        return href
    body = {
        'name': COPR_DOMAIN,
        'storage_class': 'pulpcore.app.models.storage.FileSystem',
        'storage_settings': {'location': f'/var/lib/pulp/{COPR_DOMAIN}/'},
        'pulp_labels': {'contentsources': 'true'},
    }
    href = pulp_request('POST', f'{PULP_API_ROOT}/default/api/v3/domains/', json_body=body).json()['pulp_href']
    print(f'created domain {COPR_DOMAIN}: {href}')
    return href


def ensure_copr_repository(name):
    href = pulp_find_href(pulp_path(f'repositories/rpm/rpm/?name={quote(name)}'))
    if href:
        return href, False
    href = pulp_request('POST', pulp_path('repositories/rpm/rpm/'),
                        json_body={'name': name}).json()['pulp_href']
    return href, True


def commit_pulp_upload(upload_href, sha256):
    # turn a finished upload into an artifact, as --finalize does through the internal API
    response = pulp_request('POST', f'{sanitize(upload_href)}commit/', json_body={'sha256': sha256})
    try:
        resources = wait_for_task(response.json()['task'], 'committing the upload')
    except RuntimeError as err:
        # Pulp stores an rpm once per domain, so committing the same one again is an error
        # rather than a no-op. An earlier build of it is just as good an artifact
        href = lookup_artifact(sha256)
        if not href or 'already exists' not in str(err):
            raise
        print(f'artifact already in the domain, reusing it: {href}')
        return href
    return created_href(resources, '/artifacts/', 'committing the upload')


def lookup_artifact(sha256):
    hrefs = pulp_request('GET', pulp_path(f'artifacts/?sha256={quote(sha256)}')).json()['results']
    return hrefs[0]['pulp_href'] if hrefs else None


def lookup_package(sha256):
    hrefs = pulp_request('GET', pulp_path(f'content/rpm/packages/?sha256={quote(sha256)}')).json()['results']
    return hrefs[0]['pulp_href'] if hrefs else None


def create_package(relative_path, sha256, upload_href=None, artifact_href=None):
    # make the rpm a content unit, from the upload itself or from the artifact --finalize made
    form = {'relative_path': relative_path}
    if artifact_href is not None:
        form['artifact'] = artifact_href
    else:
        form['upload'] = upload_href

    body = pulp_request('POST', pulp_path('content/rpm/packages/'), form=form).json()
    if 'task' not in body:
        # some versions return the content directly when an identical package is already stored
        return body['pulp_href']

    resources = wait_for_task(body['task'], f'adding {relative_path} to pulp')
    hrefs = [href for href in resources if '/content/rpm/packages/' in href]
    if hrefs:
        return hrefs[0]

    # the task can finish without creating anything when the package is already in the domain
    href = lookup_package(sha256)
    if not href:
        raise RuntimeError(f'pulp created no package for {relative_path} and none matches its checksum')
    return href


def add_packages_to_repository(repo_href, package_hrefs):
    # one build, one repository version, as Copr does with its batched add_and_remove
    response = pulp_request('POST', f'{sanitize(repo_href)}modify/',
                            json_body={'add_content_units': package_hrefs})
    wait_for_task(response.json()['task'], 'adding the packages to the repository')
    return pulp_request('GET', sanitize(repo_href)).json()['latest_version_href']


def ensure_publication(version_href):
    href = pulp_find_href(pulp_path(f'publications/rpm/rpm/?repository_version={quote(version_href, safe="")}'))
    if href:
        return href, False
    response = pulp_request('POST', pulp_path('publications/rpm/rpm/'),
                            json_body={'repository_version': version_href})
    resources = wait_for_task(response.json()['task'], 'publishing the repository version')
    return created_href(resources, '/publications/rpm/rpm/', 'publishing the repository version'), True


def ensure_distribution(name, base_path, publication_href):
    # Copr serves the latest publication at <owner>/<project>/<chroot>; content-sources doesn't
    # read it, but without it the repository can't be looked at with dnf or a browser
    href = pulp_find_href(pulp_path(f'distributions/rpm/rpm/?base_path={quote(base_path, safe="")}'))
    if href:
        response = pulp_request('PATCH', sanitize(href), json_body={'publication': publication_href})
    else:
        response = pulp_request('POST', pulp_path('distributions/rpm/rpm/'),
                                json_body={'name': name, 'base_path': base_path,
                                           'publication': publication_href})
    wait_for_task(response.json()['task'], 'pointing the distribution at the publication')


def rpm_name_version(rpm_file):
    # name and version-release out of a file name, only for the "pkg" and "version" fields a raw
    # Copr message carries; content-sources reads neither
    match = re.match(r'^(?P<name>.+)-(?P<version>[^-]+-[^-]+)\.[^.]+\.rpm$', os.path.basename(rpm_file))
    if not match:
        return os.path.basename(rpm_file)[:-len('.rpm')], 'unknown'
    return match.group('name'), match.group('version')


def build_end_event(owner, project, chroot, build_id, status, publication_href, package, raw):
    if raw:
        # what Copr's MsgBusKafka sends: the v1 message body, with the event type in a record
        # header. Copr nests the href under "pulp", but the consumer reads a top-level
        # publication_href (buildEndData in pkg/copr_ingest/build_event_handler.go), so send both
        name, version = package
        return {
            'user': owner,
            'copr': project,
            'owner': owner,
            'pkg': name,
            'build': build_id,
            'chroot': chroot,
            'version': version,
            'status': status,
            'what': f'build end: user:{owner} copr:{project} build:{build_id} pkg:{name} '
                    f'version:{version} ip:127.0.0.1 pid:{os.getpid()} status:{status}',
            'publication_href': publication_href,
            'pulp': {'publication_href': publication_href},
        }

    return {
        'specversion': '1.0',
        'id': str(uuid.uuid4()),
        'source': 'urn:content-sources:uploads.py',
        'type': COPR_EVENT_TYPE,
        'datacontenttype': 'application/json',
        'data': {
            'build': build_id,
            'owner': owner,
            'copr': project,
            'chroot': chroot,
            'status': status,
            'publication_href': publication_href,
        },
    }


def send_build_event(event, raw, topic, build_id):
    # produced by 'make kafka-produce-message', the same path 'make copr-send' takes, so the
    # broker, the key and the record headers are handled in one place
    with tempfile.NamedTemporaryFile('w', prefix=f'copr-build-{build_id}-', suffix='.json') as f:
        jsonlib.dump(event, f)
        f.flush()
        command = [
            os.environ.get('MAKE', 'make'), '--no-print-directory', 'kafka-produce-message',
            f'KAFKA_TOPIC={topic}',
            f'KAFKA_MESSAGE_FILE={f.name}',
            f'KAFKA_MESSAGE_KEY=copr-build-{build_id}',
            # a raw message is indistinguishable from any other json without it
            f'KAFKA_MESSAGE_HEADERS={"topic:" + COPR_EVENT_TYPE if raw else ""}',
        ]
        if VERBOSITY:
            print('# ' + ' '.join(shlex.quote(part) for part in command))
        subprocess.run(command, cwd=repo_root(), check=True)


def run_copr_build(args, project_spec, upload_ids):
    # the Pulp half of a Copr build: add the uploads to the project's repository, publish it,
    # serve it, and tell content-sources about it
    owner, project, chroot = project_spec
    name = copr_repository_name(owner, project, chroot)

    repo_href, created = ensure_copr_repository(name)
    print(f'copr repository {name}: {repo_href}' + (' (created)' if created else ''))

    package_hrefs = []
    for sha256, upload_id, rpm_file in upload_ids:
        if args.finalize:
            artifact_href = commit_pulp_upload(upload_id, sha256)
            print(f'artifact for {os.path.basename(rpm_file)}: {artifact_href}')
            package_href = create_package(os.path.basename(rpm_file), sha256, artifact_href=artifact_href)
        else:
            package_href = create_package(os.path.basename(rpm_file), sha256, upload_href=upload_id)
        print(f'package for {os.path.basename(rpm_file)}: {package_href}')
        package_hrefs += [package_href]

    version_href = add_packages_to_repository(repo_href, package_hrefs)
    print(f'repository version: {version_href}')

    publication_href, published = ensure_publication(version_href)
    print(f'publication: {publication_href}' + ('' if published else ' (already published)'))
    if not published:
        print('    the rpms were already in the repository, so this build adds no new version '
              'and content-sources will find it already snapshotted')

    ensure_distribution(name, copr_base_path(owner, project, chroot), publication_href)

    # Copr sends the build data on its own, so that's what this sends unless asked for a CloudEvent
    raw = not args.cloudevent
    build_id = args.copr_build_id if args.copr_build_id is not None else int(time.time())
    event = build_end_event(owner, project, chroot, build_id, args.copr_status,
                            publication_href, rpm_name_version(upload_ids[0][2]), raw)

    print()
    print(jsonlib.dumps(event, indent=2))
    print()

    if args.no_event:
        print(f'not sending the message, --no-event was given (build {build_id})')
        return 0

    topic = args.topic or os.environ.get('COPR_TOPIC') or DEFAULT_COPR_TOPIC
    send_build_event(event, raw, topic, build_id)
    print(f'build {build_id} of {owner}/{project} for {chroot} announced on {topic}')
    print('watch the consumer and the task worker for the snapshot, '
          'or run "make copr-status" for the committed offsets and ingest metrics')
    return 0


def build_parser():
    parser = argparse.ArgumentParser(
                        prog='uploads',
                        description='uploads rpms to content-sources-backend')

    # the options both subcommands take: how the file is chunked, and how much is reported
    shared = argparse.ArgumentParser(add_help=False)
    shared.add_argument('-f', '--finalize',
                        action='store_true',
                        help='finalize uploads before saving them')
    how_to_split = shared.add_mutually_exclusive_group()
    how_to_split.add_argument('--chunk-size', type=parse_size, default=6 * 1024 ** 2, metavar='SIZE',
                              help='size of each uploaded chunk, e.g. 500K or 6M (default: 6M)')
    how_to_split.add_argument('--split', type=positive_int, metavar='N',
                              help='split each rpm into N chunks, working out the chunk size for you')
    shared.add_argument('--chunks', metavar='SPEC',
                        help='upload only these chunk indexes, e.g. "0,1,1,2" or "0-3" or "all". '
                             'Repeat an index to upload the same chunk twice (default: all, in order)')
    shared.add_argument('--no-add', action='store_true',
                        help='stop after uploading the chunks, do not add anything to the repository')
    shared.add_argument('--corrupt', metavar='CHUNKS',
                        help='intentionally corrupt these chunk indexes, e.g. "0" or "1,2" (for testing)')
    shared.add_argument('--wrong-offset', metavar='MAPPING',
                        help='upload chunks at wrong positions, e.g. "1:2" uploads chunk 1 at chunk 2\'s position, or "0:1,1:0" swaps chunks 0 and 1')
    shared.add_argument('--keep-chunks', action='store_true',
                        help='keep chunk files after upload for inspection (default: delete them)')
    shared.add_argument('-v', '--verbose', action='store_true',
                        help='print each API call with headers, response, and a curl command to replay it')

    subcommands = parser.add_subparsers(dest='command', metavar='COMMAND')

    upload = subcommands.add_parser(
        'upload', parents=[shared], help='upload rpms to a repository through the content-sources API',
        description='Upload rpms to a content-sources repository. The default, so the command name '
                    'can be left out.')
    upload.add_argument('repo', metavar='REPO', help='the uuid of the repository to upload to')
    upload.add_argument('files', metavar='RPM', type=str, nargs='+',
                        help='One or more files to upload')
    upload.add_argument('--api', choices=['public', 'internal'], default='public',
                        help='specify whether to use the public or internal APIs (default: public)')
    upload.add_argument('--resumable', action='store_true',
                        help='create the upload with resumable=true, reusing a matching upload if one exists')

    copr = subcommands.add_parser(
        'copr-upload', parents=[shared], help='upload rpms as a Copr build and announce it on the Copr topic',
        description='Upload rpms into a Copr project\'s repository in the Copr Pulp domain, publish '
                    'the new version the way Copr does, and send a copr.build.end message, so the '
                    'whole ingest path runs against rpms you picked. Needs no identity header: '
                    'nothing goes through the content-sources API.')
    copr.add_argument('project', metavar='PROJECT',
                      help='the Copr project and chroot to build in, [@]owner/project/chroot, '
                           'e.g. @nvidia/cuda/rhel-9-x86_64')
    copr.add_argument('files', metavar='RPM', type=str, nargs='+',
                      help='One or more files to upload')
    copr.add_argument('--copr-build-id', type=positive_int, metavar='ID',
                      help='the Copr build id to report (default: a unique, increasing number)')
    copr.add_argument('--copr-status', type=int, default=1, metavar='STATUS',
                      help='the build status to report, 1 succeeded, anything else failed (default: 1)')
    copr.add_argument('--cloudevent', action='store_true',
                      help='send the build data wrapped in a CloudEvent, rather than as the raw '
                           'message Copr\'s MsgBusKafka sends')
    copr.add_argument('--copr-domain', metavar='NAME',
                      help='the Pulp domain to build in (default: clients.pulp.copr_domain)')
    copr.add_argument('--topic', metavar='NAME',
                      help=f'the Kafka topic to send the message to (default: $COPR_TOPIC, else {DEFAULT_COPR_TOPIC})')
    copr.add_argument('--no-event', action='store_true',
                      help='do everything in Pulp and print the message, but do not send it')

    return parser, {'upload': upload, 'copr-upload': copr}


def parse_args(parser, subparsers):
    # "uploads.py <repo uuid> foo.rpm" still means what it always did
    argv = sys.argv[1:]
    if argv and argv[0] not in subparsers and not argv[0].startswith('-'):
        argv = ['upload'] + argv

    args = parser.parse_args(argv)
    if args.command is None:
        parser.print_help()
        parser.exit(2)
    return args, subparsers[args.command]


def parse_corrupt(parser, spec):
    if not spec:
        return None
    corrupt_chunks = set()
    for part in spec.split(','):
        part = part.strip()
        if not part.isdigit():
            parser.error(f'invalid corrupt chunk index: {part}')
        corrupt_chunks.add(int(part))
    return corrupt_chunks


def parse_wrong_offsets(parser, spec):
    # chunk positions, converted to byte offsets once the chunk size is known
    if not spec:
        return None
    wrong_offset_chunks = {}
    for mapping in spec.split(','):
        mapping = mapping.strip()
        if ':' not in mapping:
            parser.error(f'invalid wrong-offset mapping: {mapping} (expected format: chunk:position)')
        chunk_str, position_str = mapping.split(':', 1)
        if not chunk_str.isdigit() or not position_str.isdigit():
            parser.error(f'invalid wrong-offset mapping: {mapping} (both chunk and position must be integers)')
        wrong_offset_chunks[int(chunk_str)] = int(position_str)
    return wrong_offset_chunks


def upload_all(args, parser):
    # upload every rpm, reporting the chunks that failed or were never sent
    corrupt_chunks = parse_corrupt(parser, args.corrupt)
    wrong_offset_chunks = parse_wrong_offsets(parser, args.wrong_offset)

    upload_ids = [] #tuples of [sha256, upload_href or upload_uuid, rpm file]
    chunk_dirs = []
    failures = 0
    incomplete = False
    for rpm_file in args.files:
        if not os.path.isfile(rpm_file) or not rpm_file.endswith('.rpm'):
            raise ValueError('File does not exist or is not an rpm')

        try:
            rpm_sha256, upload_id, chunk_dir, failed, missing = upload_rpm(
                rpm_file, args.chunk_size, args.split, args.chunks, getattr(args, 'resumable', False),
                args.chunks is not None, corrupt_chunks, wrong_offset_chunks)
        except UsageError as err:
            parser.error(str(err))

        chunk_dirs.append(chunk_dir)

        report = []
        if failed:
            report += [f'{failed} chunk upload(s) failed']
        if missing:
            report += [f'{len(missing)} chunk(s) never uploaded: {missing}']
        if report:
            incomplete = True
            failures += failed
            print(f'{rpm_file}: ' + ', '.join(report))

        upload_ids += [(rpm_sha256, upload_id, rpm_file)]

    # clean up chunk directories unless --keep-chunks was set
    def cleanup_chunks():
        if not args.keep_chunks:
            for chunk_dir in chunk_dirs:
                shutil.rmtree(chunk_dir, ignore_errors=True)

    return upload_ids, cleanup_chunks, failures, incomplete


def run_upload(args, parser):
    # upload the rpms and add them to a content-sources repository
    global API
    API = args.api

    if not IDENTITY_HEADER:
        parser.error('set IDENTITY_HEADER to upload through the content-sources API, '
                     'see the usage at the top of this file')
    if args.resumable and API == 'internal':
        parser.error('--resumable is only supported by the public API')

    UUID_REGEX = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"
    if not re.match(UUID_REGEX, args.repo):
        raise ValueError(args.repo + " is not a valid UUID")

    upload_ids, cleanup_chunks, failures, incomplete = upload_all(args, parser)

    # an upload missing chunks can't be committed or added, the server would just reject it
    if incomplete:
        if not args.no_add:
            print('not touching the repository, the uploads above are incomplete')
        cleanup_chunks()
        return 1 if failures else 0

    if args.no_add and not args.finalize:
        cleanup_chunks()
        return 0

    # add the uploads directly and we are done
    if not args.finalize:
        addUploadsToRepository(args.repo, upload_ids)
        cleanup_chunks()
        return 0

    # finalize the uploads and then add them

    # commit/finish the upload
    artifacts = [] #tuples of sha256, artifact_href
    for upload in upload_ids:
        sha256 = upload[0]
        task_href = commit_upload(upload[1], sha256)
        print(f'task href: {task_href}')

        # retrieve the artifact href or error from the task
        artifact_href = get_artifact_href(task_href)
        print(f'artifact href or error: {artifact_href}')
        artifacts += [(sha256, artifact_href)]

    if args.no_add:
        cleanup_chunks()
        return 0

    addArtifactsToRepository(args.repo, artifacts)
    cleanup_chunks()
    return 0


def run_copr_upload(args, parser):
    # upload the rpms as a Copr build: into Copr's domain, published, and announced
    global API
    API = 'pulp'

    global COPR_DOMAIN
    COPR_DOMAIN = resolve_copr_domain(args.copr_domain)
    try:
        project_spec = parse_copr_project(args.project)
    except (UsageError, ValueError) as err:
        parser.error(str(err))

    # the domain has to exist before anything can be uploaded into it
    print(f'copr domain: {COPR_DOMAIN}')
    ensure_copr_domain()

    upload_ids, cleanup_chunks, failures, incomplete = upload_all(args, parser)
    try:
        # an upload missing chunks can't be added to the repository, Pulp would just reject it
        if incomplete:
            if not args.no_add:
                print('not touching the repository, the uploads above are incomplete')
            return 1 if failures else 0

        if args.no_add:
            print('not adding the rpms to the Copr repository, so nothing is published or sent')
            return 0

        return run_copr_build(args, project_spec, upload_ids)
    finally:
        cleanup_chunks()


def main():
    parser, subparsers = build_parser()
    args, subparser = parse_args(parser, subparsers)

    global VERBOSITY
    VERBOSITY = args.verbose

    if args.command == 'copr-upload':
        return run_copr_upload(args, subparser)
    return run_upload(args, subparser)


if __name__ == '__main__':
    sys.exit(main())
