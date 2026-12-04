##
# Set of rules to exercise the Copr build ingestion pipeline locally: Pulp setup,
# the consumer, the fixtures, and what came of them.
#
# See docs/workflows/partner_repositories/testing-copr-ingestion.md
#
# Requires 'mk/kafka.mk', 'mk/compose.mk' and 'mk/go-rules.mk'
##

# Fixtures whose Pulp hrefs only exist once copr-pulp-setup has run. The committed files of the
# same name hold placeholder hrefs, so copr-send refuses to fall back to them.
# These are the "snapshot" fixtures in scripts/copr/verify.sh, which lists all of them.
COPR_GENERATED_FIXTURES = build-end build-end-second-build raw-build-end

# Fixtures that are raw Copr messages rather than CloudEvents: the payload is the build data on
# its own, and the event type travels in a 'topic' record header, so copr-send has to add it.
# Without the header the consumer can't tell what the message is and skips it as invalid.
COPR_RAW_FIXTURES = raw-build-end
COPR_RAW_HEADERS = topic:copr.build.end
# How long copr-verify waits for the consumer to join the group and for each task to finish
COPR_WAIT_SECONDS ?= 120
export COPR_WAIT_SECONDS

.PHONY: copr-pulp-setup
copr-pulp-setup:  ## Create the Copr repository, publications and distribution in Pulp, and write the generated fixtures
	./scripts/copr/create_repo.sh

.PHONY: copr-watch
copr-watch:  ## Print every message in the Copr topic and follow new ones until Ctrl-C, without affecting the consumer group
	@$(MAKE) --no-print-directory kafka-topic-consume KAFKA_TOPIC="$(COPR_TOPIC)"

.PHONY: copr-watch-it
copr-watch-it:  ## Print new messages in the Copr topic on IT-managed Kafka until Ctrl-C, without affecting the consumer group
	@$(MAKE) --no-print-directory kafka-it-consume KAFKA_TOPIC="$(COPR_TOPIC)"

.PHONY: copr-send
copr-send: FIXTURE ?= build-end
copr-send:  ## Send FIXTURE (default build-end, with or without .json) from COPR_FIXTURE_DIR to the Copr topic
	@name="$(FIXTURE)"; name="$${name%.json}"; \
	case " $(COPR_GENERATED_FIXTURES) " in \
	  *" $$name "*) \
	    file="$(COPR_FIXTURE_DIR)/generated/$$name.json"; \
	    [ -f "$$file" ] || { \
	      echo "error: $$file doesn't exist. It holds the real Pulp hrefs for this fixture;"; \
	      echo "       run 'make copr-pulp-setup' to create them."; exit 1; } ;; \
	  *) \
	    file="$(COPR_FIXTURE_DIR)/$$name.json"; \
	    [ -f "$$file" ] || { \
	      echo "error: no fixture \"$$name\" in $(COPR_FIXTURE_DIR), expected one of:"; \
	      ls "$(COPR_FIXTURE_DIR)"/*.json "$(COPR_FIXTURE_DIR)"/generated/*.json 2>/dev/null \
	        | sed -e 's|.*/||' -e 's|\.json$$||' | sort -u | sed -e 's|^|  |'; \
	      exit 1; } ;; \
	esac; \
	headers=""; \
	case " $(COPR_RAW_FIXTURES) " in *" $$name "*) headers="$(COPR_RAW_HEADERS)" ;; esac; \
	$(MAKE) --no-print-directory kafka-produce-message \
	  KAFKA_TOPIC="$(COPR_TOPIC)" KAFKA_MESSAGE_FILE="$$file" KAFKA_MESSAGE_KEY="$$name-$$(date +%s)" \
	  KAFKA_MESSAGE_HEADERS="$$headers"

.PHONY: copr-status
copr-status:  ## Show which Copr messages the consumer committed, whether one is connected, and the ingest metrics
	@$(MAKE) --no-print-directory kafka-group-committed \
	  KAFKA_TOPIC="$(COPR_TOPIC)" KAFKA_GROUP_ID="$(COPR_GROUP_ID)"
	@echo
	@metrics=$$(curl -sf "$(COPR_METRICS_URL)" 2>/dev/null | grep '^content_sources_copr_' || true); \
	if [ -n "$$metrics" ]; then echo "$$metrics"; \
	else echo "no copr metrics at $(COPR_METRICS_URL) (is 'make run' running?)"; fi

.PHONY: copr-verify
copr-verify: $(GO_OUTPUT)/content-sources  ## Run the whole local ingest check: start the consumer, send every fixture in order, report, stop
	@COMPOSE_COMMAND='$(COMPOSE_COMMAND)' CONTENT_SOURCES_BIN="$(GO_OUTPUT)/content-sources" \
	  MAKE="$(MAKE)" ./scripts/copr/verify.sh
