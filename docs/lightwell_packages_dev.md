# Lightwell packages — local development

The package mirror is filled by `external-repos import-lightwell-packages`, which reads Maven from Pulp and Python and npm from Tang. This doc covers the manual local seed and how that job is meant to run.

The [LWLP-1226 Python package files contract](decisions/2026-11-20-python-package-files-contract.md)
defines the first list-files operation and implementation acceptance cases.

## List files for an exact Python build

An entitled caller can list distribution metadata through
`GET /api/lightwell/v0.1/repositories/{uuid}/python_packages/{name}/{version}/files`.
The same operation is available under `/api/content-sources/v1.0` and its `/v1`
alias, with the same identity/RBAC, terms, repository-visibility, and
Lightwell-origin checks. Use the repository configuration UUID returned by the
repository API.

For example, using an authorized local API session and a repository UUID:

```http
GET /api/lightwell/v0.1/repositories/11111111-1111-4111-8111-111111111111/python_packages/lightwell-fixture/3.0.1%2Brhlw.2/files?limit=100&offset=0&sort_by=filename%3Aasc
```

Python names are normalized before lookup. The full version selects exactly one
build: `3.0.1+rhlw.2` does not select build 1, and `3.0.1` never selects the latest
rebuild implicitly. Percent-encode each path segment once, including `+` as `%2B`.

The response uses `data/meta/links`; each file has `filename`, `category`,
`packagetype`, `size`, and `sha256`. Missing metadata is JSON `null`, while a
known zero-byte file has size `0`. All wheels and source distributions actually
present are returned, including multiple platform wheels; unknown types are
retained. This listing operation provides metadata; append `/{filename}` to
download a selected file as described below.
OSV/VEX/SBOMs, signatures/checksum sidecars, Maven, and npm remain follow-ups.

The endpoint reads the authorized repository's complete scoped Pulp inventory,
independently of the asynchronous package mirror. Public pagination applies
after upstream pages are collected and deduplicated. The default/zero limit is
100, positive limits are capped at 200, and any negative limit returns the
remaining inventory. Negative offsets select from the beginning. Sorting accepts
`filename`, `filename:asc`, or `filename:desc`; ascending is the default. Links
retain the incoming API prefix, encoded coordinates, and sorting.

A complete inventory with no exact-release records returns `404`. An offset
beyond a nonempty inventory returns `200` with `data: []` and the real total
count. Repository mapping, malformed inventory, or any upstream-page failure
returns a sanitized `500`; no partial inventory is exposed. Compare with a real
producer release in the target environment before rollout, including multiple
wheels where available; the local fixture is synthetic.

## Python download content transport (LWLP-1227)

The download handler and injectable `pkg/clients/lightwell_content_client`
transport are implemented. Append `/{filename}` to the listing route under any
of the three API prefixes to download an exact, case-sensitive inventory filename.
Each download repeats the listing authorization and complete inventory lookup;
listing pagination and sorting do not constrain file selection. The transport
opens a selected inventory record using the authorized repository owner's domain
and distribution base path. It does not use advertised distribution URLs, `download_url`, or
management content/artifact hrefs as fetch targets.

The content URL combines `clients.pulp.lightwell_content_origin` (falling back
to `clients.pulp.content_origin`), `clients.pulp.content_path_prefix`, the owner
domain, distribution base path, and selected filename. Each segment is escaped
once, including `+` as `%2B`; a filename containing literal `%2B` uses `%252B`.
Traversal, separators in filenames/domains, controls, and invalid origin
configuration fail before any request. Redirects are rejected, including hops
back to the same origin.

Requests use `clients.lightwell.username/password` when configured, with Pulp's
configured CA and proxy settings on a separate reusable transport. Pulp management
credentials/client certificates and caller identity, authorization, cookies,
Range, and conditional headers are not forwarded. TLS verification stays enabled.
`Accept-Encoding: identity` and disabled automatic decompression preserve binary
bytes; unexpected content encodings and inconsistent known lengths fail before
the body is returned. The caller owns a successful body and must close it and
check the transferred byte count. Unknown size stays unknown (`-1` internally),
and an actual zero-byte file stays zero. Upstream `404` is distinguished from
other failures; diagnostic errors contain classifications/status rather than
upstream bodies, URLs, or redirect locations. The stream is not buffered or
automatically retried after opening, and SHA-256 is not verified before delivery.

