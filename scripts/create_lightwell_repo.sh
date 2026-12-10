#!/usr/bin/env bash
#
# Creates Maven, Python, and npm repositories in Pulp and imports them into the
# application as lightwell repositories, then loads the local vulnerability,
# advisory, and package-mirror seed onto those repositories.
#
# Reads both lightwell_repos.json and lightwell_demo_repos.json, creates
# the corresponding Pulp remotes, repositories, and distributions under
# the appropriate domains, then runs the Go importer. Entries with an
# osv_path also get an (initially empty) file repository + distribution at
# that path to hold OSV advisory files for sync-lightwell-advisories.
#
# Idempotent: existing distributions (matched by base_path) are reused.
# SQL package seed defines which versions to put in Pulp, Pulp is filled from that,
# then import-lightwell-packages --force fills the mirror.
# The vulnerability seed is skipped when those rows already exist.
#
# Intended for local development against the Pulp instance started via docker-compose.
# Maven catalogs are seeded with uploaded POM + repository modify (pull-through
# GET does not create MavenPackage units that the packages API lists).
# npm catalogs are seeded with generated tarballs uploaded the same way.
#
# Maven repositories are created unversioned (versioned=false) by default, so
# content is stored directly instead of creating a repository version per
# modify. Set MAVEN_VERSIONED=true to create versioned Maven repositories
# instead. Python and npm repositories do not support unversioned mode and are
# always versioned; OSV file repositories stay versioned because they rely on
# publications (PULP_MANIFEST). The versioned flag can only be set when a
# repository is created, so existing repositories keep their current mode.
#
# Usage:
#   ./scripts/create_lightwell_repo.sh [--remote-url URL]
#
#
# Auth:
#   Basic auth (default): set PULP_USER and PULP_PASS
#   Cert auth: set PULP_CLIENT_CERT and PULP_CLIENT_KEY (and optionally PULP_CA_CERT)
#              Leave PULP_USER unset or empty to use cert auth.

set -euo pipefail

# ---------------------------------------------------------------------------
# Configuration (override with environment variables)
# ---------------------------------------------------------------------------

PULP_URL="${PULP_URL:-https://localhost:8443}"
PULP_USER="${PULP_USER:-}"
PULP_PASS="${PULP_PASS:-}"
PULP_CLIENT_CERT="${PULP_CLIENT_CERT:-}"
PULP_CLIENT_KEY="${PULP_CLIENT_KEY:-}"
PULP_CA_CERT="${PULP_CA_CERT:-}"
PULP_CONTENT_URL="${PULP_CONTENT_URL:-http://localhost:8081}"
DOMAIN="${DOMAIN:-lightwell}"
DEMO_DOMAIN="${DEMO_DOMAIN:-public-lightwell-demo}"
REMOTE_URL="${REMOTE_URL:-https://repo.maven.apache.org/maven2/}"
PYTHON_REMOTE_URL="${PYTHON_REMOTE_URL:-https://pypi.org/simple/}"
NPM_REMOTE_URL="${NPM_REMOTE_URL:-https://registry.npmjs.org}"
MAVEN_VERSIONED="${MAVEN_VERSIONED:-false}"
API_ROOT="/api/pulp"
SUFFIX="$(date +%s)"
REPO_DIR="$(cd "$(dirname "$0")/.."; pwd)"
LIGHTWELL_JSON="${REPO_DIR}/pkg/external_repos/lightwell_repos.json"
LIGHTWELL_DEMO_JSON="${REPO_DIR}/pkg/external_repos/lightwell_demo_repos.json"
LIGHTWELL_SEED_PSQL="${LIGHTWELL_SEED_PSQL:-sslmode=disable dbname=content user=content host=localhost port=5433 password=content}"
PYTHON_WHEEL_DIR="${REPO_DIR}/scripts/fixtures/python_wheels"

# If no user is set, default to basic auth with admin/password for backwards compat
if [[ -z "$PULP_USER" && -z "$PULP_CLIENT_CERT" ]]; then
  PULP_USER="admin"
  PULP_PASS="password"
fi

# ---------------------------------------------------------------------------
# Parse flags
# ---------------------------------------------------------------------------

while [[ $# -gt 0 ]]; do
  case "$1" in
    --remote-url) REMOTE_URL="$2"; shift 2 ;;
    *) echo "Unknown option: $1" >&2; exit 1 ;;
  esac
done

# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------

# Joins PULP_URL and a path without producing a double slash.
pulp_url() {
  local path="$1"
  printf '%s/%s\n' "${PULP_URL%/}" "${path#/}"
}

# Calls the Pulp REST API and returns the JSON response body.
# Uses cert auth when PULP_CLIENT_CERT is set, otherwise basic auth.
#   pulp_api <METHOD> <PATH> [BODY]
pulp_api() {
  local method="$1"
  local path="$2"
  local body="${3:-}"

  local -a args
  args=(-s -k -X "${method}" -H "Content-Type: application/json")
  if [[ -n "$PULP_CLIENT_CERT" ]]; then
    args+=(--cert "${PULP_CLIENT_CERT}")
    if [[ -n "$PULP_CLIENT_KEY" ]]; then
      args+=(--key "${PULP_CLIENT_KEY}")
    fi
    if [[ -n "$PULP_CA_CERT" ]]; then
      args+=(--cacert "${PULP_CA_CERT}")
    fi
  elif [[ -n "$PULP_USER" ]]; then
    args+=(-u "${PULP_USER}:${PULP_PASS}")
  fi

  if [[ -n "$body" ]]; then
    args+=(-d "$body")
  fi

  curl "${args[@]}" "$(pulp_url "$path")"
}

