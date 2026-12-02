##
# Set of rules to interact with a local database
# from a container and database initialization.
#
# Requires 'mk/docker.mk'
##

DATABASE_COMPOSE_OPTIONS=CONTENT_DATABASE_USER=$(DATABASE_USER) \
                         	CONTENT_DATABASE_PASSWORD=$(DATABASE_PASSWORD) \
                         	CONTENT_DATABASE_DATABASE_NAME=$(DATABASE_NAME) \
                         	CONTENT_DATABASE_PORT=$(DATABASE_EXTERNAL_PORT)

.PHONY: .db-health-wait
.db-health-wait:
	@while [ $$($(DOCKER) ps | grep postgres-content | grep healthy | wc -l) != 1 ]; do printf "."; sleep 1; done

.PHONY: db-migrate-up
db-migrate-up: $(GO_OUTPUT)/dbmigrate ## Run dbmigrate up
	$(GO_OUTPUT)/dbmigrate up

.PHONY: db-seed-coverage
ORG_ID ?= acme
db-seed-coverage: $(GO_OUTPUT)/dbmigrate ## Seed one coverage report for local dev (ORG_ID=)
	$(GO_OUTPUT)/dbmigrate seed-coverage -org-id "$(ORG_ID)"

.PHONY: db-cli-connect
db-cli-connect: ## Open a postgres cli in the container (it requires db-up)
	$(COMPOSE_COMMAND) exec postgres-content psql "sslmode=disable dbname=$(DATABASE_NAME) user=$(DATABASE_USER) host=$(DATABASE_HOST) port=$(DATABASE_INTERNAL_PORT) password=$(DATABASE_PASSWORD)"

.PHONY: db-dump-table
db-dump-table:
	$(COMPOSE_COMMAND) exec postgres-content pg_dump --table "$(DATABASE_TABLE)" --schema-only --dbname=$(DATABASE_NAME) --host=$(DATABASE_HOST) --port=$(DATABASE_INTERNAL_PORT) --username=$(DATABASE_USER)

.PHONY: db-shell
db-shell:
	$(COMPOSE_COMMAND) exec postgres-content bash

.PHONY: sync-lightwell-vulnerabilities
sync-lightwell-vulnerabilities: ## Populate the local Beacon database from production Jira (requires CLIENTS_JIRA_TOKEN)
	@: "$${CLIENTS_JIRA_TOKEN:?Set CLIENTS_JIRA_TOKEN to your Jira API token}"
	@job_log=$$(mktemp) || exit 1; \
	job_status=$$(mktemp) || exit 1; \
	trap 'rm -f "$$job_log" "$$job_status"' EXIT; \
	{ { CLIENTS_JIRA_URL="$${CLIENTS_JIRA_URL:-https://redhat.atlassian.net/}" \
		CLIENTS_JIRA_USER="$${CLIENTS_JIRA_USER:-lightwell-ui-bot@redhat.com}" \
		go run cmd/jobs/main.go sync-lightwell-vulnerabilities; \
		echo $$? >"$$job_status"; } 2>&1 1>&3 3>&- | tee "$$job_log" >&2; } 3>&1; \
	status=$$(cat "$$job_status"); \
	if [ "$${status:-1}" -ne 0 ]; then \
		if grep -q 'Failed to connect to database' "$$job_log" && \
			grep -q 'dial tcp .*connection refused' "$$job_log"; then \
			if grep -Eq 'dial tcp (127\.0\.0\.1|\[::1\]):5433: connect: connection refused' "$$job_log"; then \
				echo 'Start and migrate local PostgreSQL with make compose-up, then retry.' >&2; \
			else \
				echo 'Start PostgreSQL at the address shown above or check your database host and port, then retry.' >&2; \
			fi; \
		fi; \
		exit "$${status:-1}"; \
	fi
