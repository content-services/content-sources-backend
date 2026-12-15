#!/bin/bash

# Runs the whole local Copr ingest check: starts the consumer and task worker, sends every
# fixture in order, waits for the snapshots, and asserts on the ingest metrics.
#
# Run it through 'make copr-verify', which builds the binary and passes COMPOSE_COMMAND in.
#
# It starts its own content-sources, so it can't overlap with 'make run': every invocation binds
# :8000 for the liveness ping, whether or not "api" is among its arguments. The liveness checks
# below turn that into an immediate, accurate error instead of a timeout - and a shared
# content-sources-copr group would be wrong anyway, since the topic has one partition and only
# one member would ever receive a fixture.
#
# See docs/workflows/partner_repositories/testing-copr-ingestion.md

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
readonly REPO_ROOT
cd "${REPO_ROOT}"

usage() {
	cat >&2 <<'EOF'
Usage: verify.sh

Environment:
  COMPOSE_COMMAND      required, the compose invocation to reach the kafka container;
                       'make copr-verify' passes it
  CONTENT_SOURCES_BIN  the content-sources binary to run, default release/content-sources
  COPR_WAIT_SECONDS    how long to wait for the consumer to join and for each task, default 120
  COPR_TOPIC, COPR_GROUP_ID, COPR_FIXTURE_DIR, COPR_METRICS_URL
                       as defined in mk/variables.mk
EOF
	exit "${1:-2}"
}

