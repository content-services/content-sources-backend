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
COPR_GENERATED_FIXTURES = build-end build-end-second-build
# Every fixture, in the order copr-verify sends them: the second build has to follow the first.
COPR_FIXTURES = build-end build-end-second-build \
                build-end-missing-fields build-end-data-only build-end-unexpected-type
# How long copr-verify waits for the consumer to join the group and for each task to finish
COPR_WAIT_SECONDS ?= 120

.PHONY: copr-pulp-setup
copr-pulp-setup:  ## Create the Copr repository, publications and distribution in Pulp, and write the generated fixtures
	./scripts/create_copr_repo.sh

.PHONY: copr-watch
copr-watch:  ## Print every message in the Copr topic and follow new ones until Ctrl-C, without affecting the consumer group
	@$(MAKE) --no-print-directory kafka-topic-consume KAFKA_TOPIC="$(COPR_TOPIC)"

# The same thing against the cluster Copr actually publishes to. Everything else in this file
# talks to the compose broker, so this is the only rule that works while pointed at real IT.
.PHONY: copr-watch-it
copr-watch-it:  ## Print new messages in the Copr topic on IT-managed Kafka until Ctrl-C, without affecting the consumer group
	@$(MAKE) --no-print-directory kafka-it-consume KAFKA_TOPIC="$(COPR_TOPIC)" \
	  $(if $(KAFKA_IT_OFFSET),KAFKA_IT_OFFSET="$(KAFKA_IT_OFFSET)") \
	  $(if $(KAFKA_IT_GROUP_ID),KAFKA_IT_GROUP_ID="$(KAFKA_IT_GROUP_ID)")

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
	      echo "error: no fixture \"$$name\" in $(COPR_FIXTURE_DIR), expected one of: $(COPR_FIXTURES)"; \
	      exit 1; } ;; \
	esac; \
	$(MAKE) --no-print-directory kafka-produce-message \
	  KAFKA_TOPIC="$(COPR_TOPIC)" KAFKA_MESSAGE_FILE="$$file" KAFKA_MESSAGE_KEY="$$name-$$(date +%s)"

.PHONY: copr-status
copr-status:  ## Show which Copr messages the consumer committed, whether one is connected, and the ingest metrics
	@$(MAKE) --no-print-directory kafka-group-committed \
	  KAFKA_TOPIC="$(COPR_TOPIC)" KAFKA_GROUP_ID="$(COPR_GROUP_ID)"
	@echo
	@metrics=$$(curl -sf "$(COPR_METRICS_URL)" 2>/dev/null | grep '^content_sources_copr_' || true); \
	if [ -n "$$metrics" ]; then echo "$$metrics"; \
	else echo "no copr metrics at $(COPR_METRICS_URL) (is 'make run' running?)"; fi

