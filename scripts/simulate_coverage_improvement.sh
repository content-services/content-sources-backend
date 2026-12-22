#!/usr/bin/env bash
#
# Update a synthetic package, import the catalog, then queue analysis for a tracked session.

set -euo pipefail
shopt -s inherit_errexit

PULP_URL="${PULP_URL:-https://localhost:8443}"
PULP_USER="${PULP_USER:-}"
PULP_PASS="${PULP_PASS:-}"
PULP_CLIENT_CERT="${PULP_CLIENT_CERT:-}"
PULP_CLIENT_KEY="${PULP_CLIENT_KEY:-}"
PULP_CA_CERT="${PULP_CA_CERT:-}"
DOMAIN="${DOMAIN:-}"
API_ROOT="${API_ROOT:-/api/pulp}"

BACKEND_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SESSION_UUID="${SESSION_UUID:-}"
ACTION="add"
REPO_HREF=""
REPO=""
LIST_REPOS=false
GROUP_ID="csseed.change-marker-test"
NAME="change-marker-test"
VERSION=""
MAVEN_OPTIONS=false

usage() {
  cat <<'USAGE'
Usage:
  scripts/simulate_coverage_improvement.sh --repo java/validated --session-uuid UUID [options]
  scripts/simulate_coverage_improvement.sh --list-repos [--domain NAME]
  scripts/simulate_coverage_improvement.sh --repo-href HREF --session-uuid UUID [options]

Updates the package in Pulp, imports Lightwell packages, then queues stored-package
coverage analysis. The backend worker processes the analysis asynchronously.
To simulate a gain, choose a package marked unmatched in the tracked report.
Python adds build a temporary wheel for --name and --version using zip and openssl.

  --session-uuid UUID    Active tracked session to re-analyze (or set SESSION_UUID).
  --repo BASE_PATH       Look up the configured repository by its distribution base path.
  --list-repos           Print configured base paths (offline; not a Pulp health check).
  --repo-href HREF       Use an explicit local Pulp repository href instead of --repo.

  --action add|remove    Default: add. Removal affects only the target repository.
  --name NAME            Package name (Maven artifactId, PyPI name, or [@scope/]npm-name).
                         Default: change-marker-test.
  --group-id GROUP       Maven only (default: csseed.change-marker-test).
  --artifact-id NAME     Maven-only alias for --name.
  --version VERSION      Add defaults to 1.0.<unix-time>; remove defaults to ALL
                         versions of the named package. Specify it for targeted cleanup.
  --domain NAME          Pulp domain (default: lightwell for lookup; inferred for --repo-href).
  -h, --help             Show help.

Environment:
  PULP_URL               Pulp base URL (default: https://localhost:8443)
  PULP_USER/PULP_PASS    Basic auth credentials (defaults to admin:password when no cert is set)
  PULP_CLIENT_CERT       Client certificate for cert auth
  PULP_CLIENT_KEY        Client key for cert auth
  PULP_CA_CERT           CA certificate to verify Pulp TLS instead of using -k

USAGE
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --action) ACTION="$2"; shift 2 ;;
    --session-uuid) SESSION_UUID="${2:?--session-uuid requires a UUID}"; shift 2 ;;
    --repo) REPO="$2"; shift 2 ;;
    --list-repos) LIST_REPOS=true; shift ;;
    --repo-href) REPO_HREF="$2"; shift 2 ;;
    --domain) DOMAIN="$2"; shift 2 ;;
    --group-id) MAVEN_OPTIONS=true; GROUP_ID="$2"; shift 2 ;;
    --name) NAME="$2"; shift 2 ;;
    --artifact-id) MAVEN_OPTIONS=true; NAME="$2"; shift 2 ;;
    --version) VERSION="$2"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage >&2; exit 1 ;;
  esac
done

if [[ "$ACTION" != "add" && "$ACTION" != "remove" ]]; then
  echo "ERROR: --action must be add or remove" >&2
  exit 1
