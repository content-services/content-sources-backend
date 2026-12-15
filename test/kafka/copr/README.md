# Copr build end fixtures

Sample Copr build end events for testing the `copr-ingest` consumer.

| File | Expected result |
|------|-----------------|
| `generated/build-end.json` | Creates the repository and its first snapshot for the Copr org (`clients.pulp.copr_org_id`, `-5` by default) |
| `generated/build-end-second-build.json` | Adds a second snapshot to the same repository |
| `generated/raw-build-end.json` | Raw message, as Copr's MsgBusKafka sends it: only the build data, with the event type in a `topic` header (see below). Creates a separate `@nvidia/libnvidia-container for RHEL 10 x86_64` repository and its first snapshot, so it can be sent in the same session as the CloudEvent fixtures |
| `build-end-missing-fields.json` | No task; logs `skipping invalid message` |
| `build-end-data-only.json` | No task; logs `skipping invalid message` (not a CloudEvent, and as a raw message it has no `topic` header) |
| `build-end-unexpected-type.json` | No task; logs `skipping event type` at debug level |

The three `generated/` files are written by `make copr-pulp-setup` (gitignored), which fills in real
Pulp hrefs. Send those, not the committed `build-end.json`, `build-end-second-build.json` and
`raw-build-end.json` they're copied from. The rest keep fake hrefs, since they're skipped before
Pulp is accessed.

To run all of them end to end:

```sh
make copr-pulp-setup
make copr-verify
```

For sending them one at a time, and for testing the IT-managed Kafka path, see
[docs/workflows/partner_repositories/testing-copr-ingestion.md](../../../docs/workflows/partner_repositories/testing-copr-ingestion.md).