# Starts its own content-sources, so it can't overlap with 'make run': every invocation binds
# :8000 for the liveness ping, whether or not "api" is among its arguments. The kill -0 below
# turns that into an immediate, accurate error instead of a timeout - and a shared
# content-sources-copr group would be wrong anyway, since the topic has one partition and only
# one member would ever receive a fixture.
.PHONY: copr-verify
copr-verify: $(GO_OUTPUT)/content-sources  ## Run the whole local ingest check: start the consumer, send every fixture in order, report, stop
	@for name in $(COPR_GENERATED_FIXTURES); do \
	  [ -f "$(COPR_FIXTURE_DIR)/generated/$$name.json" ] || { \
	    echo "error: $(COPR_FIXTURE_DIR)/generated/ is missing $$name.json, run 'make copr-pulp-setup' first"; \
	    exit 1; }; \
	done
	@log=$$(mktemp -t copr-verify.XXXXXX.log); \
	echo "==> Starting the consumer and task worker, logging to $$log"; \
	"$(GO_OUTPUT)/content-sources" copr-ingest task-worker instrumentation >"$$log" 2>&1 & \
	app=$$!; \
	trap 'kill $$app 2>/dev/null' EXIT INT TERM; \
	esc=$$(printf '\033'); \
	printf "==> Waiting for it to join group $(COPR_GROUP_ID)"; \
	waited=0; \
	until $(COMPOSE_COMMAND) exec -T kafka /opt/kafka/bin/kafka-consumer-groups.sh \
	      --bootstrap-server localhost:9092 --describe --group "$(COPR_GROUP_ID)" 2>/dev/null \
	    | awk -v topic="$(COPR_TOPIC)" '$$2 == topic && $$7 != "-" { found = 1 } END { exit !found }'; do \
	  [ "$$waited" -lt "$(COPR_WAIT_SECONDS)" ] || \
	    { echo; echo "error: it didn't join group $(COPR_GROUP_ID) within $(COPR_WAIT_SECONDS)s"; \
	      fail=1; break; }; \
	  printf "."; sleep 2; waited=$$((waited + 2)); \
	done; \
	[ -n "$$fail" ] || echo " joined"; \
	[ -n "$$fail" ] || kill -0 $$app 2>/dev/null || { \
	  echo "error: our consumer exited at startup; the group was joined by someone else's."; \
	  echo "       'make run' already runs copr-ingest, so the two can't overlap."; \
	  fail=1; }; \
	if [ -n "$$fail" ]; then \
	  errors=$$(sed -e "s/$$esc\[[0-9;]*m//g" "$$log" | grep -E " ERR | FTL " | tail -2); \
	  echo "$${errors:-$$(tail -3 "$$log")}" | sed -e 's/^/    /'; \
	  echo "  full log: $$log"; exit 1; \
	fi; \
	cluster=$$(sed -e "s/$$esc\[[0-9;]*m//g" "$$log" \
	  | sed -n 's/.*copr-ingest started.*cluster=\([^ ]*\).*/\1/p' | head -1); \
	echo "==> Consuming from cluster $${cluster:-unknown}"; \
	done_tasks=0; \
	for name in $(COPR_FIXTURES); do \
	  echo "==> Sending $$name"; \
	  $(MAKE) --no-print-directory copr-send FIXTURE="$$name" >/dev/null || exit 1; \
	  case " $(COPR_GENERATED_FIXTURES) " in *" $$name "*) ;; *) continue ;; esac; \
	  done_tasks=$$((done_tasks + 1)); \
	  printf "    waiting for its snapshot task"; \
	  waited=0; \
	  until [ "$$(grep -c 'Finished Task' "$$log")" -ge "$$done_tasks" ]; do \
	    [ "$$waited" -lt "$(COPR_WAIT_SECONDS)" ] || { \
	      echo; echo "error: task $$done_tasks didn't finish within $(COPR_WAIT_SECONDS)s, see $$log"; exit 1; }; \
	    printf "."; sleep 2; waited=$$((waited + 2)); \
	  done; \
	  echo " done"; \
	done; \
	echo "==> Result"; \
	$(MAKE) --no-print-directory copr-status \
	  | grep -E '^partition |^content_sources_copr_|^no copr metrics' | sed -e 's/^/    /'; \
	echo; \
	status=0; \
	failed=$$(grep -c 'task failed' "$$log" || true); \
	if [ "$$failed" != 0 ]; then \
	  echo "$$failed snapshot task(s) failed - the messages were consumed, the tasks were not:"; \
	  sed -e "s/$$esc\[[0-9;]*m//g" "$$log" | sed -n 's/.*error=/    /p' \
	    | sort -u | head -3; \
	  status=1; \
	fi; \
	metrics=$$(curl -sf "$(COPR_METRICS_URL)" 2>/dev/null | grep '^content_sources_copr_build_end_events_total'); \
	for expected in 'enqueued 2' 'invalid 2' 'failed 0'; do \
	  outcome=$${expected% *}; want=$${expected#* }; \
	  got=$$(echo "$$metrics" | sed -n "s/.*outcome=\"$$outcome\"} \([0-9]*\).*/\1/p"); \
	  [ "$$got" = "$$want" ] || { \
	    echo "unexpected $$outcome count: wanted $$want, got $${got:-none}"; status=1; }; \
	done; \
	if [ "$$status" != 0 ]; then echo "  full log: $$log"; exit 1; fi; \
	echo "ok: 2 builds enqueued and snapshotted, 2 invalid messages skipped, 1 event type ignored"; \
	rm -f "$$log"