# Calls pulp_api to POST a resource, extracts a field from the response, and
# exits with a clear error if the field is missing.
#   pulp_create <LABEL> <PATH> <BODY> <JQ_FIELD>
#   Prints the extracted value and sets RESULT.
pulp_create() {
  local label="$1"
  local path="$2"
  local body="$3"
  local field="$4"

  local response
  response=$(pulp_api POST "$path" "$body")

  RESULT=$(echo "$response" | jq -r "$field")

  if [[ "$RESULT" == "null" ]]; then
    echo "ERROR: Failed to create ${label}:" >&2
    echo "$response" | jq . >&2
    exit 1
  fi
}

# Polls a Pulp task until it reaches a terminal state.
#   wait_for_task <TASK_HREF>
wait_for_task() {
  local task_href="$1"
  local max_attempts=60
  local state=""
  local i

  for ((i = 1; i <= max_attempts; i++)); do
    local task_response
    task_response=$(pulp_api GET "$task_href")
    state=$(echo "$task_response" | jq -r '.state')

    case "$state" in
      completed)
        return 0
        ;;
      failed|canceled|canceling)
        echo "ERROR: Task ${state}:" >&2
        echo "$task_response" | jq '.error' >&2
        exit 1
        ;;
      *)
        printf "    [%d/%d] state=%s\r" "$i" "$max_attempts" "$state"
        sleep .5
        ;;
    esac
  done

  echo "ERROR: Timed out waiting for task after ${max_attempts} attempts." >&2
  exit 1
}

# Ensures a Pulp domain exists, creating it if necessary.
#   ensure_domain <DOMAIN_NAME>
ensure_domain() {
  local domain_name="$1"

  echo "==> Looking up domain '${domain_name}'..."

  local domain_results
  domain_results=$(pulp_api GET "${API_ROOT}/default/api/v3/domains/?name=${domain_name}")
  local domain_count
  domain_count=$(echo "$domain_results" | jq -r '.count')

  if [[ "$domain_count" == "0" ]]; then
    echo "    Domain not found, creating..."
    pulp_create "domain" \
      "${API_ROOT}/default/api/v3/domains/" \
      "{
        \"name\": \"${domain_name}\",
        \"storage_class\": \"pulpcore.app.models.storage.FileSystem\",
        \"storage_settings\": {\"location\": \"/var/lib/pulp/${domain_name}/\"},
        \"pulp_labels\": {\"contentsources\": \"true\"}
      }" \
      '.pulp_href'
    echo "    Created domain: ${RESULT}"
  else
    RESULT=$(echo "$domain_results" | jq -r '.results[0].pulp_href')
    echo "    Domain already exists: ${RESULT}"
  fi
}

# Looks up a distribution by base_path. Sets RESULT to pulp_href or empty.
#   find_distribution_by_base_path <DOMAIN_NAME> <DIST_API_TYPE> <BASE_PATH>
find_distribution_by_base_path() {
  local domain_name="$1"
  local dist_api_type="$2"
  local base_path="$3"
  local encoded_base_path
  encoded_base_path=$(jq -nr --arg p "$base_path" '$p|@uri')

  local dist_results
  dist_results=$(pulp_api GET \
    "${API_ROOT}/${domain_name}/api/v3/distributions/${dist_api_type}/?base_path=${encoded_base_path}")
  local dist_count
  dist_count=$(echo "$dist_results" | jq -r '.count // 0')

  if [[ "$dist_count" != "0" && "$dist_count" != "null" ]]; then
    RESULT=$(echo "$dist_results" | jq -r '.results[0].pulp_href')
  else
    RESULT=""
  fi
}

