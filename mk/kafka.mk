# zookeepr client port; it is not publised but used inter containers
ZOOKEEPER_CLIENT_PORT ?= 2181
export ZOOKEEPER_CLIENT_PORT
# The list of topics to be created; if more than one split them by a space
ifeq (,$(KAFKA_TOPICS))
	$(warning KAFKA_TOPICS is empty; probably missed definition at mk/variables.mk)
endif

KAFKA_COMPOSE_OPTIONS=KAFKA_CONFIG_DIR=$(KAFKA_CONFIG_DIR) \
						KAFKA_DATA_DIR=$(KAFKA_DATA_DIR) \
						ZOOKEEPER_CLIENT_PORT=$(ZOOKEEPER_CLIENT_PORT) \
						KAFKA_TOPICS="$(KAFKA_TOPICS)" \

.PHONY: kafka-shell
kafka-shell:  ## Open an interactive shell in the kafka container
	$(COMPOSE_COMMAND) exec kafka /bin/bash

.PHONY: kafka-topics-list
kafka-topics-list:  ## List the kafka topics from the kafka container
	$(COMPOSE_COMMAND) exec kafka /opt/kafka/bin/kafka-topics.sh --list --bootstrap-server localhost:9092

.PHONY: kafka-topics-create
kafka-topics-create:  ## Create the kafka topics in KAFKA_TOPICS
	for topic in $(KAFKA_TOPICS); do \
	    $(COMPOSE_COMMAND) exec kafka /opt/kafka/bin/kafka-topics.sh --create --if-not-exists --topic $$topic --bootstrap-server localhost:9092; \
	done

# Admin commands run inside the container over the plaintext listener on 9092: both listeners front
# the same broker and the same metadata, so routing admin through TLS would need a client
# truststore for no benefit.
.PHONY: kafka-scram-user-create
kafka-scram-user-create:  ## Create the SCRAM-SHA-512 user for the local SASL_SSL listener (credentials are lost when the broker is recreated)
	$(COMPOSE_COMMAND) exec kafka /opt/kafka/bin/kafka-configs.sh --bootstrap-server localhost:9092 \
	  --alter --add-config 'SCRAM-SHA-512=[password=$(KAFKA_SCRAM_PASSWORD)]' \
	  --entity-type users --entity-name $(KAFKA_SCRAM_USER)

.PHONY: kafka-scram-user-describe
kafka-scram-user-describe:  ## Show the SCRAM credentials configured for KAFKA_SCRAM_USER
	$(COMPOSE_COMMAND) exec kafka /opt/kafka/bin/kafka-configs.sh --bootstrap-server localhost:9092 \
	  --describe --entity-type users --entity-name $(KAFKA_SCRAM_USER)

# Opens a real SCRAM-SHA-512-over-TLS connection to the SASL_SSL listener, which is the only
# thing that differs between the local broker and IT-managed Kafka. It runs inside the container
# so the CA that generate_kafka_certs.sh wrote can be used as a PEM truststore directly; checking
# from the host would need a Java truststore or a CA mounted into another image.
# Failure means the certificates, the SCRAM user, or the listener itself is broken, in that order
# of likelihood.
.PHONY: kafka-sasl-check
kafka-sasl-check:  ## Authenticate against the local SASL_SSL listener as KAFKA_SCRAM_USER and report whether the IT-Kafka code path can work
	@if $(COMPOSE_COMMAND) exec -T kafka bash -c 'printf "%s\n" \
	    "security.protocol=SASL_SSL" \
	    "sasl.mechanism=SCRAM-SHA-512" \
	    "sasl.jaas.config=org.apache.kafka.common.security.scram.ScramLoginModule required username=\"$(KAFKA_SCRAM_USER)\" password=\"$(KAFKA_SCRAM_PASSWORD)\";" \
	    "ssl.truststore.type=PEM" \
	    "ssl.truststore.location=/etc/kafka/secrets/ca.crt" > /tmp/cs-sasl-check.properties && \
	  /opt/kafka/bin/kafka-broker-api-versions.sh --bootstrap-server localhost:$(KAFKA_SASL_PORT) \
	    --command-config /tmp/cs-sasl-check.properties' >/tmp/cs-sasl-check.out 2>&1; then \
	  echo "ok: authenticated to localhost:$(KAFKA_SASL_PORT) as \"$(KAFKA_SCRAM_USER)\" over SASL_SSL with SCRAM-SHA-512"; \
	  echo "    the consumer can use this listener with copr_ingest.kafka_cluster: it_managed"; \
	else \
	  echo "FAILED to authenticate to localhost:$(KAFKA_SASL_PORT) as \"$(KAFKA_SCRAM_USER)\" over SASL_SSL:"; \
	  grep -iE "authentication|SSLHandshake|certificate|Connection to node|Timed out" /tmp/cs-sasl-check.out \
	    | sed -E -e 's/^\[[0-9][^]]*\] [A-Z]+ \[[^]]*\] //' -e 's/ \(org\.apache[^)]*\)$$//' \
	             -e 's/^[a-zA-Z0-9.]*Exception: //' -e 's/^/    /' \
	    | sort -u | head -2; \
	  echo "  the SCRAM user is lost whenever the broker container is recreated:"; \
	  echo "    make kafka-scram-user-describe   # does it exist?"; \
	  echo "    make kafka-scram-user-create     # recreate it"; \
	  echo "  a partial certificate set has the same symptom:"; \
	  echo "    rm -rf compose_files/kafka/secrets && ./scripts/generate_kafka_certs.sh && make compose-up"; \
	  exit 1; \
	fi