fi
die() { echo "ERROR: $*" >&2; exit 1; }
if [[ "$LIST_REPOS" == true || -n "$REPO" ]]; then
  [[ -z "$REPO_HREF" ]] || die "Use --repo-href on its own, not with --repo or --list-repos"
  DOMAIN="${DOMAIN:-lightwell}"
  [[ "$DOMAIN" =~ ^[a-zA-Z0-9_-]+$ ]] || die "Invalid Pulp domain: $DOMAIN"
  config_dir="$BACKEND_ROOT/pkg/external_repos"
  repo_config="$config_dir/lightwell_repos.json"
  if [[ "$DOMAIN" == "${DEMO_DOMAIN:-public-lightwell-demo}" ]]; then
    repo_config="$config_dir/lightwell_demo_repos.json"
  fi
  if [[ "$LIST_REPOS" == true ]]; then
    [[ -z "$REPO" ]] || die "Choose --list-repos or --repo, not both"
    jq -r '.[].base_path' "$repo_config"
    exit 0
  fi
  repo_type=$(jq -er --arg path "$REPO" 'map(select(.base_path == $path)) | select(length == 1) | .[0].type' "$repo_config") ||
    die "No unique configured repository '$REPO' for '$DOMAIN'; use --list-repos"
elif [[ -z "$REPO_HREF" ]]; then
  die "Choose a repository with --repo (see --list-repos) or --repo-href"
fi

# Check required inputs before changing anything in Pulp.
[[ "$SESSION_UUID" =~ ^[[:xdigit:]]{8}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{12}$ ]] ||
  die "Supply the active tracked session UUID via --session-uuid or SESSION_UUID (not the report UUID)"
command -v go >/dev/null || die "Go is required for the catalog import and coverage analysis"

# Match create_lightwell_repo.sh's local-development behavior: default to
# admin:password when neither cert auth nor basic auth was configured.
if [[ -z "$PULP_USER" && -z "$PULP_CLIENT_CERT" ]]; then
  PULP_USER="admin"
  PULP_PASS="password"
fi

CURL_TLS_ARGS=()
if [[ -n "$PULP_CA_CERT" ]]; then
  CURL_TLS_ARGS+=(--cacert "$PULP_CA_CERT")
else
  CURL_TLS_ARGS+=(-k)
fi

CURL_AUTH_ARGS=()
if [[ -n "$PULP_CLIENT_CERT" ]]; then
  CURL_AUTH_ARGS+=(--cert "$PULP_CLIENT_CERT")
  if [[ -n "$PULP_CLIENT_KEY" ]]; then
    CURL_AUTH_ARGS+=(--key "$PULP_CLIENT_KEY")
  fi
elif [[ -n "$PULP_USER" ]]; then
  CURL_AUTH_ARGS+=(-u "${PULP_USER}:${PULP_PASS}")
else
  echo "ERROR: cert auth requested but PULP_CLIENT_CERT is empty; unset PULP_CLIENT_CERT to use basic auth" >&2
  exit 1
fi

pulp_url() {
  local path="$1"
  printf '%s/%s\n' "${PULP_URL%/}" "${path#/}"
}

curl_api() {
  curl -fsS "${CURL_TLS_ARGS[@]}" "${CURL_AUTH_ARGS[@]}" "$@"
}

encode() {
  jq -rn --arg value "$1" '$value|@uri'
}

