# Partner content-bridge backfill

Date: 2026-12-17
Status: Proposed (awaiting approval)

## Intent

Partners must receive Lightwell packages that already exist. The bridge delivers a package only when a `platform.lightwell.advisory-created` event arrives after that partner's consumer starts. A new consumer group starts at `OffsetNewest`. Advisories already marked notified for org `advisory-created` are not published again. Validated packages are not on that topic.

This job assembles the payload list for one partner and one repository, then calls that partner's existing `Process`. The delivery record is one Info log line per payload.

A Kafka replay does not do this. `POST /api/content-sources/v1/admin/bridge/:partner/simulate` calls the same handler for one posted CloudEvents body and queues one task per coordinate. Use that route for one package. This job is the bulk run.

## Layout

New package: `pkg/jfrog_bridge/backfill/`.

It assembles payloads and calls `PartnerHandler.Process`. It does not build a zip, an object layout, or an uploader.

The parent package exports two functions:

- `Handler(name string) (PartnerHandler, error)` uses the existing registry (`lookupPartner`, `newHandler`).
- `PartnerLog(partner string) zerolog.Logger` is the existing `partnerLog` helper (`component=content-bridge`).

The backfill package does not switch on partner names. A new partner is a new entry in the `partners` slice and a `Process` method. Register the job as `bridge-backfill` in `cmd/jobs/main.go`.

## Cloud job

Add an unscheduled job to `deployments/build/deployment.template.yaml`, the same shape as `sync-lightwell-advisories-force`. Then run `make deployment-generate`.

```yaml
- name: bridge-backfill
  concurrencyPolicy: "Forbid"
  podSpec:
    securityContext:
      runAsNonRoot: true
      runAsUser: 1001
    image: ${IMAGE}:${IMAGE_TAG}
    inheritEnv: true
    command:
      - /jobs
      - bridge-backfill
    env:{{ENV_VARS}}
```

No cron. A person starts the job from the cloud console. `Forbid` keeps two runs from overlapping. `/jobs` already loads config, logging, and the database. This job does not query the database.

Add these variables to `deployments/build/env-variables.yaml`. A later run changes variables.

| Variable | Role |
| --- | --- |
| `BRIDGE_BACKFILL_PARTNER` | Name in the partner registry, such as `sonatype` or `jfrog` |
| `BRIDGE_BACKFILL_REPOSITORY` | One catalog row, such as `lightwell/java/remediated` |
| `BRIDGE_BACKFILL_API_URL` | Lightwell API base. Default `https://console.redhat.com/api/lightwell/v0.1` |
| `BRIDGE_BACKFILL_LIMIT` | Cap on how many payloads to push. Empty means the whole list |
| `BRIDGE_BACKFILL_APPLY` | `true` calls `Process`. Any other value assembles the list and logs the count |

The job prints `set` or `unset` for each credential. It never prints the secret value.

| Input | Use |
| --- | --- |
| `LIGHTWELL_API_TOKEN` | Bearer token for the Lightwell API. The Lightwell service account must be a member of a User Access group that includes `lightwell-network`. An account outside that group authenticates and then receives an empty list |
| `clients.lightwell` username and password | Basic auth for `packages.redhat.com` |
| `sonatype_bridge.s3.*` | Required when the selected partner is Sonatype and apply is `true` |
| `jfrog_bridge.catalog_token` | Required when the selected partner is JFrog and apply is `true` |

## Catalog

The catalog is a table in the backfill package. Names and types come from `pkg/external_repos/lightwell_repos.json`. Predisclosure rows and demo rows are absent.

| Repository | API ecosystem | Security level | `osv_path` |
| --- | --- | --- | --- |
| `lightwell/java/remediated` | `maven` | `remediated` | `lightwell/osv/java/remediated` |
| `lightwell/java/validated` | `maven` | `validated` | none |
| `lightwell/python/remediated` | `python` | `remediated` | `lightwell/osv/python/remediated` |
| `lightwell/python/validated` | `python` | `validated` | none |
| `lightwell/javascript/remediated` | `npm` | `remediated` | `lightwell/osv/javascript/remediated` |
| `lightwell/javascript/validated` | `npm` | `validated` | none |

