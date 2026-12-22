# Partner content-bridge backfill

Date: 2026-12-21
Status: Proposed (awaiting approval)

This replaces the 2026-12-17 text of this file. The release list is still one partner and one repository. This revision adds ecosystem and channel seams, a predisclosure stub, and an optional local document layer over Pulp.

## Intent

Partners must receive Lightwell packages that already exist. The bridge delivers a package only when a `platform.lightwell.advisory-created` event arrives after that partner's consumer starts. A new consumer group starts at `OffsetNewest`. Advisories already marked notified for org `advisory-created` are not published again. Validated packages are not on that topic.

This job selects one partner and one repository, builds the release list for that repository, resolves the documents, and calls that partner's upload. The delivery record is one Info log line per release.

A Kafka replay does not do this. `POST /api/content-sources/v1/admin/bridge/:partner/simulate` calls the live handler for one posted CloudEvents body and queues one task per coordinate. Use that route for one package. This job is the bulk run.

`cmd/sonatype-backfill` remains the local Sonatype Java command until it calls this runner. The rules in this file win where that command differs. A local release that is absent from the selected repository list is not sent.

## Seams

The runner has four seams. A new partner, ecosystem, or channel is a new implementation of one seam. The runner does not switch on those names.

| Seam | This version | Later addition |
| --- | --- | --- |
| Partner | Sonatype upload of the resolved documents | A `Deliver` method on the next partner |
| Ecosystem | Maven artifact files, Maven SBOM path, Maven VEX lookup | A source for Python, npm, or Go |
| Channel | `validated` and `remediated` | Add `predisclosure` to the enabled set, then add its checks |
| Documents | Pulp, or a local file for a release that is already on the list | None |

`PartnerHandler.Process` stays the Kafka entry. It fetches its own registry bytes. The backfill does not call `Process`. `Process` ignores a local file and uploads a signature. The backfill calls `Deliver` with the documents it resolved.

```text
Deliver(ctx, release, docs) error
```

`docs` contains the ecosystem artifact files, the SBOM bytes, and, for `remediated`, the VEX name and bytes. It does not contain a `.asc` signature or an OSV file. Sonatype `Deliver` writes the existing object layout: the flat zip, `vex/<filename>`, and the SBOM last. It uses the existing S3 uploader. A partner with no `Deliver` method fails at startup with `partner delivery is not enabled`.

An ecosystem source fetches the artifact files for one release and the Pulp SBOM and VEX bytes. The runner asks the source for the catalog row's ecosystem. Maven is the source in this version. Python, npm, and Go implement the same source. The runner does not name `.jar` or `.pom`. A repository whose ecosystem has no source fails at startup with `ecosystem is not enabled`.

Go has no row in `pkg/external_repos/lightwell_repos.json`. Add the row when the Go source exists. Do not invent a Go repository name in this version.

## Channels

The channel set is `validated`, `remediated`, and `predisclosure`. The enabled set for this version is `validated` and `remediated`. `predisclosure` is a named value and is not enabled.

A repository is enabled only when its catalog row exists and its channel is in the enabled set. `predisclosure` fails at startup with `predisclosure is not enabled`. The job does not list, fetch, or upload that channel.

Demo rows and `GET /api/lightwell/v0.1/remediations` stay out. The job refuses an operator path, an operator URL, or an API repository name that contains `predisclosure`, `-demo`, `/demo`, `demo=true`, or `/remediations`. The query value `demo=false` is required and is allowed. This check does not apply to a URL copied from an enabled catalog row. No enabled row contains those strings. A later predisclosure row must be added to the enabled set first. The check then leaves that row's own URLs alone and still refuses every other predisclosure path.

## Layout

New package: `pkg/jfrog_bridge/backfill/`.

The package owns the release list, the document choice, and the `Deliver` loop. It does not build a zip, an object layout, or an uploader.

The parent package exports two functions:

- `Handler(name string) (PartnerHandler, error)` uses the existing registry (`lookupPartner`, `newHandler`).
- `PartnerLog(partner string) zerolog.Logger` is the existing `partnerLog` helper (`component=content-bridge`).

Register the job as `bridge-backfill` in `cmd/jobs/main.go`.

## Inputs

One runner. The local command and the cloud job set the same inputs.