Unknown-length downloads (no inventory size and no upstream `Content-Length`)
are limited by `clients.lightwell.unknown_length_download_max_bytes`, default
`1073741824` (1 GiB). The equivalent environment variable is
`CLIENTS_LIGHTWELL_UNKNOWN_LENGTH_DOWNLOAD_MAX_BYTES`. The exact limit is allowed;
one additional byte is probed but never forwarded. Exceeding the limit aborts
the transfer; reaching the limit is not treated as a successful EOF. Known
lengths retain their existing exact-size checks and are not subject to this cap.

`clients.lightwell.download_body_idle_timeout` defaults to `60s` and can also be
set with `CLIENTS_LIGHTWELL_DOWNLOAD_BODY_IDLE_TIMEOUT` (a Go duration, such as
`2m`). It cancels any upstream body read that does not complete within the
allowance, for both known and unknown sizes, including the final EOF probe.
Each read gets a fresh allowance; time writing to a slow downstream client does
not consume it. Both settings must be positive; zero or negative values fail
closed when opening content. Large downloads can continue while making progress;
there is no total HTTP body deadline. Connection establishment is limited to
30 seconds, TLS handshake to 10 seconds, and response headers to 60 seconds.
Caller cancellation still stops the transfer. Confirm gateway/service timeouts
before rollout. Configuration is captured once at route registration;
invalid optional content configuration produces a typed failure when opening a
file, while unrelated routes can still start.

Download error logs include the operation stage, a safe error class, and the
content client's kind/status code when present. Stream failures distinguish
cancellation, timeout, inactivity timeout, length mismatch, size limit, and other
I/O errors. Raw causes, upstream URLs, credentials, and response bodies are not
logged or returned by the download handler.

Local Pulp core `3.123.1` / Python plugin `3.38.0` verified the direct path
`http://localhost:8081/api/pulp-content/lightwell/python/remediated/lightwell_fixture-3.0.1%2Brhlw.2-py3-none-any.whl`
with no redirect. Both wheel/source pairs for rebuilds `.1` and `.2` matched
inventory sizes and SHA-256. That local fixture requires a synthetic identity
header; it does not verify Lightwell service Basic Auth, and the production
transport does not send that header. Verify target authentication, content TLS,
redirect/storage behavior, and real producer releases separately. Inventory
lookup and content GET remain separate requests against a mutable distribution;
the path does not pin the inventory snapshot.

Successful downloads return the full `200` representation with
`application/octet-stream`, a safely formatted attachment filename, known
`Content-Length` (including zero), `Cache-Control: private, no-store`, and
`X-Content-Type-Options: nosniff`. Unknown lengths omit `Content-Length`.
The handler copies through a fixed 32 KiB buffer with downstream backpressure,
closes/cancels upstream on every exit, and retains the final advertised byte
until EOF confirms the length. Empty responses are checked before committing.
Failed transfers abort the HTTP/1 connection or reset the HTTP/2 stream rather
than completing a partial response or appending JSON. Clients must check read
errors as well as the completed file's SHA-256. A clean EOF with unknown size
cannot establish checksum integrity by itself.

The exact binary route bypasses org-consistency response buffering/JSON
inspection and JSON request-content enforcement (including empty HTTP/2 GETs).
Repository visibility/entitlements, identity, read RBAC, and terms still apply;
existing listing routes retain their middleware behavior.

Before streaming, failures use the JSON error envelope: invalid coordinates or
unsafe filenames return `400`; a hidden/missing/non-Lightwell repository, missing
exact release or filename, or disappeared selected content returns `404`.
A visible Lightwell repository with a different content type returns `400`.
Identity/RBAC responses and terms-required `428` match listing. Mapping,
inventory, configuration, and upstream failures return sanitized `500`, including
upstream service-auth failures. After streaming starts, a failure interrupts the
transfer; it cannot change the committed status or append a JSON error.
Range/resume and conditional downloads are unsupported: Range and conditional
headers still receive a full `200`, without `206`, `304`, or `Accept-Ranges`.

## npm file listing and downloads (LWLP-7284)

The existing package file contract also supports npm under all three prefixes:
`/api/lightwell/v0.1`, `/api/content-sources/v1.0`, and
`/api/content-sources/v1`.

```text
GET /repositories/{uuid}/javascript_packages/{scope}/{name}/{version}/files
GET /repositories/{uuid}/javascript_packages/{scope}/{name}/{version}/files/{filename}
```

Use `@scope` for scoped packages and `-` for unscoped packages. Scope and name
remain separate path segments; percent-encode each segment once (`@` as `%40`,
`+` as `%2B`). Send the exact full stored release, including its Lightwell suffix.
Names are preserved exactly, without Python normalization or latest-build
fallback. The package-detail tarball field and asynchronous mirror do not
establish inventory or authorize a download.

