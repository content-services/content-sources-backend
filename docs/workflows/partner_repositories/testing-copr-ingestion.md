# Testing Copr Ingestion

Test the Copr build ingestion path against local compose, the local SASL_SSL listener (stands in for IT-managed Kafka), or the real IT cluster. See [Copr Ingestion](copr-ingestion.md) for what the pipeline does.

## Fixtures

Fixtures in [`test/kafka/copr/`](../../../test/kafka/copr/) cover successful builds, invalid messages, and skipped event types. They work identically on both Kafka clusters.

| File | Expected result |
|------|-----------------|
| `generated/build-end.json` | Creates repository and first snapshot for Copr org (`clients.pulp.copr_org_id`, default `-5`) |
| `generated/build-end-second-build.json` | Adds second snapshot to same repository |
| `generated/raw-build-end.json` | Raw message, as Copr's MsgBusKafka sends it: the build data on its own, with the event type in a `topic` header. Creates a separate `@nvidia/libnvidia-container for RHEL 10 x86_64` repository and its first snapshot |
| `build-end-missing-fields.json` | Skipped; logs `skipping invalid message` |
| `build-end-data-only.json` | Skipped; logs `skipping invalid message` (not a CloudEvent, and as a raw message it has no `topic` header) |
| `build-end-unexpected-type.json` | Skipped; logs `skipping event type` (debug) |

Only `rhel-*` chroots create repositories (`CoprChrootDistros` in `pkg/config/value_constraints.go`). Repositories are named by Copr project (with owner) and chroot: `@nvidia/cuda for RHEL 9 x86_64`.

`make copr-pulp-setup` simulates three Copr builds in Pulp (domain `clients.pulp.copr_domain`) and writes `generated/build-end.json`, `generated/build-end-second-build.json` and `generated/raw-build-end.json` with real Pulp hrefs. `copr-send` and `copr-verify` use these automatically. Other fixtures keep fake hrefs since they're skipped before Pulp access.

Send `build-end.json` before `build-end-second-build.json`. Resending either won't create another snapshot. `raw-build-end.json` builds in its own repository, so it can go in the same session, in any order. Skipped messages are still committed; check logs for results.

`raw-build-end.json` only works with its `topic: copr.build.end` record header — without one, a raw message is indistinguishable from any other JSON and is skipped as invalid. `copr-send` adds the header for it automatically (`COPR_RAW_FIXTURES` in `mk/copr.mk`); add it yourself with `KAFKA_MESSAGE_HEADERS="topic:copr.build.end"` if you call `kafka-produce-message` directly.

## End-to-end test

With compose services up and `copr_ingest.enabled: true` in `configs/config.yaml`:

```sh
make copr-pulp-setup   # once, or after recreating Pulp
make copr-verify
```

`copr-verify` runs [`scripts/copr/verify.sh`](../../../scripts/copr/verify.sh): it starts consumer and task worker, waits for consumer group join, sends all fixtures in order, waits for each snapshot task to complete, checks outcome, and stops:

```
==> Starting the consumer and task worker, logging to /tmp/copr-verify.wl7HBM.log
==> Waiting for it to join group content-sources-copr joined
==> Consuming from cluster it_managed
==> Sending build-end
    waiting for its snapshot task. done
...
==> Result
    partition 0: 19 committed, 0 not committed yet (consumer sarama-4060cee8-... on /10.89.0.3)
    content_sources_copr_build_end_events_total{outcome="enqueued"} 3
    content_sources_copr_build_end_events_total{outcome="failed"} 0
    content_sources_copr_build_end_events_total{outcome="invalid"} 2

ok: 3 builds enqueued and snapshotted, 2 invalid messages skipped, 1 event type ignored
```

Fails loudly on errors, keeps the app log, and prints the path when tasks fail or counts mismatch. Waiting ensures reliability: consumer groups start at topic end, so fixtures must be sent after join. The first two builds share a repository created by the first; the raw one builds in its own.

**Stop `make run` first** — both bind `:8000` for liveness, causing the second to exit. `copr-verify` detects this.