| Input | Role |
| --- | --- |
| Partner | Name in the partner registry, such as `sonatype` |
| Repository | One enabled catalog row, such as `lightwell/java/remediated` |
| API URL | Lightwell API base. Default `https://console.redhat.com/api/lightwell/v0.1` |
| Dir | Optional directory of local SBOM and VEX files. Empty means this layer is off |
| Corrections | Optional corrections directory. Empty means this layer is off |
| Limit | Cap on how many releases to deliver. Empty or `0` means the whole list |
| Apply | `true` calls `Deliver`. Apply unset assembles through `Assemble` and does not transmit |
| Out | Optional directory. Write the partner object keys here and do not open the partner client |

The cloud job uses environment variables: `BRIDGE_BACKFILL_PARTNER`, `BRIDGE_BACKFILL_REPOSITORY`, `BRIDGE_BACKFILL_API_URL`, `BRIDGE_BACKFILL_LIMIT`, `BRIDGE_BACKFILL_APPLY`. Those five variables are in `env_bridge_backfill`. The generator adds them only to this job. The cloud job leaves the local directories empty. A local command passes `--dir` and `--corrections`.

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
    env:{{ENV_JOB_BRIDGE_BACKFILL}}
```

No cron. A person starts the job from the cloud console. `Forbid` keeps two runs from overlapping. `/jobs` already loads config, logging, and the database. This job does not query the database.

The run prints `set` or `unset` for each credential. It never prints the secret value.

| Input | Use |
| --- | --- |
| `clients.lightwell_api` client id and client secret | Service account for the Lightwell API. The module exchanges this pair for a bearer token. The account's org needs `lightwell-network` |
| `clients.lightwell` username and password | Basic auth for `packages.redhat.com` |
| `sonatype_bridge.s3.*` | Required when the selected partner is Sonatype and apply is `true` and `Out` is empty |
| `jfrog_bridge.catalog_token` | Required when the selected partner is JFrog and apply is `true` |

## Catalog

The enabled catalog is a table in the backfill package. Names and types come from `pkg/external_repos/lightwell_repos.json`. The table omits predisclosure rows and demo rows. Those names remain in the source file for a later channel.

| Repository | Ecosystem | Channel | `osv_path` |
| --- | --- | --- | --- |
| `lightwell/java/remediated` | `maven` | `remediated` | `lightwell/osv/java/remediated` |
| `lightwell/java/validated` | `maven` | `validated` | none |
| `lightwell/python/remediated` | `python` | `remediated` | `lightwell/osv/python/remediated` |
| `lightwell/python/validated` | `python` | `validated` | none |
| `lightwell/javascript/remediated` | `npm` | `remediated` | `lightwell/osv/javascript/remediated` |
| `lightwell/javascript/validated` | `npm` | `validated` | none |

The artifact base is `https://packages.redhat.com/` plus the repository name. When `osv_path` is present, the OSV base is `https://packages.redhat.com/` plus that path, and the VEX base is the same path with `/osv/` replaced by `/vex/`. When `osv_path` is absent, the OSV base and the VEX base are empty.

The job reads only the row named by the repository input. Any other repository name is a startup error.

Before the partner handler is built, write that row's artifact base, OSV base, and VEX base into the partner's `RegistryURL`, `RegistryOSVURL`, and `RegistryVEXURL`, including empty values. A validated run must not keep a remediated OSV URL from the config file.

Python and npm rows are in the table. This version has no source for them, so those rows fail at startup with `ecosystem is not enabled`. Maven `validated` and Maven `remediated` are the rows this version can run.

## Release list

The selected catalog row is the membership list. The job does not take membership from a Pulp repository name. `java-backport-landing` is not an input.

```http
GET <api-url>/package_versions?ecosystem=<ecosystem>&security_level=<channel>&limit=200&offset=<n>&demo=false
GET <api-url>/advisories?repository=<name>&limit=200&offset=<n>&demo=false
```

Page with `offset` until `meta.count` is exhausted. The page cap is 200. The job calls these two routes only.

After every API page, one row whose `repository` is not the selected name aborts the job before a registry read and before `Deliver`. The log line contains that repository name only. It does not contain the row body.

An empty first page of `package_versions` or of `advisories` is a credential failure. The job exits before `Deliver`. An org with no Lightwell feature receives an empty list and HTTP 200.

The release id is the purl. Maven keeps `group:artifact:version` in the log as `gav`.

Join in the client.

- The join key is the advisory `package_name`. For Maven that value is `group:artifact`.
- The release is each `fixed_versions` entry that also exists in `package_versions` for this repository. Drop a `fixed_versions` entry that is not in that list.
- Public CVE ids are the `upstream` values that match `^CVE-\d{4}-\d{4,}$`, the same expression as `cvePattern` in `pkg/jfrog_bridge/embargo_check.go`. Drop every other id, including GHSA ids.
- One release can fix several advisories. Merge the public CVE ids.