# Ensures a remote, repository, and distribution exist in Pulp for the given
# type. Reuses an existing distribution matched by base_path.
# Sets REPO_HREF to the maven, python, or npm repository href.
#   ensure_pulp_repo <DOMAIN_NAME> <TYPE> <BASE_PATH> <REMOTE_URL>
#   TYPE is "maven", "python", or "npm"
ensure_pulp_repo() {
  local domain_name="$1"
  local repo_type="$2"
  local base_path="$3"
  local url="$4"

  local api_type dist_api_type
  case "$repo_type" in
    maven)  api_type="maven/maven";   dist_api_type="maven/maven" ;;
    python) api_type="python/python"; dist_api_type="python/pypi" ;;
    npm)    api_type="npm/npm";       dist_api_type="npm/npm" ;;
    *)      echo "ERROR: Unsupported repo type: ${repo_type}" >&2; exit 1 ;;
  esac

  echo "==> Looking up ${repo_type} distribution (base_path=${base_path})..."
  find_distribution_by_base_path "$domain_name" "$dist_api_type" "$base_path"
  if [[ -n "$RESULT" ]]; then
    echo "    Distribution already exists: ${RESULT}"
    local dist_json
    dist_json=$(pulp_api GET "$RESULT")
    REPO_HREF=$(echo "$dist_json" | jq -r '.repository // empty')
    if [[ -z "$REPO_HREF" || "$REPO_HREF" == "null" ]]; then
      local dist_name encoded_name repo_results
      dist_name=$(echo "$dist_json" | jq -r '.name')
      encoded_name=$(jq -nr --arg p "$dist_name" '$p|@uri')
      repo_results=$(pulp_api GET \
        "${API_ROOT}/${domain_name}/api/v3/repositories/${api_type}/?name=${encoded_name}")
      REPO_HREF=$(echo "$repo_results" | jq -r '.results[0].pulp_href // empty')
    fi
    if [[ -z "$REPO_HREF" || "$REPO_HREF" == "null" ]]; then
      echo "ERROR: Could not resolve repository href for distribution ${base_path}" >&2
      echo "$dist_json" | jq . >&2
      exit 1
    fi
    echo "    Repository: ${REPO_HREF}"
    if [[ "$repo_type" == "maven" ]]; then
      local existing_versioned
      existing_versioned=$(pulp_api GET "$REPO_HREF" | jq -r 'if .versioned == null then true else .versioned end')
      echo "    Repository versioned: ${existing_versioned}"
    fi
    return 0
  fi

  local name_slug
  name_slug=$(echo "$base_path" | tr '/' '-')

  echo "==> Creating ${repo_type} remote -> ${url}..."
  pulp_create "remote" \
    "${API_ROOT}/${domain_name}/api/v3/remotes/${api_type}/" \
    "{\"name\": \"${name_slug}-remote-${SUFFIX}\", \"url\": \"${url}\"}" \
    '.pulp_href'
  local remote_href="$RESULT"
  echo "    Remote: ${remote_href}"

  local repo_body
  repo_body=$(jq -n --arg name "${name_slug}-repo-${SUFFIX}" --arg remote "$remote_href" \
    '{name: $name, remote: $remote}')
  if [[ "$repo_type" == "maven" && "$MAVEN_VERSIONED" != "true" ]]; then
    repo_body=$(echo "$repo_body" | jq '. + {versioned: false}')
    echo "==> Creating unversioned ${repo_type} repository..."
  else
    echo "==> Creating ${repo_type} repository..."
  fi
  pulp_create "repository" \
    "${API_ROOT}/${domain_name}/api/v3/repositories/${api_type}/" \
    "$repo_body" \
    '.pulp_href'
  local repo_href="$RESULT"
  echo "    Repository: ${repo_href}"

  echo "==> Creating ${repo_type} distribution (base_path=${base_path})..."
  pulp_create "distribution" \
    "${API_ROOT}/${domain_name}/api/v3/distributions/${dist_api_type}/" \
    "{
      \"name\": \"${base_path}\",
      \"base_path\": \"${base_path}\",
      \"repository\": \"${repo_href}\",
      \"remote\": \"${remote_href}\"
    }" \
    '.task'
  local task_href="$RESULT"

  echo "==> Waiting for distribution task to complete..."
  wait_for_task "$task_href"
  echo "    Distribution created successfully."
  REPO_HREF="$repo_href"
}

# Ensures an empty file repository + distribution exist to hold OSV advisory
# files for an allowlist entry's osv_path. The osv_path is relative to the
# content path prefix, so its first segment is the Pulp domain and the rest is
# the distribution base_path (e.g. lightwell/osv/java/remediated ->
# domain "lightwell", base_path "osv/java/remediated").
# The repository autopublishes with a PULP_MANIFEST, and version 0 is published
# up front so sync-lightwell-advisories can fetch an (empty) manifest right away.
# Reuses an existing distribution matched by base_path.
#   ensure_osv_file_repo <OSV_PATH>
ensure_osv_file_repo() {
  local osv_path="${1#/}"
  osv_path="${osv_path%/}"
  local domain_name="${osv_path%%/*}"
  local base_path="${osv_path#*/}"

  if [[ -z "$domain_name" || -z "$base_path" || "$base_path" == "$osv_path" ]]; then
    echo "ERROR: Invalid osv_path '${1}' (expected <domain>/<base_path>)" >&2
    exit 1
  fi

  echo "==> Looking up OSV file distribution (domain=${domain_name}, base_path=${base_path})..."
  find_distribution_by_base_path "$domain_name" "file/file" "$base_path"
  if [[ -n "$RESULT" ]]; then
    echo "    Distribution already exists: ${RESULT}"
    return 0
  fi

  if [[ "$domain_name" != "$DOMAIN" && "$domain_name" != "$DEMO_DOMAIN" ]]; then
    ensure_domain "$domain_name"
  fi

  local name_slug
  name_slug=$(echo "$base_path" | tr '/' '-')

  echo "==> Creating OSV file repository..."
  pulp_create "file repository" \
    "${API_ROOT}/${domain_name}/api/v3/repositories/file/file/" \
    "{\"name\": \"${name_slug}-repo-${SUFFIX}\", \"autopublish\": true, \"manifest\": \"PULP_MANIFEST\"}" \
    '.pulp_href'
  local repo_href="$RESULT"
  echo "    Repository: ${repo_href}"

  echo "==> Publishing initial (empty) OSV file repository version..."
  pulp_create "file publication" \
    "${API_ROOT}/${domain_name}/api/v3/publications/file/file/" \
    "{\"repository\": \"${repo_href}\", \"manifest\": \"PULP_MANIFEST\"}" \
    '.task'
  wait_for_task "$RESULT"

  echo "==> Creating OSV file distribution (base_path=${base_path})..."
  pulp_create "file distribution" \
    "${API_ROOT}/${domain_name}/api/v3/distributions/file/file/" \
    "{
      \"name\": \"${domain_name}-${name_slug}\",
      \"base_path\": \"${base_path}\",
      \"repository\": \"${repo_href}\"
    }" \
    '.task'
  wait_for_task "$RESULT"
  echo "    OSV distribution created: ${PULP_CONTENT_URL%/}/api/pulp-content/${osv_path}/"
}

