# Partner content-bridge backfill

The `bridge-backfill` job sends existing Lightwell packages to one partner. The Kafka consumer delivers a package only when an advisory event arrives after that consumer starts. This job selects one partner and one repository, builds the release list, resolves the documents, and uploads.

Run it from the repository root:

```sh
go run ./cmd/jobs bridge-backfill --partner sonatype --repository lightwell/java/remediated
```

| Flag | Meaning |
| --- | --- |
| `--partner` | `sonatype` or `jfrog`. `sonarsource` has no delivery and fails at startup |
| `--repository` | One catalog row, such as `lightwell/java/remediated` |
| `--api-url` | Lightwell API base. Default `https://console.redhat.com/api/lightwell/v0.1` |
| `--limit` | Maximum releases to assemble or upload. `0` is the whole list |
| `--apply` | Upload. Without this flag the job assembles the payload and does not transmit |
| `--out` | Write the partner object keys under this directory. The partner client stays closed |
| `--dir` | Optional directory of local SBOM and VEX files |
| `--corrections` | Optional corrections directory |
| `--state-file` | Where delivered releases are recorded. Default `~/.cache/content-sources-backfill/<partner>_<repository>.json`, with `/` in the repository replaced by `-`. See [Resume state](#resume-state) |
| `--reprocess-all` | Process releases that the state file marks as delivered. See [Resume state](#resume-state) |

The cloud job reads `BRIDGE_BACKFILL_PARTNER`, `BRIDGE_BACKFILL_REPOSITORY`, `BRIDGE_BACKFILL_API_URL`, `BRIDGE_BACKFILL_LIMIT`, and `BRIDGE_BACKFILL_APPLY`. It has no cron. Start it from the cloud console. `Forbid` keeps two runs from overlapping. `/jobs` loads config, logging, and the database. This job does not query the database.

`--apply` calls `Deliver`. `--out` calls `Deliver` through a directory writer. With both unset, the job downloads the checksums, the artifact files, the SBOM, and the VEX, calls `Assemble`, and logs the object keys.

## Config

The run prints `set` or `unset` for each credential. It does not print the secret.

| Key | When |
| --- | --- |
| `clients.lightwell_api.client_id` and `client_secret` | Always. The job exchanges this pair for a bearer token. The account's org needs `lightwell-network` |
| `clients.lightwell.username` and `password` | Always. Basic auth for `https://packages.redhat.com/` |
| `sonatype_bridge.s3.name`, `region`, `access_key`, `secret_key` | Sonatype with `--apply` and no `--out`. Leave `url` empty for AWS. Set `use_path_style` for a path-style endpoint |
| `jfrog_bridge.catalog_token` | JFrog with `--apply` |

`request_timeout` is seconds. The registry client uses 100 when `sonatype_bridge.request_timeout` is unset. The API client timeout is 100 seconds. Viper maps a config key to an environment variable by replacing `.` with `_`, for example `CLIENTS_LIGHTWELL_USERNAME`.

## Catalog

The catalog table is in `pkg/jfrog_bridge/backfill/`. Names come from `pkg/external_repos/lightwell_repos.json`. Predisclosure rows and demo rows are omitted.

| Repository | Ecosystem | Channel | `osv_path` |
| --- | --- | --- | --- |
| `lightwell/java/remediated` | `maven` | `remediated` | `lightwell/osv/java/remediated` |
| `lightwell/java/validated` | `maven` | `validated` | none |
| `lightwell/python/remediated` | `python` | `remediated` | `lightwell/osv/python/remediated` |
| `lightwell/python/validated` | `python` | `validated` | none |
| `lightwell/javascript/remediated` | `npm` | `remediated` | `lightwell/osv/javascript/remediated` |
| `lightwell/javascript/validated` | `npm` | `validated` | none |

The artifact base is `https://packages.redhat.com/` plus the repository name. When `osv_path` is set, the OSV base is `https://packages.redhat.com/` plus that path, and the VEX base is the same path with `/osv/` replaced by `/vex/`. An empty `osv_path` leaves both bases empty. Before the handler opens, those three bases are written into the partner registry config, including the empty values.

The job reads only the named row. Any other repository name is a startup error. Python and npm rows fail with `ecosystem is not enabled`. Go has no catalog row. Maven `validated` and Maven `remediated` are the rows the job can run.

The job refuses an operator path, an operator URL, or an API repository name that contains `predisclosure`, `-demo`, `/demo`, `demo=true`, or `/remediations`. The query `demo=false` is required. This check does not apply to a URL copied from an enabled catalog row. `predisclosure` fails at startup with `predisclosure is not enabled`.

## Release list

Membership comes from the Lightwell API. The job calls these two routes and pages with `offset` until `meta.count` is exhausted. The page size is 200.

```http
GET <api-url>/package_versions?ecosystem=<ecosystem>&security_level=<channel>&limit=200&offset=<n>&demo=false
GET <api-url>/advisories?repository=<name>&limit=200&offset=<n>&demo=false
```

A page that contains a repository other than the selected name aborts the job before any registry read. The log contains that repository name only.

An empty first page is a credential failure. An org without the Lightwell feature gets HTTP 200 and an empty list.

`package_versions` returns the upstream version in `version` and the release suffix in `release`. The join uses the purl version when that version ends with the release and the character before the release is `.`, `-`, or `+`. Advisory `fixed_versions` uses this full version. A row whose purl does not contain the full version is an error and is left out of the join.

The join key is the advisory `package_name`. For Maven that value is `group:artifact`. Each `fixed_versions` entry must also exist in `package_versions` for this repository. Public CVE ids match `^CVE-\d{4}-\d{4,}$` (`IsPublicCVE` in `pkg/jfrog_bridge/embargo_check.go`). Other ids, including GHSA ids, are dropped. Several advisories for one release merge their public CVE ids.

| Field | Source |
| --- | --- |
| Purl | Ecosystem, package name, and full version |
| Group, artifact | Maven `package_name`, split on the first `:`. Other ecosystems use the package name as the artifact and leave the group empty |
| Version | Full version from the purl |
| Base version | `rhlw.SplitVersion` |
| CVEs fixed | Merged public CVE ids |
| Checksums | Maven only. `{artifact}-{version}.jar` maps to the hex digest in the `{jar}.sha256` sidecar |

A checksum 404 leaves the map empty. Any other checksum HTTP error stops the job. The sidecar request uses `clients.lightwell` basic auth.

## Documents

Pulp is the document source. A local file replaces the Pulp bytes for the same release. Both layers are off when `--dir` and `--corrections` are empty.

Precedence for one release:

1. The corrections file, when `--corrections` names that release.
2. The `--dir` file, when `--dir` names that release and corrections does not.
3. Pulp.

Use the winning file whole. A corrections hit that lacks a file does not read Pulp for the missing file. A local purl that is not on the release list stops the job before any registry read. The log contains that purl only.

`--dir` contains `backfill-actions.json`. Each build has a module purl, an SBOM file, and a VEX file. Paths stay inside the directory. `--corrections` contains `vex-sbom-actions.json`. Each entry has a module purl and the corrected SBOM and VEX. Ignore `original/`, `osv/`, checksum sidecars, and `.asc` files.

A Pulp SBOM read returns the `.bom.json` only.

| Channel | Documents |
| --- | --- |
| `remediated` | SBOM and VEX are required. A missing file skips the release. A release with no public CVE and no local VEX is skipped |
| `validated` | Artifact files, and the SBOM when the winning layer has one. The VEX base is not read |
| `predisclosure` | Startup error |

A skipped release is not a failure. The process exits 0 when every release is delivered or skipped.

Before upload, a VEX id that is not a public CVE fails that release and the loop continues. The Maven source checks the JAR checksum when the checksum map is non-empty. The document set has no OSV file, and `Deliver` does not fetch or upload one. The Kafka `Process` path is unchanged.

## Payloads

`pkg/jfrog_bridge/backfill/` owns the list, the document choice, and the loop. It calls `Assemble` or `Deliver`. The partner package builds the payload.

Sonatype objects, in order:

| Object | Key |
| --- | --- |
| Flat zip | `packages/maven/<group>/<name>/<version>/<name>-<version>.zip` |
| VEX | `vex/<filename>` |
| SBOM | `packages/maven/<group>/<name>/<version>/<name>-<version>.bom.json` |

The zip contains the JAR, the POM, and a `sources` or `javadoc` JAR when that fetch returns bytes. Empty files and `.asc` files are omitted. The SBOM is last. Identical SHA-256 bytes are delivered again. Different bytes return `*ObjectConflictError`. No key ends in `.asc`.

JFrog objects, under the group path:

| Object | Key |
| --- | --- |
| JAR | `<group>/<artifact>/<version>/<artifact>-<version>.jar` |
| POM | `<group>/<artifact>/<version>/<artifact>-<version>.pom` |
| SBOM | `<group>/<artifact>/<version>/sbom/<artifact>-<version>.bom.json` |
| VEX | `<group>/<artifact>/<version>/vex/<artifact>-<version>.bom.json` |
| Metadata | `<group>/<artifact>/maven-metadata.xml` |

The group path replaces each `.` with `/`. A signature in the document set adds the SBOM `.asc`. This job's document set has no signature, so that file is omitted. `Deliver` then sets the catalog properties on the JAR and verifies the JAR. `Assemble` does not.

An upload error is logged and the loop continues. The job does not delete partner objects. If the first 20 uploads fail with the same class, `auth` (HTTP 401 or 403), `bucket`, or `url` (no such host, or a dial failure), the job stops. A timeout does not use that stop.

## Resume state

A run with `--apply` and without `--out` records its results in a local JSON state file. A rerun skips the releases that an earlier run delivered and processes only the rest, so the Pulp, checksum, and upload work is not repeated. This is for the local command. The cloud job has no persistent disk and does not use it. A dry run and an `--out` run neither read nor write the state.

- The file is keyed by purl. Each record has `status`, `delivered_at`, `keys`, `error`, and `last_attempt`. The header has the partner, the repository, and the `--dir` and `--corrections` paths of the last run.
- Only `delivered` makes a later run skip the release. A `failed` or `skipped` release is retried on every run, so a corrected or newly dropped file is picked up. The log shows a release that the run skips because it was delivered as `status=already-delivered`.
- A delivered record is written to disk at once, through a temporary file and a rename. `failed` and `skipped` records are written when the run ends, including when it stops on an error.
- `--limit` counts only the releases that the run attempts, after the delivered ones are skipped.
- The run still loads `--dir` and `--corrections` and fetches the full release list from the API. Only the per-release work is skipped.
- `--reprocess-all` processes every release, including delivered ones. The results are merged into the existing file, so a record changes only when its release is processed again. To start from nothing, delete the file.
- A missing file is a fresh start. The first run does not read an earlier log. A corrupt file, a file that cannot be written, or a file that belongs to another partner or repository stops the run at startup, before any network call.
- A `--dir` or `--corrections` path that differs from the last run logs a warning and does not change which releases are skipped.

## Log

Each release writes one Info line through `PartnerLog`. Fields are `partner`, `repository`, `purl`, `gav` for Maven, `status`, `delivered_at` when the status is `delivered`, `error` when the status is `failed` or `skipped`, and `keys` when the partner returns them. `status` is `delivered`, `already-delivered`, `written`, `dry-run`, `skipped`, or `failed`.

## Out of scope

Predisclosure upload, a Python, npm, or Go source, a new uploader, Kafka offset changes, clearing `advisory-created` rows, and replacing an object that conflicts.