if [[ -n "$REPO" ]]; then
  case "$repo_type" in
    maven) dist_type=maven/maven ;;
    python) dist_type=python/pypi ;;
    npm) dist_type=npm/npm ;;
    *) die "Unsupported repository type: $repo_type" ;;
  esac
  distributions="${API_ROOT}/${DOMAIN}/api/v3/distributions/${dist_type}/"
  matches=$(curl_api --get --data-urlencode "base_path=$REPO" "$(pulp_url "$distributions")")
  dist_href=$(jq -er --arg path "$REPO" 'select(.count == 1 and (.results | length) == 1)
    | .results[0] | select(.base_path == $path) | .pulp_href | strings' <<<"$matches") ||
    die "Expected exactly one Pulp distribution for '$REPO' in '$DOMAIN'; is the repository set up?"
  [[ "$dist_href" == "$distributions"* ]] || die "Unexpected distribution href for '$REPO'"
  REPO_HREF=$(curl_api "$(pulp_url "$dist_href")" | jq -er '.repository | strings | select(length > 0)') ||
    die "Could not resolve the backing repository for '$REPO'; use --repo-href to specify it explicitly"
fi
REPO_HREF="${REPO_HREF%/}/"
repo_path="${REPO_HREF#"${API_ROOT}/"}"
if [[ "$repo_path" == "$REPO_HREF" || ! "$repo_path" =~ ^([a-zA-Z0-9_-]+)/api/v3/repositories/(maven/maven|python/python|npm/npm)/[a-zA-Z0-9_-]+/$ ]]; then
  die "Expected a Maven, Python or npm repository href under ${API_ROOT}/"
fi
repo_domain="${BASH_REMATCH[1]}"
ECOSYSTEM="${BASH_REMATCH[2]%/*}"
[[ -z "$DOMAIN" || "$DOMAIN" == "$repo_domain" ]] || die "Domain does not match repository href"
DOMAIN="$repo_domain"
if [[ -n "$REPO" ]]; then
  [[ "$ECOSYSTEM" == "$repo_type" ]] || die "Unexpected repository type for '$REPO'"
  echo "==> Resolved ${DOMAIN}:${REPO} to ${REPO_HREF}"
fi
[[ "$ECOSYSTEM" == maven || "$MAVEN_OPTIONS" == false ]] || die "--artifact-id and --group-id are Maven-only; use --name"
if [[ -z "$VERSION" && "$ACTION" == "add" ]]; then
  VERSION="1.0.$(date +%s)"
fi

validate_coordinate_part() {
  local label="$1" value="$2" required="$3"
  if [[ "$required" == "true" && -z "$value" ]]; then
    echo "ERROR: --${label} cannot be empty" >&2
    exit 1
  fi
  if [[ ! "$value" =~ ^[A-Za-z0-9_.-]*$ ]]; then
    echo "ERROR: --${label} may only contain letters, digits, dots, underscores, and hyphens" >&2
    exit 1
  fi
}
case "$ECOSYSTEM" in
  maven)
    ARTIFACT_ID="$NAME"
    validate_coordinate_part group-id "$GROUP_ID" true
    validate_coordinate_part artifact-id "$ARTIFACT_ID" true
    ;;
  python)
    [[ "$NAME" =~ ^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$ ]] || die "Invalid Python package name"
    NAME=$(printf '%s' "$NAME" | tr '[:upper:]' '[:lower:]' | sed -E 's/[-_.]+/-/g')
    ;;
  npm)
    [[ "$NAME" =~ ^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$ ]] || die "Invalid npm package name"
    ;;
esac
if [[ "$ECOSYSTEM" == maven ]]; then
  validate_coordinate_part version "$VERSION" "$([[ "$ACTION" == add ]] && echo true || echo false)"
elif [[ -n "$VERSION" ]]; then
  [[ "$VERSION" =~ ^[0-9][a-zA-Z0-9.+_-]*$ ]] || die "Invalid package version"
fi
CONTENT_ROOT="${API_ROOT}/${DOMAIN}/api/v3/content"
case "$ECOSYSTEM" in
  maven) CONTENT_PATH="$CONTENT_ROOT/maven/artifact/" ;;
  *) CONTENT_PATH="$CONTENT_ROOT/$ECOSYSTEM/packages/" ;;
esac

wait_for_task() {
  local task_href="$1"
  local max_attempts=60
  local i state task_response

  for ((i = 1; i <= max_attempts; i++)); do
    task_response="$(curl_api "$(pulp_url "$task_href")")"
    state="$(echo "$task_response" | jq -r '.state // empty')"

    case "$state" in
      completed) return 0 ;;
      failed|canceled|canceling)
        echo "ERROR: Task ${state}:" >&2
        echo "$task_response" | jq . >&2
        exit 1
        ;;
      *)
        printf "    [%d/%d] state=%s\r" "$i" "$max_attempts" "${state:-unknown}"
        sleep 0.5
        ;;
    esac
  done

  echo "ERROR: Timed out waiting for task ${task_href}" >&2
  exit 1
}

repo_summary() {
  local label="$1"
  echo "==> ${label} repository state"
  curl_api "$(pulp_url "$REPO_HREF")" | jq '{pulp_href, pulp_created, pulp_last_updated, latest_version_href, versions_href, name, versioned}'
  if [[ $ECOSYSTEM == maven ]]; then
    curl_api "$(pulp_url "${REPO_HREF}packages/?limit=1")" | jq '{package_count: .count}'
  fi
}