# Uploads a Maven POM and returns the artifact pulp_href in RESULT.
#   upload_maven_pom <DOMAIN_NAME> <RELATIVE_PATH> <POM_BODY>
upload_maven_pom() {
  local domain_name="$1"
  local relative_path="$2"
  local pom_body="$3"

  local tmp
  tmp="$(mktemp)"
  printf '%s' "$pom_body" >"$tmp"

  local -a args
  args=(-s -k -X POST)
  if [[ -n "$PULP_CLIENT_CERT" ]]; then
    args+=(--cert "${PULP_CLIENT_CERT}")
    if [[ -n "$PULP_CLIENT_KEY" ]]; then
      args+=(--key "${PULP_CLIENT_KEY}")
    fi
    if [[ -n "$PULP_CA_CERT" ]]; then
      args+=(--cacert "${PULP_CA_CERT}")
    fi
  elif [[ -n "$PULP_USER" ]]; then
    args+=(-u "${PULP_USER}:${PULP_PASS}")
  fi
  args+=(-F "file=@${tmp};filename=$(basename "$relative_path")" -F "relative_path=${relative_path}" -F "overwrite=true")

  local response
  response=$(curl "${args[@]}" "$(pulp_url "${API_ROOT}/${domain_name}/api/v3/content/maven/artifact/")")
  rm -f "$tmp"

  RESULT=$(echo "$response" | jq -r '.pulp_href // empty')
  if [[ -n "$RESULT" && "$RESULT" != "null" ]]; then
    return 0
  fi

  local task_href
  task_href=$(echo "$response" | jq -r '.task // empty')
  if [[ -z "$task_href" || "$task_href" == "null" ]]; then
    echo "ERROR: Failed to upload ${relative_path}:" >&2
    echo "$response" | jq . >&2
    exit 1
  fi
  wait_for_task "$task_href"
  local task_response
  task_response=$(pulp_api GET "$task_href")
  RESULT=$(echo "$task_response" | jq -r '.created_resources[0] // empty')
  if [[ -z "$RESULT" || "$RESULT" == "null" ]]; then
    echo "ERROR: Upload task for ${relative_path} created no resources:" >&2
    echo "$task_response" | jq . >&2
    exit 1
  fi
}

# Removes all content units from a Pulp repository (maven, python, or npm).
#   clear_repository_content <REPO_HREF>
clear_repository_content() {
  local repo_href="$1"
  local body
  body=$(jq -n '{remove_content_units: ["*"]}')
  pulp_create "repository modify" "${repo_href}modify/" "$body" '.task'
  echo "    Clearing existing content in ${repo_href}..."
  if ! wait_for_task_or_warn "$RESULT"; then
    echo "ERROR: Failed to clear repository ${repo_href}" >&2
    exit 1
  fi
}

# Uploads a per-repo Maven marker POM so pulp_maven prefix metadata stays unique
# across repos/domains (see seed_maven_packages). Sets RESULT to the artifact href.
#   upload_maven_repo_marker <DOMAIN_NAME> <BASE_PATH>
upload_maven_repo_marker() {
  local domain_name="$1"
  local base_path="$2"
  local marker_slug
  marker_slug=$(printf '%s-%s' "$domain_name" "$base_path" | tr -c 'a-zA-Z0-9' '-')
  upload_maven_pom "$domain_name" \
    "csseed/${marker_slug}/marker/1.0.0/marker-1.0.0.pom" \
    "<?xml version=\"1.0\"?>
<project>
  <modelVersion>4.0.0</modelVersion>
  <groupId>csseed.${marker_slug}</groupId>
  <artifactId>marker</artifactId>
  <version>1.0.0</version>
</project>
"
}