The artifact base is `https://packages.redhat.com/` plus the repository name. When `osv_path` is present, the OSV base is `https://packages.redhat.com/` plus that path, and the VEX base is the same path with `/osv/` replaced by `/vex/`. When `osv_path` is absent, the OSV base and the VEX base are empty.

The job reads only the row named by `BRIDGE_BACKFILL_REPOSITORY`. Any other repository name is a startup error.

Before `Handler` is called, overwrite that partner's `RegistryURL`, `RegistryOSVURL`, and `RegistryVEXURL` on `config.Get()` with the catalog values, including empty values. `SonatypeBridge` and `JFrogBridge` each have these fields. The existing `newHandler` then builds its registry client from them. A validated run must not keep a remediated OSV URL that was already in the config file.

The job refuses to start when the partner name is unknown, or when the repository, the API URL, or a catalog URL contains `predisclosure`, `-demo`, `/demo`, `demo=true`, or `/remediations`. The query value `demo=false` is required and is allowed.

## Embargo boundary

Predisclosure payloads are never read, listed, fetched, or uploaded. This includes `lightwell/java/predisclosure`, `lightwell/python/predisclosure`, `lightwell/java/predisclosure-demo`, and any OSV or VEX path that contains `predisclosure`.

Demo repositories in `lightwell_demo_repos.json` use a remediated base path, so a security-level query can return them. The job checks the `repository` field on every API row.

`GET /api/lightwell/v0.1/remediations` is forbidden. The job does not call that route.

After every API page, one row whose `repository` is not the selected name aborts the job before `Process`. The log line contains that repository name only. It does not contain the row body. The job fetches no registry bytes for that page.

An empty first page of `package_versions` or of `advisories` is a credential failure. The job exits before `Process`. This includes a Lightwell service account that is not in a User Access group with `lightwell-network`. That account receives an empty list and HTTP 200.

## Assemble

One invocation calls only the two routes for the selected repository.

```http
GET <api-url>/package_versions?ecosystem=<ecosystem>&security_level=<level>&limit=200&offset=<n>&demo=false
GET <api-url>/advisories?repository=<name>&limit=200&offset=<n>&demo=false
```

Page with `offset` until `meta.count` is exhausted. The page cap is 200.

Join in the client.

- The join key is the advisory `package_name`. For Maven that value is `group:artifact`.
- The release is each `fixed_versions` entry that also exists in `package_versions` for this repository. Drop a `fixed_versions` entry that is not in that list.
- Public CVE ids are the `upstream` values that match `^CVE-\d{4}-\d{4,}$`, the same expression as `cvePattern` in `pkg/jfrog_bridge/embargo_check.go`. Drop every other id, including GHSA ids.
- One release can fix several advisories. Merge the public CVE ids.
- A release with no public CVE id stays on the list. Its `CVEsFixed` is empty.

Build a `jfrog_bridge.Remediation`:

| Field | Source |
| --- | --- |
| `GroupID` | Maven group, the text before the first `:` in `package_name`. Empty for other ecosystems |
| `ArtifactID` | Maven artifact, the text after the first `:`. For other ecosystems, the package name |
| `Version` | The release version |
| `BaseVersion` | `rhlw.SplitVersion` of `Version` |
| `CVEsFixed` | The merged public CVE ids |
| `Checksums` | Maven only: `{artifact}-{version}.jar` mapped to the hex digest in the registry `{jar}.sha256` sidecar. A missing sidecar or a non-Maven row leaves the map empty. Do not invent a digest |

Read the sidecar with `clients.lightwell` basic auth. A 404 leaves the map empty. Any other HTTP error fails the job before `Process`.

Page the API and keep one page of payloads. Push that page before reading the next page.

When apply is not `true`, log the payload count, the package count, the CVE count, and the count of payloads with an empty `CVEsFixed`. Do not call `Handler` or `Process`.

## Push

When `BRIDGE_BACKFILL_APPLY` is `true`, call `Process` for each payload, up to `BRIDGE_BACKFILL_LIMIT`. The handler is the existing class for `BRIDGE_BACKFILL_PARTNER`.