modify_repo() {
  local action="$1" response task body
  shift
  body=$(jq -n --arg key "${action}_content_units" --args '{($key): $ARGS.positional}' "$@")
  response=$(curl_api -H 'Content-Type: application/json' -d "$body" "$(pulp_url "${REPO_HREF}modify/")")
  task=$(jq -er '.task' <<<"$response") || die "No task returned for repository $action: $response"
  echo "==> Waiting for $action task ${task}"
  wait_for_task "$task"
}

find_matching_content() {
  local query_string response count offset limit
  limit=100
  offset=0

  local snapshot
  snapshot=$(curl_api "$(pulp_url "$REPO_HREF")" | jq -er 'if .versioned == false then "unversioned" else .latest_version_href end')
  if [[ "$ECOSYSTEM" == maven ]]; then
    query_string="group_id=$(encode "$GROUP_ID")&artifact_id=$(encode "$NAME")"
  else
    query_string="name=$(encode "$NAME")"
  fi
  if [[ "$snapshot" != unversioned ]]; then
    query_string+="&repository_version=$(encode "$snapshot")"
  fi
  if [[ -n "$VERSION" ]]; then query_string+="&version=$(encode "$VERSION")"; fi
  while true; do
    response=$(curl_api "$(pulp_url "${CONTENT_PATH}?${query_string}&limit=${limit}&offset=${offset}")")
    count=$(jq -er '.count | numbers' <<<"$response")
    # Fail closed if a plugin ignores a filter rather than unlinking unrelated content.
    jq -er --arg name "$NAME" --arg version "$VERSION" --arg group "$GROUP_ID" --arg eco "$ECOSYSTEM" '
      .results | arrays | all(.[]; (if $eco == "maven" then .group_id == $group and .artifact_id == $name
        else .name == $name end) and ($version == "" or .version == $version) and (.pulp_href | type == "string" and length > 0))
    ' <<<"$response" >/dev/null || die "Unexpected content in package lookup"
    jq -r '.results[].pulp_href' <<<"$response"
    local returned
    returned=$(jq '.results | length' <<<"$response")
    offset=$((offset + returned))
    (( offset < count )) || break
    (( returned > 0 )) || die "Incomplete package lookup"
  done
}

# Upload helpers set UPLOAD_RESPONSE to Pulp's reply.
upload_maven_pom() {
  local GROUP_PATH RELATIVE_PATH POM_FILE
  GROUP_PATH="${GROUP_ID//.//}"
  RELATIVE_PATH="${GROUP_PATH}/${ARTIFACT_ID}/${VERSION}/${ARTIFACT_ID}-${VERSION}.pom"
  POM_FILE="$WORK/package.pom"
  cat >"$POM_FILE" <<POM
<?xml version="1.0"?>
<project>
  <modelVersion>4.0.0</modelVersion>
  <groupId>${GROUP_ID}</groupId>
  <artifactId>${ARTIFACT_ID}</artifactId>
  <version>${VERSION}</version>
</project>
POM

  echo "==> Uploading Maven test POM"
  echo "    coordinate: ${GROUP_ID}:${ARTIFACT_ID}:${VERSION}"
  echo "    relative_path: ${RELATIVE_PATH}"

  UPLOAD_RESPONSE="$(curl_api \
    -X POST \
    -F "file=@${POM_FILE};filename=${ARTIFACT_ID}-${VERSION}.pom" \
    -F "relative_path=${RELATIVE_PATH}" \
    -F "overwrite=true" \
    "$(pulp_url "$CONTENT_PATH")")"
}

upload_npm_package() {
  mkdir "$WORK/package"
  jq -n --arg name "$NAME" --arg version "$VERSION" '{name:$name, version:$version}' > "$WORK/package/package.json"
  tar -C "$WORK" -czf "$WORK/package.tgz" package
  UPLOAD_RESPONSE=$(curl_api --form-string "name=$NAME" --form-string "version=$VERSION" \
    -F "file=@${WORK}/package.tgz" "$(pulp_url "${CONTENT_PATH}upload/")")
}