# BASE_PATH is used to give each repo a uniquely-namespaced marker package.
# pulp_maven derives a repo's .meta/prefixes.txt from the first two segments of
# each package's group_id; that file's content is deterministic (no timestamp),
# so two repos with the same package set produce a byte-identical prefixes.txt
# and thus the same sha256. MavenMetadata.sha256 is globally unique, but
# pulp_maven's IntegrityError recovery does a domain-scoped lookup, so a second
# domain seeding identical content crashes the modify task with
# "MavenMetadata matching query does not exist". The per-repo marker guarantees
# a unique prefix (hence a unique prefixes.txt) so the collision cannot happen.
#   seed_maven_packages <DOMAIN_NAME> <REPO_HREF> <BASE_PATH>
seed_maven_packages() {
  local domain_name="$1"
  local repo_href="$2"
  local base_path="$3"

  local pkg_json pkg_count
  pkg_json=$(pulp_api GET "${repo_href}packages/?limit=1")
  pkg_count=$(echo "$pkg_json" | jq -r '.count // 0')
  if [[ "$pkg_count" != "0" && "$pkg_count" != "null" ]]; then
    echo "    Maven catalog already has ${pkg_count} package(s); skipping seed."
    return 0
  fi

  echo "    Seeding per-repo Maven marker..."

  local -a content_hrefs=()
  upload_maven_repo_marker "$domain_name" "$base_path"
  content_hrefs+=("$RESULT")

  local body
  body=$(jq -n --args '{add_content_units: $ARGS.positional}' "${content_hrefs[@]}")

  local attempt
  for attempt in 1 2; do
    pulp_create "repository modify" "${repo_href}modify/" "$body" '.task'
    echo "    Waiting for modify task (attempt ${attempt})..."
    if wait_for_task_or_warn "$RESULT"; then
      echo "    Seeded marker package into ${base_path}."
      return 0
    fi
    sleep .5
  done
  echo "WARN: Maven marker seed failed for ${repo_href}; packages/ may be empty." >&2
}

# Like wait_for_task but returns 1 on failure instead of exiting.
wait_for_task_or_warn() {
  local task_href="$1"
  local max_attempts=60
  local state=""
  local i

  for ((i = 1; i <= max_attempts; i++)); do
    local task_response
    task_response=$(pulp_api GET "$task_href")
    state=$(echo "$task_response" | jq -r '.state')

    case "$state" in
      completed)
        return 0
        ;;
      failed|canceled|canceling)
        echo "WARN: Task ${state}:" >&2
        echo "$task_response" | jq '.error' >&2
        return 1
        ;;
      *)
        printf "    [%d/%d] state=%s\r" "$i" "$max_attempts" "$state"
        sleep .5
        ;;
    esac
  done

  echo "WARN: Timed out waiting for task after ${max_attempts} attempts." >&2
  return 1
}

# Uploads a Python wheel into a repository if missing.
#   upload_python_wheel <DOMAIN_NAME> <REPO_HREF> <WHEEL_PATH>
upload_python_wheel() {
  local domain_name="$1"
  local repo_href="$2"
  local artifact="$3"

  local filename encoded_filename repo_version encoded_version existing response task_href
  filename=$(basename "$artifact")
  encoded_filename=$(jq -nr --arg value "$filename" '$value|@uri')
  repo_version=$(pulp_api GET "$repo_href" | jq -er '.latest_version_href')
  encoded_version=$(jq -nr --arg value "$repo_version" '$value|@uri')
  existing=$(pulp_api GET \
    "${API_ROOT}/${domain_name}/api/v3/content/python/packages/?filename=${encoded_filename}&repository_version=${encoded_version}" \
    | jq -er '.count')
  if (( existing > 0 )); then
    echo "      Already present: ${filename}"
    return 0
  fi

  local -a args=(-sS -k --fail-with-body -F "relative_path=${filename}" -F "repository=${repo_href}" -F "file=@${artifact}")
  if [[ -n "$PULP_CLIENT_CERT" ]]; then
    args+=(--cert "$PULP_CLIENT_CERT")
    if [[ -n "$PULP_CLIENT_KEY" ]]; then
      args+=(--key "$PULP_CLIENT_KEY")
    fi
    if [[ -n "$PULP_CA_CERT" ]]; then
      args+=(--cacert "$PULP_CA_CERT")
    fi
  elif [[ -n "$PULP_USER" ]]; then
    args+=(-u "${PULP_USER}:${PULP_PASS}")
  fi

  response=$(curl "${args[@]}" "$(pulp_url "${API_ROOT}/${domain_name}/api/v3/content/python/packages/")")
  task_href=$(echo "$response" | jq -er '.task')
  wait_for_task "$task_href"
  echo "      Uploaded: ${filename}"
}