`Process` fetches the registry objects, checks them, and uploads. The current classes behave as follows. The job does not branch around these results.

- Both handlers request a JAR and a POM. `FetchOSVRecords` downloads the OSV `PULP_MANIFEST` and every root `RHLW-*.json` on each call. `FetchVEX` downloads the VEX manifest on each call.
- An empty `CVEsFixed` fails the embargo check inside `Process`. `Process` fetches the JAR before that check.
- A JAR SHA-256 that does not match a non-empty `Checksums` map returns `*ChecksumMismatchError`. An empty map skips that check.
- Sonatype writes a partner S3 bucket that rejects overwrites. The same SHA-256 is delivered. Different bytes return `*ObjectConflictError`. The SBOM is uploaded last.
- `jfrogHandler.Process` writes `maven-metadata.xml` for the one version in that call. A later call replaces that object.
- SonarSource `Process` returns `upload contract is not defined`.

A `Process` error is logged. The job continues with the next payload. The job does not delete partner objects.

If the first 20 `Process` calls all fail, and the error text shares one class of `auth` (HTTP 401 or 403), `bucket`, or `url` (no such host, dial failure), the job stops. A timeout is a failure and is not an auth, bucket, or URL stop.

## Delivery log

After `Process` returns, write one Info line with `PartnerLog`. Fields:

| Field | Value |
| --- | --- |
| `partner` | Partner name |
| `repository` | Catalog repository |
| `gav` | `group:artifact:version` |
| `status` | `delivered` or `failed` |
| `delivered_at` | UTC timestamp when `status` is `delivered` |
| `error` | `Process` error text when `status` is `failed` |

`logPartnerPipeline` remains the Debug trace inside `Process`. The Info line is the record of which payload was delivered and when. The cloud log store keeps it.

A later run calls `Process` again. Sonatype conditional put treats identical bytes as delivered, and the log gets another `delivered` line.

## Tests

Colocate tests with the backfill package.

- The join merges CVE ids for one release, drops a `fixed_versions` entry that is not in `package_versions`, drops a GHSA id, and keeps a release with an empty CVE list.
- An API page that contains another repository name aborts before `Process`, and the log contains the repository name only.
- An empty first page returns the credential failure.
- A repository or URL that contains `predisclosure`, `demo=true`, `-demo`, `/demo`, or `/remediations` refuses to start.
- Apply calls `Process` once per payload and writes one Info line. A `Process` error is `failed` and the loop continues.
- Twenty auth failures stop the loop. The twenty-first payload is not sent.
- Apply unset does not call `Process`.

## First run

Set `BRIDGE_BACKFILL_PARTNER=sonatype` and `BRIDGE_BACKFILL_REPOSITORY=lightwell/java/remediated`. Leave apply unset. Confirm the log shows the payload count and that `Process` was not called. Then set apply and `BRIDGE_BACKFILL_LIMIT=1` for one coordinate that `TestLivePublish_SonatypeSpringCore` can already fetch. Then clear the limit.

## Acceptance

- `bridge-backfill` is a name in `cmd/jobs/main.go` and an unscheduled job in the deployment template.
- The list and the `Process` loop live in `pkg/jfrog_bridge/backfill/`.
- Partner and repository come from the environment. A new repository is a catalog row. A new partner is a registry entry and a `Process` method.
- Apply calls `PartnerHandler.Process` and no other uploader.
- Each payload produces one Info line with `partner`, `repository`, `gav`, `status`, and `delivered_at` when delivery succeeds.
- The payload count for `lightwell/java/remediated` matches `package_versions` for `ecosystem=maven` and `security_level=remediated`.
- The job does not request `/remediations`. A page that contains any other repository name aborts before `Process`.
- The job does not read a predisclosure or demo repository.

## Out of scope

- Predisclosure repositories, demo repositories, and `GET /remediations`. The job aborts if any of those appear.
- A new uploader or a new object layout.
- Rewriting Kafka offsets or clearing the `advisory-created` notification rows.
- Deleting or replacing objects that already conflict.
