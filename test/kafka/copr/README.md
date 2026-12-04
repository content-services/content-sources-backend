# Copr build end fixtures

Sample Copr build end events for testing the `copr-ingest` consumer.

| File | Expected result |
|------|-----------------|
| `generated/build-end.json` | Creates the repository and its first snapshot for the Copr org (`clients.pulp.copr_org_id`, `-5` by default) |
| `generated/build-end-second-build.json` | Adds a second snapshot to the same repository |
| `build-end-missing-fields.json` | No task; logs `skipping invalid message` |
| `build-end-data-only.json` | No task; logs `skipping invalid message` |
| `build-end-unexpected-type.json` | No task; logs `skipping event type` at debug level |

The two `generated/` files are written by `make copr-pulp-setup` (gitignored), which fills in real
Pulp hrefs. Send those, not the committed `build-end.json` and `build-end-second-build.json`
they're copied from. The rest keep fake hrefs, since they're skipped before Pulp is accessed.

To run all of them end to end:

```sh
make copr-pulp-setup
make copr-verify
```

For sending them one at a time, and for testing the IT-managed Kafka path, see
[docs/workflows/partner_repositories/testing-copr-ingestion.md](../../../docs/workflows/partner_repositories/testing-copr-ingestion.md).
