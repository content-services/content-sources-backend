# Sonatype local drop

Date: 2026-12-17
Status: Current command behavior. The shared runner is `docs/superpowers/specs/2026-12-14-partner-bridge-backfill.md` (revised 2026-12-21).

This file describes `cmd/sonatype-backfill` for one Sonatype Java remediated run. Where this file sends a local release that is absent from the Pulp list, the shared runner does not. The shared runner's document precedence is the one to extend.

## Intent

Send every Java remediated release in Pulp to Sonatype. Run the tool locally. Fetch the JAR, the POM, and the optional classifier JARs from Pulp. Fetch the SBOM and the VEX from Pulp. When `--dir` has a local SBOM and a local VEX for the same release, use those files instead. Do not upload signatures.

## Payload

Each release produces three objects. The bucket layout comes from the SBOM through the existing `parseBOMCoordinates` and `bundleBasePath`.

| Object | Key | Source |
| --- | --- | --- |
| Flat zip | `packages/maven/<group>/<name>/<version>/<name>-<version>.zip` | Pulp |
| VEX | `vex/<filename>` | Local file when the release matches, otherwise Pulp |
| SBOM | `packages/maven/<group>/<name>/<version>/<name>-<version>.bom.json` | Local file when the release matches, otherwise Pulp |

The SBOM is uploaded last.

The zip is flat. Build it with the existing `buildBundleZip`. Entries, in this order:

| Entry | Required | Source |
| --- | --- | --- |
| `<artifact>-<version>.jar` | yes | `FetchJAR` |
| `<artifact>-<version>.pom` | yes | `FetchPOM` |
| `<artifact>-<version>-sources.jar` | no | `FetchClassifier` `sources`. Skip when Pulp returns 404 |
| `<artifact>-<version>-javadoc.jar` | no | `FetchClassifier` `javadoc`. Skip when Pulp returns 404 |

The POM is required. It is not a binary, and the existing Sonatype zip includes it. No other files go in the zip. Do not upload a `.asc` signature. Do not fetch OSV. A Pulp SBOM read returns the `.bom.json` only.

The release list is the primary JARs in `PULP_MANIFEST` at the artifact base. A primary JAR path is `<group>/<artifact>/<version>/<artifact>-<version>.jar`. `--dir` contains `backfill-actions.json`. Each build in that file is one local SBOM and one local VEX, keyed by the module purl. The local VEX object name is the local filename. A Pulp VEX keeps the name from `sonatypeVEXName`.

The SBOM must describe the same group, artifact, and version as the release. Use the existing `validateCoordinates`. Upload the VEX with the existing `UploadRootFile` under `vex/`.

## Module

Add `cmd/sonatype-backfill`. It is a one-off local command.

```sh
go run ./cmd/sonatype-backfill --dir ./drops
```

`--apply` uploads. Without `--apply` the command logs the object keys and does not open S3.

`--dir` is the local drop. It contains `backfill-actions.json` plus the SBOM and VEX files named there. Coordinates for a local file come from that SBOM. They must match the Pulp release. A mismatch is not uploaded.

The upload helper lives in `pkg/jfrog_bridge` so it can call the existing unexported helpers: `FetchJAR`, `FetchPOM`, `FetchClassifier`, `buildBundleZip`, `parseBOMCoordinates`, `bundleBasePath`, `newS3Uploader`, and `UploadFile`. The command does not grow a second zip builder or a second S3 client.

The artifact base is `https://packages.redhat.com/lightwell/java/remediated`. The VEX base is `https://packages.redhat.com/lightwell/vex/java/remediated`. The command sets both. Values in `sonatype_bridge.registry_url`, `registry_osv_url`, and `registry_vex_url` are not used.

Registry reads use `clients.lightwell` basic auth. `--apply` reads `sonatype_bridge.s3`. The command prints `set` or `unset` for the registry password and the S3 secret. It never prints the values.

| Key | Required |
| --- | --- |
| `clients.lightwell.username` | yes |
| `clients.lightwell.password` | yes |
| `sonatype_bridge.s3.name` | yes, when `--apply` |
| `sonatype_bridge.s3.region` | yes, when `--apply` |
| `sonatype_bridge.s3.access_key` | yes, when `--apply` |
| `sonatype_bridge.s3.secret_key` | yes, when `--apply` |
| `sonatype_bridge.s3.url` | empty for AWS. Set for another endpoint |
| `sonatype_bridge.use_path_style` | `true` for a path-style endpoint. `false` for AWS |

Viper accepts the same names as environment variables, with `_` in place of `.`. Example: `CLIENTS_LIGHTWELL_USERNAME`, `SONATYPE_BRIDGE_S3_SECRET_KEY`.

Refuse a path or URL that contains `predisclosure`, `-demo`, `/demo`, or `demo=true`.

## Log

After each release, write one Info line with the existing `partnerLog("sonatype")`. Fields: `gav`, `status` (`delivered` or `failed`), `delivered_at` when delivered, and `error` when failed. A failed release does not stop the rest of the directory.

## Tests

- The zip contains the JAR and the POM, and contains a classifier only when the fetch returns bytes.
- A local SBOM whose coordinates do not match the release is not uploaded.
- The uploaded keys are the zip, `vex/<filename>`, and the SBOM. No key ends in `.asc`.
- A local SBOM and VEX replace the Pulp documents for the same release.
- Without `--apply`, S3 is not called.