After repository visibility, origin, ecosystem and owner-domain checks, the
adapter resolves one distribution snapshot and queries Pulp npm content by full
package name. The current npm API has no version filter, so it reads every page
for that name and selects the exact release locally. It rejects incomplete,
conflicting or malformed inventories. The selected content unit is then queried
through core's `content/` endpoint with the same repository snapshot filter.
Tarball filenames and content paths come from that response's stored `artifacts`
mapping. npm's `relative_path` is computed and can differ from the stored path
for custom uploads or synced tarball names.

Listing returns `data/meta/links` with the existing limit/offset and filename
sorting conventions. Each file has `filename`, `category`, `packagetype`, `size`
and `sha256`; unknown metadata is null. `.tgz` and `.tar.gz` are classified as
packages; unfamiliar files remain `unknown` and downloadable when present in
that exact npm inventory. Core artifact records supply size and SHA-256. npm
SHA-1 `shasum` and SHA-512 `integrity` values are never presented as SHA-256.

Downloads select one exact filename from the complete authorized inventory and
reuse the bounded content transport and streaming behavior described above.
They use the configured service credentials and origin, never a tarball URL or
Pulp management credentials. Listing pagination does not limit file selection.
The npm binary route receives the same narrow middleware exemptions as Python
and Maven. npm file-listing GETs also skip request content-type validation so
bodyless HTTP/2 requests need no `Content-Type` header. Identity, repository
entitlement, read RBAC and terms still apply.

Local Pulp core `3.123.1` / npm `0.11.0` validation on 15 December 2026 verified
seven synthetic inventories and downloaded tarballs: two scopes plus an
unscoped package sharing a basename, consecutive releases, and a literal `+`
version suffix. Every size and SHA-256 matched the seeded bytes; a missing
release returned no inventory. The existing local content guard required a
synthetic identity header for these direct Pulp downloads. This is separate
from the HTTP tests proving service Basic Auth, header isolation and complete
streaming; it does not validate deployed gateway authentication or real producer
release formats.

Separately stored SBOM, OSV, VEX, provenance, signatures and checksum sidecars
are not discovered or assigned to releases by this adapter. Their producer
associations remain unverified. Record these gaps when assessing the parent
scope; stage validation still needs real scoped/unscoped releases, service-auth
content access and any security-artifact associations. npm remediation listing
remains LWLP-7285.

## List, download, and verify SHA-256

Use an authorized API session with repositories-read access and any required
Lightwell terms accepted. The Bash example below requires `curl`, `jq`, and
Python 3. Set `RH_IDENTITY` to your existing encoded local API identity; deployed
API access must use the authentication required by that environment. The UUID is
illustrative: replace it with a repository configuration UUID visible to your org.
The filename is selected exactly from the returned inventory, rather than built
from package coordinates.

```bash
set -euo pipefail

api_base='http://localhost:8000/api/lightwell/v0.1'
repo_uuid='11111111-1111-4111-8111-111111111111'
package_name='lightwell-fixture'
version='3.0.1+rhlw.2'
filename='lightwell_fixture-3.0.1+rhlw.2-py3-none-any.whl'
: "${RH_IDENTITY:?Set RH_IDENTITY to your authorized local API identity}"

uri_segment() { jq -rn --arg value "$1" '$value | @uri'; }
files_url="$api_base/repositories/$(uri_segment "$repo_uuid")/python_packages/$(uri_segment "$package_name")/$(uri_segment "$version")/files"
download_dir=$(mktemp -d)

# A negative limit returns the complete public inventory in one response.
curl --fail --silent --show-error \
  --header "x-rh-identity: $RH_IDENTITY" --header 'Accept: application/json' \
  --output "$download_dir/files.json" "$files_url?limit=-1"
jq -e --arg filename "$filename" \
  '.data[] | select(.filename == $filename)' \
  "$download_dir/files.json" > "$download_dir/selected.json"
# Missing checksums are null. Stop here if integrity cannot be checked.
jq -e '.sha256 | strings | test("^[0-9a-f]{64}$")' \
  "$download_dir/selected.json" > /dev/null

# Keep partial/unverified bytes out of the final file. Do not follow redirects.
curl --fail --silent --show-error \
  --header "x-rh-identity: $RH_IDENTITY" --header 'Accept: application/octet-stream' \
  --output "$download_dir/download.part" "$files_url/$(uri_segment "$filename")"

python3 - "$download_dir/selected.json" "$download_dir/download.part" <<'PY'
import hashlib
import json
import sys

with open(sys.argv[1], encoding="utf-8") as metadata:
    selected = json.load(metadata)
digest = hashlib.sha256()
size = 0
with open(sys.argv[2], "rb") as downloaded:
    for chunk in iter(lambda: downloaded.read(1024 * 1024), b""):
        digest.update(chunk)
        size += len(chunk)
if digest.hexdigest() != selected["sha256"]:
    raise SystemExit("SHA-256 mismatch: discard the partial file and list again")
if selected["size"] is not None and size != selected["size"]:
    raise SystemExit("Size mismatch: discard the partial file and list again")
print(f"Verified {selected['filename']}: {size} bytes, SHA-256 {digest.hexdigest()}")
PY

mv "$download_dir/download.part" "$download_dir/$filename"
printf 'Saved verified file: %s\n' "$download_dir/$filename"
```