[[ $# -eq 0 ]] || { [[ "$1" == "-h" || "$1" == "--help" ]] && usage 0 || usage; }

MAKE="${MAKE:-make}"
COPR_TOPIC="${COPR_TOPIC:-copr.build.events}"
COPR_GROUP_ID="${COPR_GROUP_ID:-content-sources-copr}"
COPR_FIXTURE_DIR="${COPR_FIXTURE_DIR:-${REPO_ROOT}/test/kafka/copr}"
COPR_METRICS_URL="${COPR_METRICS_URL:-http://localhost:9000/metrics}"
WAIT_SECONDS="${COPR_WAIT_SECONDS:-120}"
BIN="${CONTENT_SOURCES_BIN:-${REPO_ROOT}/release/content-sources}"

# Every fixture, in the order they are sent, with what the consumer should do with each:
#
#   snapshot  enqueues a task, so its Pulp hrefs have to be real: the fixture is read from
#             generated/ and 'make copr-pulp-setup' has to have written it
#   invalid   skipped before Pulp is touched, counted under outcome="invalid"
#   ignored   an event type we don't act on, not counted at all
#
# The snapshot ones are COPR_GENERATED_FIXTURES in mk/copr.mk, which copr-send reads.
#
# raw-build-end is a raw Copr message rather than a CloudEvent, so its event type is in a 'topic'
# record header that copr-send adds (COPR_RAW_FIXTURES in mk/copr.mk). It builds in a repository of
# its own, so it can be sent in the same run as the CloudEvent fixtures.
FIXTURES=(
	"build-end snapshot"
	"build-end-second-build snapshot"
	"raw-build-end snapshot"
	"build-end-missing-fields invalid"
	"build-end-data-only invalid"
	"build-end-unexpected-type ignored"
)

# Startup failures that mean copr-ingest will never join the group, so waiting is pointless
readonly STARTUP_ERRORS='copr-ingest: (unusable kafka cluster|error getting sarama config|failed to create kafka consumer|failed to create task queue)'

if [[ -z "${COMPOSE_COMMAND:-}" ]]; then
	echo "error: COMPOSE_COMMAND isn't set; run this through 'make copr-verify'" >&2
	exit 1
fi
# COMPOSE_COMMAND is 'VAR=value ... podman-compose ...'. Expanding it into an array drops the
# assignments' meaning - the shell has finished looking for them by then - so 'env' applies them.
eval "compose=(env ${COMPOSE_COMMAND})"

if [[ ! -x "${BIN}" ]]; then
	echo "error: \"${BIN}\" isn't an executable; run 'make copr-verify', or build it first" >&2
	exit 1
fi

# The committed fixtures of the same name hold placeholder hrefs, so a missing generated/ copy is
# an error rather than something to fall back to.
for entry in "${FIXTURES[@]}"; do
	read -r name outcome <<<"${entry}"
	[[ "${outcome}" == "snapshot" ]] || continue
	if [[ ! -f "${COPR_FIXTURE_DIR}/generated/${name}.json" ]]; then
		echo "error: ${COPR_FIXTURE_DIR}/generated/ is missing ${name}.json, run 'make copr-pulp-setup' first" >&2
		exit 1
	fi
done

# The service reads these over configs/config.yaml, so a shell set up for 'make copr-watch-it'
# against real IT Kafka quietly sends this run there as well - where the local CA in
# it_kafka.capath signs nothing, and the consumer fails with "certificate signed by unknown
# authority" once per broker.
overrides=()
for var in IT_KAFKA_BOOTSTRAP_SERVERS IT_KAFKA_SASL_USERNAME IT_KAFKA_SASL_PASSWORD \
	IT_KAFKA_SASL_MECHANISM IT_KAFKA_SASL_PROTOCOL IT_KAFKA_CAPATH; do
	[[ -z "${!var:-}" ]] || overrides+=("${var}")
done
if [[ ${#overrides[@]} -gt 0 ]]; then
	echo "note: ${overrides[*]} are set, and override configs/config.yaml for the consumer below."
	echo "      Unset them to test against the compose broker."
fi

LOG="$(mktemp -t copr-verify.XXXXXX.log)"
readonly LOG

# zerolog colours the console writer, which the greps below would otherwise have to match around
strip_ansi() {
	sed -e "s/$(printf '\033')\[[0-9;]*m//g" "${LOG}"
}

# True when any log line matches the regex. Not 'grep -q': under pipefail, the SIGPIPE it leaves
# strip_ansi with would read as a failed match.
log_matches() {
	[[ -n "$(strip_ansi | grep -E "$1" || true)" ]]
}

# Reports the failure, any further lines given, the most recent errors from the log, and where
# the rest of the log is
abort() {
	echo "error: $1" >&2
	shift
	local line
	for line in "$@"; do echo "       ${line}" >&2; done
	local errors
	errors="$(strip_ansi | grep -E " ERR | FTL " | tail -2 || true)"
	[[ -n "${errors}" ]] || errors="$(strip_ansi | tail -3)"
	sed -e 's/^/    /' <<<"${errors}"
	echo "  full log: ${LOG}"
	exit 1
}

# True once a member of the group owns the topic's partition, i.e. it can receive what we send
group_joined() {
	"${compose[@]}" exec -T kafka /opt/kafka/bin/kafka-consumer-groups.sh \
		--bootstrap-server localhost:9092 --describe --group "${COPR_GROUP_ID}" </dev/null 2>/dev/null |
		awk -v topic="${COPR_TOPIC}" '$2 == topic && $7 != "-" { found = 1 } END { exit !found }'
}

echo "==> Starting the consumer and task worker, logging to ${LOG}"
"${BIN}" copr-ingest task-worker instrumentation >"${LOG}" 2>&1 &
app=$!
trap 'kill "${app}" 2>/dev/null' EXIT INT TERM

printf "==> Waiting for it to join group %s" "${COPR_GROUP_ID}"
deadline=$(($(date +%s) + WAIT_SECONDS))
until group_joined; do
	if log_matches "${STARTUP_ERRORS}"; then
		echo
		abort "copr-ingest failed at startup, so it will never join ${COPR_GROUP_ID}."
	fi
	if ! kill -0 "${app}" 2>/dev/null; then
		echo
		abort "our consumer exited at startup before joining ${COPR_GROUP_ID}."
	fi
	if [[ "$(date +%s)" -ge "${deadline}" ]]; then
		echo
		abort "it didn't join group ${COPR_GROUP_ID} within ${WAIT_SECONDS}s"
	fi
	printf "."
	sleep 2
done
echo " joined"

if ! kill -0 "${app}" 2>/dev/null; then
	abort "our consumer exited at startup; the group was joined by someone else's." \
		"'make run' already runs copr-ingest, so the two can't overlap."
fi

cluster="$(strip_ansi | sed -n 's/.*copr-ingest started.*cluster=\([^ ]*\).*/\1/p' | head -1 || true)"
echo "==> Consuming from cluster ${cluster:-unknown}"

finished_tasks=0
for entry in "${FIXTURES[@]}"; do
	read -r name outcome <<<"${entry}"
	echo "==> Sending ${name}"
	"${MAKE}" --no-print-directory copr-send FIXTURE="${name}" >/dev/null
	[[ "${outcome}" == "snapshot" ]] || continue

	finished_tasks=$((finished_tasks + 1))
	printf "    waiting for its snapshot task"
	waited=0
	until [[ "$(grep -c 'Finished Task' "${LOG}" || true)" -ge "${finished_tasks}" ]]; do
		if [[ "${waited}" -ge "${WAIT_SECONDS}" ]]; then
			echo
			echo "error: task ${finished_tasks} didn't finish within ${WAIT_SECONDS}s, see ${LOG}" >&2
			exit 1
		fi
		printf "."
		sleep 2
		waited=$((waited + 2))
	done
	echo " done"
done

echo "==> Result"
"${MAKE}" --no-print-directory copr-status |
	grep -E '^partition |^content_sources_copr_|^no copr metrics' | sed -e 's/^/    /' || true
echo

status=0

failed="$(grep -c 'task failed' "${LOG}" || true)"
if [[ "${failed}" != 0 ]]; then
	echo "${failed} snapshot task(s) failed - the messages were consumed, the tasks were not:"
	strip_ansi | sed -n 's/.*error=/    /p' | sort -u | head -3 || true
	status=1
fi

# What the fixtures should have added up to, counted off the table above
# (plain expected_<outcome> variables, not an associative array: macOS ships bash 3.2)
expected_enqueued=0 expected_invalid=0 expected_failed=0 expected_ignored=0
for entry in "${FIXTURES[@]}"; do
	read -r _ outcome <<<"${entry}"
	[[ "${outcome}" != "snapshot" ]] || outcome=enqueued
	eval "expected_${outcome}=\$((expected_${outcome} + 1))"
done

metrics="$(curl -sf "${COPR_METRICS_URL}" 2>/dev/null | grep '^content_sources_copr_build_end_events_total' || true)"
for outcome in enqueued invalid failed; do
	got="$(sed -n "s/.*outcome=\"${outcome}\"} \([0-9]*\).*/\1/p" <<<"${metrics}")"
	want_var="expected_${outcome}"
	if [[ "${got}" != "${!want_var}" ]]; then
		echo "unexpected ${outcome} count: wanted ${!want_var}, got ${got:-none}"
		status=1
	fi
done

if [[ "${status}" != 0 ]]; then
	echo "  full log: ${LOG}"
	exit 1
fi

plural() { # plural COUNT NOUN -> "1 noun" or "2 nouns"
	if [[ "$1" -eq 1 ]]; then printf '%s %s' "$1" "$2"; else printf '%s %ss' "$1" "$2"; fi
}
echo "ok: $(plural "${expected_enqueued}" build) enqueued and snapshotted," \
	"$(plural "${expected_invalid}" "invalid message") skipped," \
	"$(plural "${expected_ignored}" "event type") ignored"
rm -f "${LOG}"