| Field | Source |
| --- | --- |
| Purl | Ecosystem, package name, and version |
| `GroupID` | Maven group, the text before the first `:` in `package_name`. Empty for other ecosystems |
| `ArtifactID` | Maven artifact, the text after the first `:`. For other ecosystems, the package name |
| `Version` | The release version |
| `BaseVersion` | `rhlw.SplitVersion` of `Version` |
| `CVEsFixed` | The merged public CVE ids |
| `Checksums` | Maven source only: `{artifact}-{version}.jar` mapped to the hex digest in the registry `{jar}.sha256` sidecar. A missing sidecar or a non-Maven row leaves the map empty. Do not invent a digest |

Read the sidecar with `clients.lightwell` basic auth. A 404 leaves the map empty. Any other HTTP error fails the job before `Deliver`.

## Documents

Pulp is the document source. A local file replaces the Pulp documents for the same release. The layer is off when `Dir` and `Corrections` are both empty.

Precedence for one release:

1. The corrections file, when `Corrections` names that release.
2. The `Dir` file, when `Dir` names that release and corrections does not.
3. Pulp.

Use the winning file whole. Do not copy a field from a lower layer into a local SBOM or a local VEX. A corrections hit that does not contain both files does not fall through to Pulp for the missing file.

A local purl that is not on the selected repository's release list stops the job before a registry read and before `Deliver`. The log contains that purl only. The Sonatype command currently delivers some of those extra releases. This runner must not.

`Dir` uses `backfill-actions.json`. Each build has a module purl, an SBOM file, and a VEX file. Paths stay inside the directory. `Corrections` uses the operator's `vex-sbom-actions.json` files. Each entry has a module purl and the corrected SBOM and VEX. The loader does not embed a ticket directory name. The operator passes the directory. Ignore `original/`, `osv/`, checksum sidecars, and `.asc` files.

Pulp reads use the catalog artifact base and, for `remediated`, the catalog VEX base. The SBOM read returns the `.bom.json` only. It does not request a signature.

Channel document rules:

| Channel | Required documents | Missing documents |
| --- | --- | --- |
| `remediated` | SBOM and VEX | Skip the release. Status `skipped`. Continue |
| `validated` | Ecosystem artifact files. SBOM when the winning layer has one | Do not require a VEX. Do not read the VEX base |
| `predisclosure` | Not enabled | Startup error |

A `remediated` release with no public CVE id and no local VEX is a skip. Do not copy CVE ids from another module. Do not invent a `.cyclonedx.json` URL.

A skipped release is not a failed release. The process exit code stays success when every other release is delivered or skipped.

## Embargo

Run these checks before `Deliver` writes any object for that release.

- A VEX id that does not match `^CVE-\d{4}-\d{4,}$` fails that release. This includes `GHSA-` and `LTWL-` ids. Status is `failed`. The loop continues. The check applies to a local VEX and to a Pulp VEX.
- The Maven source runs the existing JAR checksum check when `Checksums` is non-empty. An empty map skips that check.
- This document set has no OSV file. `Deliver` must not fetch or upload OSV. The live `Process` path is unchanged and may still fetch OSV for Kafka.

## Push

When apply is `true` and `Out` is empty, call `Deliver` for each release that was not skipped, up to the limit. When `Out` is set, `Deliver` writes the object keys under that directory and does not open the partner client. When apply is not `true` and `Out` is empty, log the release count, the package count, the CVE count, and the count of releases with an empty `CVEsFixed`. Apply unset assembles through `Assemble` and does not transmit.

`Deliver` errors are logged. The job continues with the next release. The job does not delete partner objects.

If the first 20 `Deliver` calls all fail, and the error text shares one class of `auth` (HTTP 401 or 403), `bucket`, or `url` (no such host, dial failure), the job stops. A timeout is a failure and is not an auth, bucket, or URL stop.

Sonatype behavior inside `Deliver`:

- The zip is the JAR, the POM, and a classifier JAR only when that fetch returns bytes. Classifier names are `sources` and `javadoc`.
- The SBOM is uploaded last.
- The same SHA-256 is delivered on a repeated run. Different bytes return `*ObjectConflictError`.
- No object key ends in `.asc`.

## Delivery log

After each release, write one Info line with `PartnerLog`. Fields:

| Field | Value |
| --- | --- |
| `partner` | Partner name |
| `repository` | Catalog repository |
| `purl` | Release purl |
| `gav` | `group:artifact:version` for Maven. Empty for other ecosystems |
| `status` | `delivered`, `written`, `dry-run`, `skipped`, or `failed` |
| `delivered_at` | UTC timestamp when `status` is `delivered` |
| `error` | Error text when `status` is `failed` or `skipped` |
| `keys` | Partner object keys when `Deliver` returns them |

`logPartnerPipeline` remains the Debug trace inside the partner method. The Info line is the record of which release was delivered and when. The cloud log store keeps it.

A later run calls `Deliver` again. Sonatype conditional put treats identical bytes as delivered, and the log gets another `delivered` line.

## Tests

Colocate tests with the backfill package.

- The join merges CVE ids for one release, drops a `fixed_versions` entry that is not in `package_versions`, drops a GHSA id, and keeps the release on the list.
- An API page that contains another repository name aborts before `Deliver`, and the log contains the repository name only.
- An empty first page returns the credential failure.
- `predisclosure` as the channel fails at startup with `predisclosure is not enabled`. No registry client is opened.
- A repository or URL that contains `demo=true`, `-demo`, `/demo`, or `/remediations` refuses to start.
- A Python or npm repository fails at startup with `ecosystem is not enabled`.
- A partner with no `Deliver` fails at startup with `partner delivery is not enabled`.
- Corrections win over `Dir`. `Dir` wins over Pulp. The uploaded SBOM and VEX are the winning bytes, whole.
- A local purl that is not on the release list aborts before `Deliver`.
- A `remediated` release with no SBOM or no VEX is `skipped`. The loop continues.
- A VEX id that is not a public CVE is `failed`. No object for that release is uploaded.
- Apply calls `Deliver` once per delivered release and writes one Info line. A `Deliver` error is `failed` and the loop continues.
- Twenty auth failures stop the loop. The twenty-first release is not sent.
- Apply unset, with `Out` empty, assembles through `Assemble` and does not transmit.

## First run

Select partner `sonatype` and repository `lightwell/java/remediated`. Leave apply unset and leave `Dir` empty. Confirm the log shows the release count. Apply unset assembles through `Assemble` and does not transmit. Then set apply and limit `1` for one coordinate that `TestLivePublish_SonatypeSpringCore` can already fetch. Then clear the limit.

A local overlay run sets `Dir` or `Corrections` only after that Pulp-only check. The directory must name releases from `lightwell/java/remediated` only.

## Acceptance

- `bridge-backfill` is a name in `cmd/jobs/main.go` and an unscheduled job in the deployment template.
- The list, the document choice, and the `Deliver` loop live in `pkg/jfrog_bridge/backfill/`.
- Partner, ecosystem, and channel are data. The runner does not switch on those names.
- Maven `validated` and Maven `remediated` run. Python, npm, and Go fail at startup until a source exists. `predisclosure` fails at startup until it is added to the enabled set.
- A local file replaces Pulp documents only for a purl on the selected repository list.
- Apply calls `Deliver` and no other uploader. The document set has no `.asc` and no OSV file.
- Each release produces one Info line with `partner`, `repository`, `purl`, `status`, and `delivered_at` when delivery succeeds.
- The release count for `lightwell/java/remediated` matches `package_versions` for `ecosystem=maven` and `security_level=remediated`.
- The job does not request `/remediations`. A page that contains any other repository name aborts before `Deliver`.
- The job does not read a predisclosure or demo repository.

## When predisclosure is enabled

Do not implement this section in this version. The enabled-channel set is the switch. A later change adds the predisclosure catalog rows, adds `predisclosure` to the enabled set, and adds the checks below. Validated and remediated behavior stays as written.

- The operator must select the predisclosure repository. A validated or remediated run still aborts when an API page names a predisclosure repository.
- A local purl must still be on the selected repository's list.
- Scan the SBOM and the VEX for a non-public id before upload.
- Log the repository name or the purl. Do not log the document body.
- Add the partners that may receive the channel. A partner that is absent from that list fails at startup for a predisclosure repository.

## Out of scope

- A predisclosure upload. The channel value exists and the startup error is the stub.
- A Python, npm, or Go source. The catalog rows for Python and npm exist. The source does not.
- A ticket path or a single withdrawn coordinate inside the shared runner. The operator passes those as inputs to a Sonatype run.
- A new uploader or a new object layout. `Deliver` uses the partner's existing uploader.
- Rewriting Kafka offsets or clearing the `advisory-created` notification rows.
- Deleting or replacing objects that already conflict.
- `GET /remediations`, demo repositories, and a local release that is not on the selected list.
