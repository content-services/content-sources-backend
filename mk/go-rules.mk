##
# Golang rules to build the binaries, tidy dependencies,
# generate vendor directory, download dependencies and clean
# the generated binaries.
##

CONFIG_PATH ?= $(PROJECT_DIR)/configs/config.yaml
export CONFIG_PATH

# Directory where the built binaries will be generated
GO_OUTPUT ?= $(PROJECT_DIR)/bin
ifeq (,$(shell ls -1d vendor 2>/dev/null))
MOD_VENDOR :=
else
MOD_VENDOR ?= -mod vendor
endif

# Meta rule to add dependency on the binaries generated
.PHONY: build
build: $(patsubst cmd/%,$(GO_OUTPUT)/%,$(wildcard cmd/*)) ## Build binaries

# export CGO_ENABLED
# $(GO_OUTPUT)/%: CGO_ENABLED=0
$(GO_OUTPUT)/%: cmd/%/main.go
	@[ -e "$(GO_OUTPUT)" ] || mkdir -p "$(GO_OUTPUT)"
	go build $(MOD_VENDOR) -o "$@" "$<"

.PHONY: clean
clean: ## Clean binaries and testbin generated
	@[ ! -e "$(GO_OUTPUT)" ] || for item in cmd/*; do rm -vf "$(GO_OUTPUT)/$${item##cmd/}"; done

.PHONY: run
run: $(GO_OUTPUT)/content-sources ## Run the api, task workers & copr ingest locally
	"$(GO_OUTPUT)/content-sources" api task-worker instrumentation mock_rbac copr-ingest

.PHONY: process-repos
process-repos: build
	"$(GO_OUTPUT)/external-repos" process-repos

.PHONY: tidy
tidy:
	go mod tidy

.PHONY: get-deps
get-deps: ## Download golang dependencies
	go get -d ./...

.PHONY: test
test: test-unit test-integration

.PHONY: test-unit
test-unit: ## Run tests for ci
	CONFIG_PATH="$(PROJECT_DIR)/configs/" go test $(MOD_VENDOR) ./pkg/...

.PHONY: test-integration
test-integration: ## Run tests for ci
	CONFIG_PATH="$(PROJECT_DIR)/configs/" \
	CLIENTS_PULP_CLIENT_CERT_PATH="$(PROJECT_DIR)/compose_files/pulp/assets/certs/dev_certs/client.crt" \
	CLIENTS_PULP_CLIENT_KEY_PATH="$(PROJECT_DIR)/compose_files/pulp/assets/certs/dev_certs/client.key" \
	CLIENTS_PULP_CA_CERT_PATH="$(PROJECT_DIR)/compose_files/pulp/assets/certs/dev_certs/ca.crt" \
	go test -timeout 15m $(MOD_VENDOR) ./test/integration/... \
	$(if $(SUITE),-run '$(SUITE)',) \
	$(if $(TEST),-testify.m '$(TEST)',)

# Live tests talk to real services and are behind the 'integration' build tag.
# They are deliberately not a dependency of test, test-unit or test-integration.
.PHONY: test-live-sonatype
test-live-sonatype: ## Sonatype live tests: real S3 bucket from config + registry. SONATYPE_LIVE_TEST_CLEANUP=true deletes objects, test buckets only
	CONFIG_PATH="$(PROJECT_DIR)/configs/" \
	go test -tags integration -count=1 -timeout 15m $(MOD_VENDOR) ./pkg/jfrog_bridge/ \
	-run '$(or $(TEST),^TestLivePublish_SonatypeSpringCore$$)' -v

.PHONY: test-live-jfrog
test-live-jfrog: ## JFrog live tests: real JFrog catalog from config, needs jfrog_bridge.catalog_token (or JFROG_BRIDGE_CATALOG_TOKEN)
	CONFIG_PATH="$(PROJECT_DIR)/configs/" \
	go test -tags integration -count=1 -timeout 15m $(MOD_VENDOR) ./pkg/jfrog_bridge/ \
	-run '$(or $(TEST),^TestLivePublish_SpringCore$$)' -v

DB_CONNECT_INFO := dbname=$(DATABASE_NAME) sslmode=disable user=$(DATABASE_USER) host=$(DATABASE_HOST) password=$(DATABASE_PASSWORD)
.PHONY: test-db-migrations
test-db-migrations: ## CI test for checking that db migrations work. Use carefully because it will drop the database.
	$(COMPOSE_COMMAND) exec postgres-content psql -c 'DROP SCHEMA public CASCADE;' " $(DB_CONNECT_INFO) port=$(DATABASE_INTERNAL_PORT)" || \
        psql -c 'DROP SCHEMA public CASCADE;' "$(DB_CONNECT_INFO) port=$(DATABASE_EXTERNAL_PORT)"
	$(COMPOSE_COMMAND) exec postgres-content psql -c 'CREATE SCHEMA public;' "$(DB_CONNECT_INFO) port=$(DATABASE_INTERNAL_PORT)" || \
	psql -c 'CREATE SCHEMA public;' "$(DB_CONNECT_INFO) port=$(DATABASE_EXTERNAL_PORT)"
	$(GO_OUTPUT)/dbmigrate up
	$(GO_OUTPUT)/dbmigrate down
	$(GO_OUTPUT)/dbmigrate up

# Add dependencies from binaries to all the the sources
# so any change is detected for the build rule
$(patsubst cmd/%,$(GO_OUTPUT)/%,$(wildcard cmd/*)): $(shell find $(PROJECT_DIR)/cmd -type f -name '*.go') $(shell find $(PROJECT_DIR)/pkg -type f -name '*.go')