The same commands work with `api_base` ending in `/api/content-sources/v1.0`
or `/api/content-sources/v1`. `jq @uri` encodes each segment once, preserving
`+`, percent characters, spaces, and Unicode correctly. Choose a filename from
your own listing; the example selects the existing local rebuild `.2` wheel.
For the verified fixture it is 1082 bytes with SHA-256
`6e2bba7e461225e2328ad69be15a8c7bed2bb1d96416b1133984bf4fe48ba34d`.

Run the example as a script so `set -e` stops on a failed request or checksum.
On any failure, discard `download.part`; list again before retrying a full GET.
The example renames only after curl completes without a read error and both
metadata checks pass. `sha256: null` means verification is unavailable, rather
than a successful integrity check. A known size of zero is still checked.
Inventory and content requests do not pin one snapshot: a changed distribution
can produce `404` or a digest mismatch, including when size remains unchanged.
The API streams without checking SHA-256 before delivery; receiving `200` alone
is insufficient.

Both OpenAPI specifications describe binary `200` responses and JSON errors,
with distinct download operation IDs. Regenerate them after annotation changes:

```bash
make openapi-doc
make openapi-lightwell
```

Swag emits Swagger 2, whose operation-wide `produces` cannot distinguish binary
success from JSON errors. These download annotations opt into
`x-error-content-type: application/json`; the converter applies it only to
explicit `4xx`/`5xx` octet-stream responses and removes the extension from the
OpenAPI 3 output. Existing operations retain their generated media types.

## Apply dev seed data

The seed is not applied by `dbmigrate`. `scripts/create_lightwell_repo.sh` creates the Pulp repositories, imports them into the app, loads vulnerabilities, advisories, and package rows from SQL (so Pulp can be seeded from those coordinates), uploads that catalog into Pulp, then runs `import-lightwell-packages --force` so the mirror matches Pulp:

```bash
./scripts/create_lightwell_repo.sh
```

The database seed uses the compose database on port 5433. Override it with `LIGHTWELL_SEED_PSQL` when your `configs/config.yaml` uses different settings.

Packages are written onto the repositories from `pkg/external_repos/lightwell_repos.json`, in org `-3`:

| Name | Packages                                                                                                      |
| --- |---------------------------------------------------------------------------------------------------------------|
| `lightwell/java/validated` | Catalog versions from `validated_catalog` in `db/seeds/lightwell_packages.sql`. Empty release. No advisories. |
| `lightwell/java/remediated` | Advisory `fixed_versions`, including `rhlw`.                                                                  |
| `lightwell/java/predisclosure` | Advisory `fixed_versions`, including `rhlw`.                                                                  |
| `lightwell/python/validated` | Catalog versions from `validated_catalog` in `db/seeds/lightwell_packages.sql`. Empty release. No advisories. |
| `lightwell/python/remediated` | Advisory `fixed_versions`, including `rhlw`.                                                                  |
| `lightwell/python/predisclosure` | Advisory `fixed_versions`, including `rhlw`.                                                                  |
| `lightwell/javascript/validated` | Catalog versions from `validated_catalog` in `db/seeds/lightwell_packages.sql`. Empty release. No advisories. |
| `lightwell/javascript/remediated` | JavaScript advisory `fixed_versions`, including `rhlw`.                                                      |

JavaScript uses the language name in repository names and Pulp paths (`javascript/validated`, `javascript/remediated`), and `npm` as the API content type and ecosystem filter. This follows Java's `java/validated` path with content type `maven`. These repositories were previously named `lightwell/npm/*`; the rename tracks the Pulp base paths. Migration `20261110120000_delete_lightwell_npm_repos` removes the rows left behind under the old names.

