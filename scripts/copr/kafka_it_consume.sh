#!/bin/bash

# Follows a topic on IT-managed Kafka and prints each message. Read-only by design: we can watch
# what Copr publishes, but we can't do anything with it, because the builds it references live in
# the prod Pulp domain.
#
# It consumes under its own throwaway group, never the ingest group, with auto-commit off, so
# watching can't take partitions away from a running copr-ingest or move its offsets.
#
# Connection settings come from the environment, under the same names the service itself reads (IT_KAFKA_*)
#
# See docs/workflows/partner_repositories/testing-copr-ingestion.md

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
readonly REPO_ROOT

# Image providing the Kafka CLI. It talks to IT's brokers, not to the compose broker, so it only
# has to be recent enough to interoperate with them. Note that kcat can't be used here: the 1.7.1
# image is its last release and bundles librdkafka 1.8.2, whose SCRAM-SHA-512 Kafka 4.x brokers
# reject.
KAFKA_CLI_IMAGE="${KAFKA_CLI_IMAGE:-docker.io/apache/kafka:latest}"
DOCKER="${DOCKER:-}"

topic=""
offset="latest"
group=""

usage() {
	cat >&2 <<'EOF'
Usage: kafka_it_consume.sh --topic TOPIC [--offset latest|earliest] [--group GROUP_ID]

Environment (the same names the service reads for it_kafka.*):
  IT_KAFKA_BOOTSTRAP_SERVERS  required, comma separated host:port
  IT_KAFKA_SASL_USERNAME      required
  IT_KAFKA_SASL_PASSWORD      required
  IT_KAFKA_SASL_MECHANISM     default SCRAM-SHA-512
  IT_KAFKA_SASL_PROTOCOL      default SASL_SSL
  IT_KAFKA_CAPATH             PEM CA bundle; empty means the default trust store
EOF
	exit "${1:-2}"
}

while [[ $# -gt 0 ]]; do
	case "$1" in
	--topic)
		topic="${2:-}"
		shift 2
		;;
	--offset)
		offset="${2:-}"
		shift 2
		;;
	--group)
		group="${2:-}"
		shift 2
		;;
	-h | --help) usage 0 ;;
	*)
		echo "error: unknown argument \"$1\"" >&2
		usage
		;;
	esac
done

servers="${IT_KAFKA_BOOTSTRAP_SERVERS:-}"
username="${IT_KAFKA_SASL_USERNAME:-}"
password="${IT_KAFKA_SASL_PASSWORD:-}"
mechanism="${IT_KAFKA_SASL_MECHANISM:-SCRAM-SHA-512}"
protocol="${IT_KAFKA_SASL_PROTOCOL:-SASL_SSL}"
capath="${IT_KAFKA_CAPATH:-}"

if [[ -z "${topic}" ]]; then
	echo "error: --topic is required" >&2
	exit 1
fi

missing=()
[[ -n "${servers}" ]] || missing+=("IT_KAFKA_BOOTSTRAP_SERVERS")
[[ -n "${username}" ]] || missing+=("IT_KAFKA_SASL_USERNAME")
[[ -n "${password}" ]] || missing+=("IT_KAFKA_SASL_PASSWORD")
if [[ ${#missing[@]} -gt 0 ]]; then
	echo "error: required environment variables not set: ${missing[*]}" >&2
	exit 1
fi

case "${offset}" in
latest | earliest) ;;
*)
	echo "error: --offset must be latest or earliest, not \"${offset}\"" >&2
	exit 1
	;;
esac

case "${mechanism}" in
SCRAM-*) ;;
*)
	echo "error: SASL mechanism \"${mechanism}\" isn't supported here, expected SCRAM-*" >&2
	exit 1
	;;
esac

if [[ -z "${DOCKER}" ]]; then
	for candidate in podman docker; do
		if command -v "${candidate}" >/dev/null 2>&1; then
			DOCKER="${candidate}"
			break
		fi
	done
fi
if [[ -z "${DOCKER}" || "${DOCKER}" == "false" ]] || ! command -v "${DOCKER}" >/dev/null 2>&1; then
	echo "error: no container runtime found; install podman or docker, or set DOCKER" >&2
	exit 1
fi

tmpdir="$(mktemp -d -t cs-kafka-it.XXXXXX)"
trap 'rm -rf "${tmpdir}"' EXIT INT TERM

# The value crosses two parsers that both treat backslash as an escape: Properties.load reads the
# file, then Kafka's JAAS tokenizer reads the quoted password out of sasl.jaas.config. So one
# literal backslash has to be written as four, and a quote as \\" - escaping once silently
# authenticates with the wrong password.
escaped="$(printf '%s' "${password}" | sed -e 's/\\/\\\\\\\\/g' -e 's/"/\\\\"/g')"

properties="${tmpdir}/client.properties"
{
	printf 'security.protocol=%s\n' "${protocol}"
	printf 'sasl.mechanism=%s\n' "${mechanism}"
	printf 'sasl.jaas.config=org.apache.kafka.common.security.scram.ScramLoginModule required username="%s" password="%s";\n' \
		"${username}" "${escaped}"
} >"${properties}"

if [[ -n "${capath}" ]]; then
	case "${capath}" in
	/*) ca="${capath}" ;;
	*) ca="${REPO_ROOT}/${capath}" ;;
	esac
	if [[ ! -f "${ca}" ]]; then
		echo "error: CA path \"${capath}\" isn't a file" >&2
		exit 1
	fi
	cp "${ca}" "${tmpdir}/ca.crt"
	{
		printf 'ssl.truststore.type=PEM\n'
		printf 'ssl.truststore.location=/etc/kafka-it/ca.crt\n'
	} >>"${properties}"
	echo "Verifying the brokers against ${capath}"
else
	echo "Verifying the brokers against the default trust store, since no CA path is set"
fi

# Expanded below as ${arr[@]+"${arr[@]}"}: bash < 4.4 (macOS ships 3.2) treats an empty "${arr[@]}" as unbound under set -u
from_beginning=()
[[ "${offset}" != "earliest" ]] || from_beginning=(--from-beginning)

group="${group:-content-sources-watch-$(id -un)}"

echo "Following ${topic} on ${servers} as \"${username}\" from ${offset},"
echo "under group ${group} without committing offsets. Ctrl-C to stop."
echo

# --user 0 is what lets the container read the 0700 directory: rootless podman maps container
# root to the user who owns it, and rootful docker's root can read it outright.
status=0
"${DOCKER}" run -i --rm --net=host --user 0 -v "${tmpdir}:/etc/kafka-it:ro,Z" "${KAFKA_CLI_IMAGE}" \
	/opt/kafka/bin/kafka-console-consumer.sh \
	--bootstrap-server "${servers}" \
	--topic "${topic}" \
	--group "${group}" \
	--command-config /etc/kafka-it/client.properties \
	${from_beginning[@]+"${from_beginning[@]}"} \
	--command-property enable.auto.commit=false \
	--formatter-property print.offset=true \
	--formatter-property print.headers=true \
	--formatter-property print.key=true || status=$?

# Ctrl-C is the documented way to stop, so don't report it as a failure
if [[ "${status}" -eq 130 ]]; then
	status=0
fi
exit "${status}"