# Build a metadata-only wheel for the requested coordinate. RECORD lists each
# metadata file with its URL-safe SHA-256 and size.
build_test_wheel() (
  local info="$1.dist-info" filename="$2" entry digest
  command -v zip >/dev/null && command -v openssl >/dev/null ||
    die "Building a synthetic Python wheel requires zip and openssl"
  cd "$WORK"
  mkdir "$info"
  printf 'Metadata-Version: 2.1\nName: %s\nVersion: %s\n' "$NAME" "$VERSION" > "$info/METADATA"
  printf 'Wheel-Version: 1.0\nGenerator: lightwell-test\nRoot-Is-Purelib: true\nTag: py3-none-any\n' > "$info/WHEEL"
  for entry in "$info/METADATA" "$info/WHEEL"; do
    digest=$(openssl dgst -sha256 -binary "$entry" | openssl base64 -A | tr '/+' '_-' | tr -d '=')
    printf '%s,sha256=%s,%d\n' "$entry" "$digest" "$(wc -c < "$entry")"
  done > "$info/RECORD"
  printf '%s,,\n' "$info/RECORD" >> "$info/RECORD"
  # Stable ZIP metadata makes repeated adds of the same coordinate identical.
  export TZ=UTC
  touch -t 198001020000 "$info"/*
  zip -qX "$filename" "$info/METADATA" "$info/WHEEL" "$info/RECORD"
)

upload_python_wheel() {
  local stem="${NAME//-/_}-${VERSION}" filename
  filename="${stem}-py3-none-any.whl"
  build_test_wheel "$stem" "$filename"
  UPLOAD_RESPONSE=$(curl_api -F "relative_path=$filename" -F "repository=$REPO_HREF" \
    -F "file=@${WORK}/${filename}" "$(pulp_url "$CONTENT_PATH")")
}

repo_summary "Before"

if [[ "$ACTION" == "add" ]]; then
  WORK=$(mktemp -d)
  trap 'rm -rf -- "$WORK"' EXIT
  case "$ECOSYSTEM" in
    maven)  upload_maven_pom ;;
    python) upload_python_wheel ;;
    npm)    upload_npm_package ;;
  esac

  if [[ "$ECOSYSTEM" == python ]]; then
    # pulp_python associates the wheel via the repository multipart field.
    UPLOAD_TASK=$(jq -er '.task' <<<"$UPLOAD_RESPONSE")
    wait_for_task "$UPLOAD_TASK"
  else
    ARTIFACT_HREF=$(jq -r '.pulp_href // empty' <<<"$UPLOAD_RESPONSE")
    if [[ -z "$ARTIFACT_HREF" ]]; then
      UPLOAD_TASK=$(jq -er '.task' <<<"$UPLOAD_RESPONSE")
      wait_for_task "$UPLOAD_TASK"
      ARTIFACT_HREF=$(curl_api "$(pulp_url "$UPLOAD_TASK")" | jq -er '.created_resources[0]')
    fi
    modify_repo add "$ARTIFACT_HREF"
  fi
else
  echo "==> Finding $ECOSYSTEM test package content"
  MATCHING_CONTENT="$(find_matching_content)"
  if [[ -z "$MATCHING_CONTENT" ]]; then
    echo "No matching content units found"
  else
    mapfile -t MATCHING_HREFS <<< "$MATCHING_CONTENT"
    modify_repo remove "${MATCHING_HREFS[@]}"
  fi
fi

repo_summary "After"
echo "==> ${ACTION^} ${ECOSYSTEM} ${NAME}${VERSION:+ @ ${VERSION}} complete"

cd "$BACKEND_ROOT"
echo "==> Importing Lightwell packages into the catalog"
go run ./cmd/external-repos/main.go import-lightwell-packages || die "Catalog import failed; coverage analysis was not queued"

echo "==> Queuing coverage analysis for session $SESSION_UUID"
go run ./cmd/external-repos coverage-analysis --mode stored-packages --session-uuid "$SESSION_UUID" ||
  die "Catalog import completed, but queueing coverage analysis failed"
echo "==> Coverage analysis queued. The worker creates a new report only if match status changes."