# Seeds Maven catalog content from rows already in the app database mirror.
#   seed_maven_repo_from_db <DOMAIN_NAME> <REPO_HREF> <BASE_PATH> <TSV_ROWS>
seed_maven_repo_from_db() {
  local domain_name="$1"
  local repo_href="$2"
  local base_path="$3"
  local rows_tsv="$4"

  echo "    Seeding Maven packages for ${base_path} from database catalog..."
  clear_repository_content "$repo_href"

  local -a content_hrefs=()
  upload_maven_repo_marker "$domain_name" "$base_path"
  content_hrefs+=("$RESULT")

  local group artifact version group_path relative_path
  while IFS=$'\t' read -r group artifact version; do
    [[ -n "$group" ]] || continue
    group_path="${group//.//}"
    relative_path="${group_path}/${artifact}/${version}/${artifact}-${version}.pom"
    upload_maven_pom "$domain_name" "$relative_path" \
      "<?xml version=\"1.0\"?>
<project>
  <modelVersion>4.0.0</modelVersion>
  <groupId>${group}</groupId>
  <artifactId>${artifact}</artifactId>
  <version>${version}</version>
</project>
"
    content_hrefs+=("$RESULT")
    echo "      ...${group}:${artifact}:${version}"
  done < "$rows_tsv"

  local body
  body=$(jq -n --args '{add_content_units: $ARGS.positional}' "${content_hrefs[@]}")

  local attempt
  for attempt in 1 2; do
    pulp_create "repository modify" "${repo_href}modify/" "$body" '.task'
    echo "    Waiting for modify task (attempt ${attempt})..."
    if wait_for_task_or_warn "$RESULT"; then
      echo "    Seeded $(( ${#content_hrefs[@]} - 1 )) Maven packages (+ marker) into ${base_path}."
      return 0
    fi
    sleep .5
  done
  echo "WARN: Maven seed from database failed for ${repo_href}; packages/ may be incomplete." >&2
}

# Seeds Python catalog content from rows already in the app database mirror.
#   seed_python_repo_from_db <DOMAIN_NAME> <REPO_HREF> <BASE_PATH> <TSV_ROWS>
seed_python_repo_from_db() {
  local domain_name="$1"
  local repo_href="$2"
  local base_path="$3"
  local rows_tsv="$4"

  echo "    Seeding Python packages for ${base_path} from database catalog..."
  clear_repository_content "$repo_href"

  local name version wheel_path
  while IFS=$'\t' read -r name version; do
    [[ -n "$name" ]] || continue
    wheel_path="${PYTHON_WHEEL_DIR}/${name}/${version}.whl"
    if [[ ! -f "$wheel_path" ]]; then
      echo "ERROR: Missing wheel fixture: ${wheel_path}" >&2
      exit 1
    fi
    upload_python_wheel "$domain_name" "$repo_href" "$wheel_path"
    echo "      ...${name}==${version}"
  done < "$rows_tsv"
}

# Uploads one generated npm package. Sets RESULT to the content href.
# name and version use --form-string because curl treats @ in -F values as a file.
#   upload_npm_package <DOMAIN_NAME> <PACKAGE_NAME> <VERSION>
upload_npm_package() {
  local domain_name="$1"
  local package_name="$2"
  local version="$3"
  local work tarball response
  work="$(mktemp -d)"
  mkdir -p "${work}/package"
  jq -n --arg name "$package_name" --arg version "$version" '{name:$name, version:$version}' > "${work}/package/package.json"
  tarball="${work}/package.tgz"
  tar -C "$work" -czf "$tarball" package

  local -a args=(-sS -k --fail-with-body --form-string "name=${package_name}" --form-string "version=${version}" -F "file=@${tarball};filename=package.tgz")
  if [[ -n "$PULP_CLIENT_CERT" ]]; then
    args+=(--cert "$PULP_CLIENT_CERT")
    if [[ -n "$PULP_CLIENT_KEY" ]]; then
      args+=(--key "$PULP_CLIENT_KEY")
    fi
    if [[ -n "$PULP_CA_CERT" ]]; then
      args+=(--cacert "$PULP_CA_CERT")
    fi
  elif [[ -n "$PULP_USER" ]]; then
    args+=(-u "${PULP_USER}:${PULP_PASS}")
  fi

  response=$(curl "${args[@]}" "$(pulp_url "${API_ROOT}/${domain_name}/api/v3/content/npm/packages/upload/")") || {
    echo "ERROR: npm upload failed for ${package_name}@${version}" >&2
    echo "$response" >&2
    rm -rf "$work"
    exit 1
  }
  RESULT=$(echo "$response" | jq -er '.pulp_href')
  rm -rf "$work"
}