# kafka-configs.sh fails if the broker isn't accepting connections yet
.PHONY: .kafka-health-wait
.kafka-health-wait:
	@until $(COMPOSE_COMMAND) exec -T kafka /opt/kafka/bin/kafka-broker-api-versions.sh \
	  --bootstrap-server localhost:9092 >/dev/null 2>&1; do printf "."; sleep 1; done

.PHONY: kafka-topics-describe
kafka-topics-describe:  ## Execute kafka-topics.sh for KAFKA_TOPICS
	for topic in $(KAFKA_TOPICS); do \
	    $(COMPOSE_COMMAND) exec kafka /opt/kafka/bin/kafka-topics.sh --describe --topic $$topic --bootstrap-server localhost:9092; \
	done

# Read without committing offsets and print each message's offset, headers, and key
KAFKA_CONSUMER_PRINT_FLAGS = --command-property enable.auto.commit=false \
	--formatter-property print.offset=true \
	--formatter-property print.headers=true \
	--formatter-property print.key=true

.PHONY: kafka-topic-consume
kafka-topic-consume: KAFKA_TOPIC ?= $(firstword $(KAFKA_TOPICS))
kafka-topic-consume:  ## Print every message in KAFKA_TOPIC (default: first of KAFKA_TOPICS) with offset, headers, and key, then follow new ones until Ctrl-C, without affecting any consumer group
	@[ -n "$(KAFKA_TOPIC)" ] || { echo "error: set KAFKA_TOPIC"; exit 1; }
	@$(COMPOSE_COMMAND) exec kafka /opt/kafka/bin/kafka-console-consumer.sh \
	  --bootstrap-server localhost:9092 \
	  --topic "$(KAFKA_TOPIC)" \
	  --from-beginning \
	  $(KAFKA_CONSUMER_PRINT_FLAGS)

