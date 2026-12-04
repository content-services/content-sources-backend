##
# Set of rules to manage podman-compose
#
# Requires 'mk/db.mk'
# Requires 'mk/kafka.mk'
# Requires 'mk/pulp.mk'
##

COMPOSE_COMMAND=$(DATABASE_COMPOSE_OPTIONS) \
                	$(KAFKA_COMPOSE_OPTIONS) \
                	$(DOCKER)-compose --project-name=$(COMPOSE_PROJECT_NAME) -f $(CS_COMPOSE_FILE)

.PHONY: .candlepin-health-wait
.candlepin-health-wait:
	@while [ $$($(DOCKER) ps | grep candlepin | grep healthy | wc -l) != 1 ]; do printf "."; sleep 1; done

# The kafka image exits at startup if its advertised listeners mention SSL:// and the keystore is
# missing, which would take the plaintext listener down with it. Every target that starts the
# broker must depend on this one.
.PHONY: .kafka-certs
.kafka-certs:
	./scripts/generate_kafka_certs.sh

.PHONY: compose-up
compose-up: $(GO_OUTPUT)/dbmigrate $(GO_OUTPUT)/candlepin .kafka-certs ## Start up service dependencies using podman(docker)-compose
	./scripts/generate_pulp_certs.sh
	$(COMPOSE_COMMAND) up --detach
	$(PULP_COMPOSE_COMMAND)
	$(MAKE) .db-health-wait
	$(MAKE) db-migrate-up
	$(MAKE) .candlepin-health-wait
	@echo "Populating candlepin"
	$(GO_OUTPUT)/candlepin init
	@echo "Creating Topics"
	$(MAKE) .kafka-health-wait
	make kafka-topics-create
	@echo "Creating the SCRAM user for the SASL_SSL listener"
	$(MAKE) kafka-scram-user-create

.PHONY: compose-run
compose-run: .kafka-certs ## Start up service container dependencies, without initial data migrations.
	$(COMPOSE_COMMAND) up --detach
	$(PULP_COMPOSE_COMMAND)
	$(MAKE) .db-health-wait

.PHONY: compose-down
compose-down: ## Shut down service dependencies using podman(docker)-compose
	$(COMPOSE_COMMAND) down
	$(PULP_COMPOSE_DOWN_COMMAND)

.PHONY: compose-clean ## Clear out data (dbs, files) for service dependencies
compose-clean: compose-down
	if [ "$(DOCKER)" == "docker" ]; then \
		$(DOCKER) volume prune --force --all; \
	elif [ "$(DOCKER)" == "podman" ]; then \
		$(DOCKER) volume prune --force; \
	fi

.PHONY: compose-build
compose-build: ## Build service dependencies using podman(docker)-compose
	$(DOCKER)-compose --project-name=$(COMPOSE_PROJECT_NAME) -f $(CS_COMPOSE_FILE) build