# Seeds npm catalog content from rows already in the app database mirror.
#   seed_npm_repo_from_db <DOMAIN_NAME> <REPO_HREF> <BASE_PATH> <TSV_ROWS>
seed_npm_repo_from_db() {
  local domain_name="$1"
  local repo_href="$2"
  local base_path="$3"
  local rows_tsv="$4"

  echo "    Seeding npm packages for ${base_path} from database catalog..."
  clear_repository_content "$repo_href"

  local -a content_hrefs=()
  local group name version package_name
  while IFS=$'\t' read -r group name version; do
    [[ -n "$name" ]] || continue
    if [[ -z "$group" || "$group" == "-" ]]; then
      package_name="$name"
    else
      package_name="${group}/${name}"
    fi
    upload_npm_package "$domain_name" "$package_name" "$version"
    content_hrefs+=("$RESULT")
    echo "      ...${package_name}@${version}"
  done < "$rows_tsv"

  if (( ${#content_hrefs[@]} == 0 )); then
    echo "    No npm packages to add for ${base_path}."
    return 0
  fi

  local body
  body=$(jq -n --args '{add_content_units: $ARGS.positional}' "${content_hrefs[@]}")
  pulp_create "repository modify" "${repo_href}modify/" "$body" '.task'
  echo "    Waiting for modify task..."
  if ! wait_for_task_or_warn "$RESULT"; then
    echo "ERROR: npm seed from database failed for ${repo_href}" >&2
    exit 1
  fi
  echo "    Seeded ${#content_hrefs[@]} npm packages into ${base_path}."
}

# Loads catalog package versions from Postgres and uploads them into Pulp.
#   seed_pulp_catalog_from_database <DOMAIN_NAME>
seed_pulp_catalog_from_database() {
  local domain_name="$1"
  local catalog_tsv
  catalog_tsv="$(mktemp)"
  psql "$LIGHTWELL_SEED_PSQL" -v ON_ERROR_STOP=1 -tA -F $'\t' -c "
    SELECT
        CASE rc.name
            WHEN 'lightwell/java/validated' THEN 'java/validated'
            WHEN 'lightwell/java/remediated' THEN 'java/remediated'
            WHEN 'lightwell/java/predisclosure' THEN 'java/predisclosure'
            WHEN 'lightwell/python/validated' THEN 'python/validated'
            WHEN 'lightwell/python/remediated' THEN 'python/remediated'
            WHEN 'lightwell/python/predisclosure' THEN 'python/predisclosure'
            WHEN 'lightwell/javascript/validated' THEN 'javascript/validated'
            WHEN 'lightwell/javascript/remediated' THEN 'javascript/remediated'
        END AS base_path,
        r.content_type,
        lp.package_group,
        lp.name AS package_name,
        lpv.version
    FROM lightwell_package_versions lpv
    JOIN lightwell_packages lp ON lp.uuid = lpv.lightwell_package_uuid
    JOIN repository_configurations rc ON rc.uuid = lpv.repository_configuration_uuid
    JOIN repositories r ON r.uuid = rc.repository_uuid
    WHERE rc.org_id = '-3'
        AND rc.deleted_at IS NULL
        AND rc.name IN (
            'lightwell/java/validated',
            'lightwell/java/remediated',
            'lightwell/java/predisclosure',
            'lightwell/python/validated',
            'lightwell/python/remediated',
            'lightwell/python/predisclosure',
            'lightwell/javascript/validated',
            'lightwell/javascript/remediated'
        )
    ORDER BY base_path, lp.package_group, lp.name, lpv.version;
  " >"$catalog_tsv"

  local base_path content_type
  for base_path in java/validated java/remediated java/predisclosure python/validated python/remediated python/predisclosure javascript/validated javascript/remediated; do
    local repo_rows
    repo_rows="$(mktemp)"
    awk -F '\t' -v bp="$base_path" '$1 == bp { print }' "$catalog_tsv" >"$repo_rows"
    if [[ ! -s "$repo_rows" ]]; then
      rm -f "$repo_rows"
      continue
    fi
    content_type=$(head -n1 "$repo_rows" | cut -f2)
    echo ""
    echo "==> Seeding Pulp catalog (${base_path}) from database..."
    local dist_api_type
    case "$content_type" in
      maven) dist_api_type="maven/maven" ;;
      python) dist_api_type="python/pypi" ;;
      npm) dist_api_type="npm/npm" ;;
      *)
        echo "ERROR: Unsupported content type ${content_type} for ${base_path}" >&2
        rm -f "$repo_rows"
        exit 1
        ;;
    esac
    find_distribution_by_base_path "$domain_name" "$dist_api_type" "$base_path"
    if [[ -z "$RESULT" ]]; then
      echo "ERROR: Distribution not found for ${base_path} in domain ${domain_name}" >&2
      rm -f "$repo_rows"
      exit 1
    fi
    local distribution repo_href
    distribution=$(pulp_api GET "$RESULT")
    repo_href=$(echo "$distribution" | jq -er '.repository')
    case "$content_type" in
      maven)
        local maven_rows
        maven_rows="$(mktemp)"
        cut -f3,4,5 "$repo_rows" >"$maven_rows"
        seed_maven_repo_from_db "$domain_name" "$repo_href" "$base_path" "$maven_rows"
        rm -f "$maven_rows"
        ;;
      python)
        local python_rows
        python_rows="$(mktemp)"
        cut -f4,5 "$repo_rows" >"$python_rows"
        seed_python_repo_from_db "$domain_name" "$repo_href" "$base_path" "$python_rows"
        rm -f "$python_rows"
        ;;
      npm)
        local npm_rows
        npm_rows="$(mktemp)"
        cut -f3,4,5 "$repo_rows" >"$npm_rows"
        seed_npm_repo_from_db "$domain_name" "$repo_href" "$base_path" "$npm_rows"
        rm -f "$npm_rows"
        ;;
    esac
    rm -f "$repo_rows"
  done
  rm -f "$catalog_tsv"
}