# IT-managed Kafka is somebody else's cluster, so unlike every other rule here this one can't go
# through 'compose exec'. It runs the same CLI from a throwaway container on the host network
# instead, which is also what lets it use the VPN route.
#
# The connection settings are read from environment variables when the rule runs, so the password
# stays out of the environment of every other rule, and they reach the client through a file in a
# 0700 directory, because an argument is visible in 'ps' to everyone on the machine. --user 0 is
# what lets the container read that directory: rootless podman maps container root to the user who
# owns it.
#
# It consumes under its own throwaway group, never COPR_GROUP_ID, with auto-commit off, so
# watching can't take partitions away from a running copr-ingest or move its offsets.
.PHONY: kafka-it-consume
kafka-it-consume: KAFKA_IT_OFFSET ?= latest
kafka-it-consume: KAFKA_IT_GROUP_ID ?= content-sources-watch-$(or $(USER),$(shell id -un))
kafka-it-consume:  ## Follow KAFKA_TOPIC on IT-managed Kafka using KAFKA_IT_* environment variables (KAFKA_IT_OFFSET: latest or earliest, KAFKA_IT_GROUP_ID: the throwaway group to read under)
	@[ -n "$(KAFKA_TOPIC)" ] || { echo "error: set KAFKA_TOPIC"; exit 1; }
	@case "$(KAFKA_IT_OFFSET)" in latest|earliest) ;; \
	  *) echo "error: KAFKA_IT_OFFSET must be latest or earliest, not \"$(KAFKA_IT_OFFSET)\""; exit 1 ;; esac
	@servers="$${KAFKA_IT_BOOTSTRAP_SERVERS}"; \
	username="$${KAFKA_IT_SASL_USERNAME}"; \
	password="$${KAFKA_IT_SASL_PASSWORD}"; \
	mechanism="$${KAFKA_IT_SASL_MECHANISM:-SCRAM-SHA-512}"; \
	protocol="$${KAFKA_IT_SASL_PROTOCOL:-SASL_SSL}"; \
	capath="$${KAFKA_IT_CAPATH}"; \
	missing=; \
	[ -n "$$servers" ] || missing="$$missing KAFKA_IT_BOOTSTRAP_SERVERS"; \
	[ -n "$$username" ] || missing="$$missing KAFKA_IT_SASL_USERNAME"; \
	[ -n "$$password" ] || missing="$$missing KAFKA_IT_SASL_PASSWORD"; \
	if [ -n "$$missing" ]; then \
	  echo "error: required environment variables not set:$$missing"; exit 1; \
	fi; \
	case "$$mechanism" in SCRAM-*) ;; \
	  *) echo "error: KAFKA_IT_SASL_MECHANISM \"$$mechanism\" isn't supported here, expected SCRAM-*"; exit 1 ;; esac; \
	dir=$$(mktemp -d -t cs-kafka-it.XXXXXX) || exit 1; \
	trap 'rm -rf "$$dir"' EXIT INT TERM; \
	escaped=$$(printf '%s' "$$password" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g'); \
	{ printf 'security.protocol=%s\n' "$$protocol"; \
	  printf 'sasl.mechanism=%s\n' "$$mechanism"; \
	  printf 'sasl.jaas.config=org.apache.kafka.common.security.scram.ScramLoginModule required username="%s" password="%s";\n' \
	    "$$username" "$$escaped"; } > "$$dir/client.properties"; \
	if [ -n "$$capath" ]; then \
	  case "$$capath" in /*) ca="$$capath" ;; *) ca="$(PROJECT_DIR)/$$capath" ;; esac; \
	  [ -f "$$ca" ] || { echo "error: KAFKA_IT_CAPATH \"$$capath\" isn't a file"; exit 1; }; \
	  cp "$$ca" "$$dir/ca.crt" || exit 1; \
	  { printf 'ssl.truststore.type=PEM\n'; \
	    printf 'ssl.truststore.location=/etc/kafka-it/ca.crt\n'; } >> "$$dir/client.properties"; \
	  echo "Verifying the brokers against $$capath, from KAFKA_IT_CAPATH"; \
	else \
	  echo "Verifying the brokers against the default trust store, since KAFKA_IT_CAPATH is empty"; \
	fi; \
	from_beginning=; [ "$(KAFKA_IT_OFFSET)" != earliest ] || from_beginning=--from-beginning; \
	echo "Following $(KAFKA_TOPIC) on $$servers as \"$$username\" from $(KAFKA_IT_OFFSET),"; \
	echo "under group $(KAFKA_IT_GROUP_ID) without committing offsets. Ctrl-C to stop."; \
	echo; \
	$(DOCKER) run -i --rm --net=host --user 0 -v "$$dir:/etc/kafka-it:ro,Z" $(KAFKA_CLI_IMAGE) \
	  /opt/kafka/bin/kafka-console-consumer.sh \
	    --bootstrap-server "$$servers" \
	    --topic "$(KAFKA_TOPIC)" \
	    --group "$(KAFKA_IT_GROUP_ID)" \
	    --command-config /etc/kafka-it/client.properties \
	    $$from_beginning \
	    $(KAFKA_CONSUMER_PRINT_FLAGS)

KAFKA_MESSAGE_FORMAT ?= json

# kcat exits non-zero if delivery fails. Its image is amd64 only, --platform avoids a warning on Apple Silicon.
# https://stackoverflow.com/questions/58716683/is-there-a-way-to-add-headers-in-kafka-console-producer-sh
# https://github.com/edenhill/kcat
# https://dev.to/de_maric/learn-how-to-use-kafkacat-the-most-versatile-kafka-cli-client-1kb4
.PHONY: kafka-produce-message
kafka-produce-message: ## Send KAFKA_MESSAGE_FILE to KAFKA_TOPIC, one message per JSON document (optional: KAFKA_MESSAGE_KEY, KAFKA_MESSAGE_HEADERS="k1:v1,k2:v2", KAFKA_MESSAGE_FORMAT=raw for one message per line)
	@[ -n "$(KAFKA_TOPIC)" ] || { echo "error: set KAFKA_TOPIC"; exit 1; }
	@[ -f "$(KAFKA_MESSAGE_FILE)" ] || { echo "error: KAFKA_MESSAGE_FILE \"$(KAFKA_MESSAGE_FILE)\" isn't a file"; exit 1; }
	@case "$(KAFKA_MESSAGE_FORMAT)" in \
	  json) messages=$$(jq -c . "$(KAFKA_MESSAGE_FILE)") || { echo "error: $(KAFKA_MESSAGE_FILE) isn't valid JSON, use KAFKA_MESSAGE_FORMAT=raw to send it as is"; exit 1; } ;; \
	  raw) messages=$$(grep -v '^$$' "$(KAFKA_MESSAGE_FILE)") ;; \
	  *) echo "error: KAFKA_MESSAGE_FORMAT must be json or raw"; exit 1 ;; \
	esac; \
	[ -n "$$messages" ] || { echo "error: $(KAFKA_MESSAGE_FILE) has no messages"; exit 1; }; \
	set -f --; \
	[ -z "$(KAFKA_MESSAGE_KEY)" ] || set -- -k "$(KAFKA_MESSAGE_KEY)"; \
	headers="$(KAFKA_MESSAGE_HEADERS)"; IFS=,; \
	for header in $$headers; do \
	  case "$$header" in *:*) ;; *) echo "error: header \"$$header\" isn't name:value"; exit 1 ;; esac; \
	  set -- "$$@" -H "$${header%%:*}=$${header#*:}"; \
	done; \
	unset IFS; \
	printf '%s\n' "$$messages" \
	  | $(DOCKER) run -i --rm --net=host --platform linux/amd64 docker.io/edenhill/kcat:1.7.1 \
	    -b localhost:9092 -t "$(KAFKA_TOPIC)" "$$@" -P \
	  || { echo "error: failed to produce to topic $(KAFKA_TOPIC), see the errors above"; exit 1; }; \
	count=$$(printf '%s\n' "$$messages" | wc -l | tr -d ' '); \
	noun=messages; [ "$$count" != 1 ] || noun=message; \
	echo "Produced $$count $$noun to topic $(KAFKA_TOPIC)"