After deployment, run the existing repository import (`make repos-import`) to register the JavaScript distributions. Ensure `options.lightwell_ignore_repos` contains neither `lightwell/javascript/validated` nor `lightwell/javascript/remediated`. Entitled callers can then retrieve them through the Lightwell repositories endpoint with `content_type=npm`. The existing `import-lightwell-packages` job populates the package catalog; package detail routes use `js_packages`.

Each version row has its own summary, license, project URL, and author. Python and npm rows also set author_email. Maven author_email is empty. JavaScript advisories are attached to `lightwell/javascript/remediated`.

The SQL package seed defines which versions go into Pulp: Maven POMs, Python wheels under `scripts/fixtures/python_wheels/`, and npm tarballs generated by `scripts/create_lightwell_repo.sh`. `import-lightwell-packages` then replaces those seed rows with the mirror import. Repository package list, versions, and detail read that mirror. The import still reads Maven from Pulp and Python and npm from Tang.

`scripts/seed_lightwell_dev.sh` reloads only the database seed. It skips the vulnerability inserts when those rows already exist. The catalog repositories must already be present. After changing package coordinates, re-run `create_lightwell_repo.sh` (or re-seed Pulp and `import-lightwell-packages --force`) so Pulp and the mirror stay aligned.

## Package import job

One cron runs `import-lightwell-packages` every 15 minutes with `concurrencyPolicy: Forbid`. It imports Maven, Python, and npm. If a run no longer finishes inside that interval, split it into three jobs using `--ecosystem maven`, `--ecosystem python`, and `--ecosystem npm`. Two jobs must never import the same repository.

`OPTIONS_LIGHTWELL_PACKAGE_IMPORT_FORCE_AT` forces one import without changing the cron command. Set a new RFC3339 value, for example `2026-10-09T13:00:00Z`. After a repository succeeds it stores that value, so the same value does not import it again. `--force` still imports the process you start immediately.

Stage and prod can import Maven through Pulp. Python and npm go through Tang, and Tang reads Pulp's Postgres (`clients.pulp.database`), not the Pulp HTTP API, so those ecosystems are not available everywhere yet. Keep the app `database.*` settings on the local database. Do not point the app database at a stage or prod database.

## CVE filters

`resolves_cve_id` matches an advisory in the same repository when its package name matches and `pv.version` is one of `fixed_versions`. Python names use PEP 503 normalization. Maven compares the advisory's full `groupId:artifactId` against `package_group || ':' || name`, preserving case. The package row stores only the artifact in `name` and the group in `package_group`; identical artifact names in different groups remain separate. npm retains its existing artifact-name comparison. Do not store the Maven coordinate or `scope/name` in `name`.

`pv.version` is the full stored string, including a rebuild suffix, so it can match `fixed_versions` that contain `rhlw`. The public list returns `version` as the upstream part and `release` as the suffix.

`cve_id`, `resolves_cve_id`, and `vulnerable_to_cve_id` match an element of `lightwell_advisories.upstream`. The advisory list is a few hundred rows, so this lookup has no GIN index. If it gets slow, add a GIN index on `lightwell_advisories.upstream`.

For structured advisory associations for an exact release, use
`GET /api/lightwell/v0.1/remediations?ecosystem=maven` with `repository_uuid`,
`package_name=groupId:artifactId`, and the full `release_version`.
See the [LWLP-7283 Maven remediation contract](decisions/2026-12-14-maven-remediations.md)
for filtering, missing data, and producer validation requirements.

## Reads that still reach Pulp

Zest is the Pulp HTTP client. Tang reads Pulp's Postgres. These are the Lightwell reads that still go there.

Package catalog import (`import-lightwell-packages`) is the read that fills the mirror, so the mirror cannot replace it. Maven comes from Zest (`ListMavenFlatPackages`). Python and npm come from Tang (`PythonPackageDetailList`, `NpmPackageList`). Zest also resolves the repository and its latest version, so the job can skip a catalog fetch when that version is unchanged.

Repository import (`pkg/external_repos/lightwell_repos_importer.go`) asks Zest for the distribution URL (`FindGenericDistributionByBasePath`). The allowlist already has the name, content type, base path, and feature name. The mirror does not store that URL, and this import creates the repository rows the mirror uses. A missing distribution fails the import, so an unpublished repository is not recorded.

The coverage catalog (`pkg/coverage/catalog/catalog.go`) loads from the database mirror by default. It still loads from Pulp when the catalog source is `pulp`. Java comes from Zest (`ListMavenPackages`) and Python from Tang (`PythonPackageList`). No client uses the Pulp path. It will be removed later.