# Ensures repos from a JSON allowlist file under the given domain.
#   create_repos_from_json <DOMAIN_NAME> <JSON_FILE>
create_repos_from_json() {
  local domain_name="$1"
  local json_file="$2"

  local repo_count
  repo_count=$(jq length "${json_file}")
  echo "    Found ${repo_count} repo(s) in $(basename "${json_file}")."

  for idx in $(seq 0 $((repo_count - 1))); do
    local entry_name entry_type entry_base_path
    entry_name=$(jq -r ".[$idx].name" "${json_file}")
    entry_type=$(jq -r ".[$idx].type" "${json_file}")
    entry_base_path=$(jq -r ".[$idx].base_path" "${json_file}")

    echo ""
    echo "--- [$(( idx + 1 ))/${repo_count}] ${entry_name} (${entry_type}) ---"

    case "$entry_type" in
      maven)
        ensure_pulp_repo "$domain_name" maven "$entry_base_path" "$REMOTE_URL"
        if [[ "$entry_base_path" != "java/validated" && "$entry_base_path" != "java/remediated" && "$entry_base_path" != "java/predisclosure" ]]; then
          seed_maven_packages "$domain_name" "$REPO_HREF" "$entry_base_path"
        fi
        ;;
      python)
        ensure_pulp_repo "$domain_name" python "$entry_base_path" "$PYTHON_REMOTE_URL"
        ;;
      npm)
        ensure_pulp_repo "$domain_name" npm "$entry_base_path" "$NPM_REMOTE_URL"
        ;;
      *)
        echo "WARN: Skipping unsupported type '${entry_type}' for ${entry_name}"
        continue
        ;;
    esac

    local entry_osv_path
    entry_osv_path=$(jq -r ".[$idx].osv_path // empty" "${json_file}")
    if [[ -n "$entry_osv_path" ]]; then
      ensure_osv_file_repo "$entry_osv_path"
    fi
  done
}

# ---------------------------------------------------------------------------
# Step 1: Create lightwell repos under the "lightwell" domain
# ---------------------------------------------------------------------------

ensure_domain "$DOMAIN"

echo ""
echo "==> Creating lightwell repos under domain '${DOMAIN}'..."
create_repos_from_json "$DOMAIN" "$LIGHTWELL_JSON"

# ---------------------------------------------------------------------------
# Step 2: Create demo repos under the "public-lightwell-demo" domain
# ---------------------------------------------------------------------------

echo ""
ensure_domain "$DEMO_DOMAIN"

echo ""
echo "==> Creating demo repos under domain '${DEMO_DOMAIN}'..."
create_repos_from_json "$DEMO_DOMAIN" "$LIGHTWELL_DEMO_JSON"

# ---------------------------------------------------------------------------
# Step 3: Import all repos via the application's lightwell import
# ---------------------------------------------------------------------------

echo ""
echo "==> Importing repositories into the application..."

import_err=0
(cd "${REPO_DIR}" && FEATURES_LIGHTWELL_ENABLED=true CLIENTS_PULP_USERNAME="${PULP_USER}" CLIENTS_PULP_PASSWORD="${PULP_PASS}" go run ./cmd/external-repos/main.go import) || import_err=$?

if [[ "$import_err" -ne 0 ]]; then
  echo "ERROR: import failed (exit code ${import_err})" >&2
  exit 1
fi

# ---------------------------------------------------------------------------
# Step 4: Seed vulnerabilities, advisories, and the package mirror (SQL)
# ---------------------------------------------------------------------------

echo ""
echo "==> Seeding lightwell vulnerabilities, advisories, and package mirror..."
"${REPO_DIR}/scripts/seed_lightwell_dev.sh"

# ---------------------------------------------------------------------------
# Step 5: Upload catalog packages into Pulp from the SQL package seed
# ---------------------------------------------------------------------------

echo ""
echo "==> Seeding Pulp catalog from database (domain ${DOMAIN})..."
seed_pulp_catalog_from_database "$DOMAIN"

# ---------------------------------------------------------------------------
# Step 6: Fill the package mirror from Pulp
# ---------------------------------------------------------------------------

echo ""
echo "==> Importing lightwell packages into the mirror..."

import_err=0
(cd "${REPO_DIR}" && FEATURES_LIGHTWELL_ENABLED=true CLIENTS_PULP_USERNAME="${PULP_USER}" CLIENTS_PULP_PASSWORD="${PULP_PASS}" go run ./cmd/external-repos/main.go import-lightwell-packages --force) || import_err=$?

if [[ "$import_err" -ne 0 ]]; then
  echo "ERROR: import packages failed (exit code ${import_err})" >&2
  exit 1
fi

# ---------------------------------------------------------------------------
# Done
# ---------------------------------------------------------------------------

echo ""
echo "Done! Repositories created in Pulp, imported into the application, and seeded."
echo ""
echo "  Auth mode:    $(if [[ -n "$PULP_CLIENT_CERT" ]]; then echo "cert"; else echo "basic"; fi)"
echo "  Domain:       ${DOMAIN} ($(jq length "${LIGHTWELL_JSON}") repos)"
echo "  Demo domain:  ${DEMO_DOMAIN} ($(jq length "${LIGHTWELL_DEMO_JSON}") repos)"