.PHONY: kafka-group-committed
kafka-group-committed: ## Print the messages in KAFKA_TOPIC that KAFKA_GROUP_ID committed, count the ones it hasn't yet, and show which consumer owns each partition
	@[ -n "$(KAFKA_TOPIC)" ] || { echo "error: set KAFKA_TOPIC"; exit 1; }
	@[ -n "$(KAFKA_GROUP_ID)" ] || { echo "error: set KAFKA_GROUP_ID"; exit 1; }
	@partitions=$$($(COMPOSE_COMMAND) exec -T kafka /opt/kafka/bin/kafka-consumer-groups.sh \
	    --bootstrap-server localhost:9092 --describe --group "$(KAFKA_GROUP_ID)" 2>/dev/null \
	  | awk -v topic="$(KAFKA_TOPIC)" '$$2 == topic { print $$3, $$4, $$5, $$7, $$8 }'); \
	[ -n "$$partitions" ] || { echo "$(KAFKA_GROUP_ID) has no consumer and no committed offsets in $(KAFKA_TOPIC)"; exit 0; }; \
	starts=$$($(COMPOSE_COMMAND) exec -T kafka /opt/kafka/bin/kafka-get-offsets.sh \
	    --bootstrap-server localhost:9092 --topic "$(KAFKA_TOPIC)" --time -2 < /dev/null); \
	echo "$$partitions" | while read -r partition committed end consumer host; do \
	  [ -z "$$separate" ] || echo; separate=1; \
	  owner="no consumer connected"; [ "$${consumer:--}" = - ] || owner="consumer $$consumer on $$host"; \
	  case "$$committed" in \
	    ''|*[!0-9]*) echo "partition $$partition: nothing committed yet ($$owner)"; continue ;; \
	  esac; \
	  start=$$(echo "$$starts" | awk -F: -v t="$(KAFKA_TOPIC)" -v p="$$partition" '$$1 == t && $$2 == p { print $$3 }'); \
	  echo "partition $$partition: $$((committed - start)) committed, $$((end - committed)) not committed yet ($$owner)"; \
	  [ "$$committed" -gt "$$start" ] || continue; \
	  echo; \
	  $(COMPOSE_COMMAND) exec -T kafka /opt/kafka/bin/kafka-console-consumer.sh \
	    --bootstrap-server localhost:9092 \
	    --topic "$(KAFKA_TOPIC)" \
	    --partition "$$partition" \
	    --offset "$$start" \
	    --max-messages "$$((committed - start))" \
	    --timeout-ms 5000 \
	    $(KAFKA_CONSUMER_PRINT_FLAGS) \
	    < /dev/null 2>&1 | grep -Ev "KIP-848|TimeoutException|Error processing message, terminating consumer process|^Processed a total of" || true; \
	done