Works identically on `clowder` and `it_managed` clusters; reports which cluster was used.

## Manual testing

Watch individual messages move through the system. `make run` includes `copr-ingest`, `task-worker`, and `instrumentation`:

```sh
make run
```

In another terminal:

```sh
make copr-send                              # defaults to build-end
make copr-send FIXTURE=raw-build-end        # raw message; the topic header is added for you
make copr-send FIXTURE=build-end-data-only
make copr-status   # committed offsets, connected consumer, metrics
make copr-watch    # follow topic without affecting consumer group
```

`copr-send` fills in topic and unique message key, auto-selects `generated/` copies for Pulp-backed fixtures, and adds the `topic` record header for raw ones. Send only after consumer is running.

Check app logs for task progress and skip reasons.

| Target | Does |
|--------|------|
| `make copr-pulp-setup` | Create Copr repo in Pulp, write `generated/` fixtures |
| `make copr-verify` | End-to-end test with assertions |
| `make copr-send FIXTURE=` | Send one fixture to topic |
| `make copr-status` | Show committed offsets, consumer, metrics |
| `make copr-watch` | Follow topic (read-only) |

Override `COPR_TOPIC`, `COPR_GROUP_ID`, `COPR_FIXTURE_DIR`, `COPR_METRICS_URL` (from `mk/variables.mk`) if your `configs/config.yaml` differs.

## Building with your own rpms

The fixtures build whatever `copr-pulp-setup` synced. To send rpms you picked through the same path, [`scripts/uploads.py`](../../../scripts/uploads.py) can stand in for Copr:

```sh
python3 scripts/uploads.py copr-upload @nvidia/cuda/rhel-9-x86_64 foo.rpm bar.rpm
```

It uploads the rpms into that Copr project's repository in the Copr domain (creating the domain, repository and distribution if they're new), adds them in one new repository version, publishes it, and sends a `copr.build.end` message naming that publication. The consumer, the snapshot task, and the repository that comes out of them then run against content you chose. Each run is one build: run it again with other rpms to add a second snapshot to the same repository.

The argument is the Copr project and chroot (`[@]owner/project/chroot`), not a repository uuid, and no identity header is needed — nothing goes through the content-sources API. Pulp and Kafka are reached the way `create_repo.sh` and `copr-send` reach them: `PULP_URL`, `PULP_USER`/`PULP_PASS` or `PULP_CLIENT_CERT`, and `COPR_TOPIC`.

By default it sends the raw message Copr's MsgBusKafka sends: the build data on its own, with the event type in a `topic` record header. It carries `publication_href` both at the top level, where the consumer reads it, and under `pulp`, where Copr puts it.

| Option | Does |
|--------|------|
| `--copr-build-id 1234` | Set the build id (default: a unique, increasing number) |
| `--copr-status 0` | Report an unsuccessful build, which the consumer skips |
| `--cloudevent` | Wrap the build data in a CloudEvent instead of sending Copr's raw message |
| `--no-event` | Do the Pulp half only, and print the message it would have sent |
| `--copr-domain`, `--topic` | Override the Pulp domain and the Kafka topic |

Give it a project and chroot that a catalog import already materialized and the consumer matches the build to that repository configuration, custom chroot and all; otherwise the usual `rhel-*` chroot rules decide whether a repository is created. The chunking and failure-injection options work here too, against Pulp's upload API; `--help` and the comment at the top of the script cover them.

## Testing IT-Kafka path locally

Copr publishes to IT-managed Kafka (SASL/SCRAM-SHA-512 over TLS). The compose broker exposes a matching **SASL_SSL listener on `localhost:9094`** with `copr`/`copr-password` SCRAM user and self-signed CA, so this code path can be tested without VPN.

`make compose-up` runs `scripts/copr/kafka_certs.sh` (writes certs to `compose_files/kafka/secrets/`) and `make kafka-scram-user-create` (creates user).

Point the consumer at it in `configs/config.yaml`:

```yaml
copr_ingest:
  enabled: true
  kafka_cluster: it_managed

it_kafka:
  bootstrap:
    servers: localhost:9094
  sasl:
    username: copr
    password: copr-password
    mechanism: SCRAM-SHA-512
    protocol: SASL_SSL
  capath: compose_files/kafka/secrets/ca.crt
```

Check the listener first:

```sh
make kafka-sasl-check   # opens SCRAM-SHA-512/TLS connection; pass = certs and user are good
```

For `make copr-watch-it` against this listener:

```sh
export IT_KAFKA_BOOTSTRAP_SERVERS="localhost:9094"
export IT_KAFKA_SASL_USERNAME="copr"
export IT_KAFKA_SASL_PASSWORD="copr-password"
export IT_KAFKA_CAPATH="compose_files/kafka/secrets/ca.crt"
```

Then run fixtures as above. `make copr-verify` reports `cluster=it_managed`; `make run` logs `cluster=it_managed brokers=localhost:9094`. If either says `cluster=clowder`, config isn't loaded.

Startup logs precede connection attempts. Verify SASL_SSL with `make copr-status`: `sarama-<uuid>` consumer owning partition = success. Bad credentials fail: `SASL Authentication failed`, no consumer start.

**Expected behaviors:**

- **SCRAM user recreates on container recreate** — credentials live in KRaft metadata log (not persisted). `compose-up` handles it; manually run `make kafka-scram-user-create` if needed. Check with `make kafka-scram-user-describe`.
- **Fixtures still produce over plaintext 9092** — both listeners front the same broker/topics. A PLAINTEXT-produced message is consumed over SASL_SSL identically. SASL listener only exercises consumer auth (the difference between clusters). Producing over SASL adds no coverage.

## Running against real IT Kafka

Note that this would fail to create any snapshots because the pulp resources don't exist locally

1. Connect to VPN
2. In `configs/config.yaml`:
   - Set `copr_ingest.enabled: true` and `copr_ingest.kafka_cluster: it_managed`
   - Set `it_kafka.bootstrap.servers`, username, password from shared credential store
   - **Leave `it_kafka.capath` empty** — IT brokers present publicly trusted chain (system trust store works). Only difference from local setup.

### Watching IT topic

**Environment variables** — the same names the service reads (`IT_KAFKA_*`)

```sh
export IT_KAFKA_BOOTSTRAP_SERVERS="kafka-broker1.example.com:9094,kafka-broker2.example.com:9094"
export IT_KAFKA_SASL_USERNAME="your-username"
export IT_KAFKA_SASL_PASSWORD="your-password"
# Optional (defaults):
export IT_KAFKA_SASL_MECHANISM="SCRAM-SHA-512"
export IT_KAFKA_SASL_PROTOCOL="SASL_SSL"
export IT_KAFKA_CAPATH=""  # empty = system trust store
```

```sh
make copr-watch-it                          # new messages (latest)
make copr-watch-it IT_KAFKA_OFFSET=earliest # whole retained topic
```

Follows a topic on IT-managed Kafka and prints each message.
It consumes under its own throwaway group, `content-sources-watch-$USER`,  never the ingest group, with auto-commit off, so
watching can't take partitions away from a running copr-ingest or move its offsets.


**Notes:**

- These exports override `configs/config.yaml` for the service too, not just the watch script: If `it_kafka.capath` still holds the compose CA, `make copr-verify` fails with `certificate signed by unknown authority`. Unset them before running against compose.
- Credentials need read access to both topic and the throwaway group. If ACL is scoped to `content-sources-copr` only, pass `IT_KAFKA_GROUP_ID` matching the ACL (but not `content-sources-copr` while consumer is running).
- Group lingers empty on cluster after stopping (harmless).

**Failures:** `SASL authentication error` = bad credentials. `TLS handshake error` = `IT_KAFKA_CAPATH` points at compose CA (should be empty). Success = VPN route, TLS chain, SCRAM credentials all good.

**Note:** `kcat` 1.7.1 (last release) bundles librdkafka 1.8.2, whose SCRAM-SHA-512 Kafka 4.x brokers reject — fails locally and against IT.
