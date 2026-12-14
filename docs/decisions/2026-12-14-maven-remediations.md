# LWLP-7283: Maven remediations for an exact release

The Network API's `GET /api/lightwell/v0.1/remediations` endpoint accepts
`ecosystem=maven`. Omitting the ecosystem still selects Python.

Use the repository configuration UUID, the case-sensitive `groupId:artifactId`,
and the full stored Lightwell version to select one Maven release. For example:

```http
GET /api/lightwell/v0.1/remediations?ecosystem=maven&repository_uuid=11111111-1111-4111-8111-111111111111&package_name=org.example%3Acommons-lib&release_version=1.0.0.rhlw.00002
```

The response retains `data`, `meta`, and `links`. Each release contains
`repository_uuid`, `ecosystem`, `package_name`, `upstream_version`,
`release_version`, and `advisories`. Each advisory contains `advisory_id`,
`upstream` (the recorded CVE and other upstream identifiers), and `summary`.
Maven's `package_name` is the full coordinate. Python still uses PEP 503
normalization.

## Matching and missing data

A release must currently exist in the package mirror in an accessible Lightwell
remediated or predisclosure repository. Existing identity, read permission,
terms, feature entitlement, demo, deleted-repository, and ignored-repository
checks continue to apply. Validated repositories are excluded.

An advisory must belong to the same repository, match the full coordinate, and
explicitly list the full release in `fixed_versions`. An artifact name alone
does not match Maven. Group and artifact case, punctuation, and rebuild suffixes
are preserved. `org.one:lib` and `org.two:lib` identify separate packages.
`resolves_cve_id` and `vulnerable_to_cve_id` on the package-version endpoint use
the same Maven coordinate comparison.

An advisory for rebuild 1 does not establish an association for rebuild 2.
The derived advisory-release index, advisory IDs, and upstream version alone
cannot establish an association. Missing mirror history is not reconstructed
from advisories. An unmatched exact filter returns an empty collection with
HTTP 200. A mirrored release without recorded associations returns
`advisories: []`; this does not establish that the release has no vulnerabilities
or patches. Missing advisory upstream identifiers remain `upstream: []`.
Legacy package versions without an upstream split retain the existing fallback
to the full stored version.

## Filters, pagination, and errors

`repository_uuid`, `package_name`, `upstream_version`, `release_version`,
`cve_id`, and `demo` retain their existing meanings. A CVE filter selects
releases and preserves every advisory associated with each selected release.
It can match any identifier recorded in an advisory's `upstream` array.

Pagination counts releases. Ordering remains lexical by repository UUID,
package name, and full release version. Default and zero limit use 100;
positive limits are capped at 200. Negative limits or offsets, offsets above
2147483647, invalid UUIDs, unsupported ecosystems, and malformed typed filters
return HTTP 400. Query failures return HTTP 500. Existing feature-service error
and missing-entitlement behavior returns an empty collection. Semantic version
sorting remains under LWLP-7003.

## Validation and producer gaps

Database tests cover identical artifact names across groups, case differences,
consecutive rebuilds, multiple advisories and CVEs, missing history, legacy
upstream metadata, exact filters, release pagination, and repository visibility
for Python and Maven. HTTP tests cover Maven filter forwarding and pagination
links alongside the existing Python, access, and error contract. The sqlc store
and Lightwell OpenAPI specification are regenerated from their sources.

Read-only stage and production checks on 14 December 2026 verified three
consecutive Maven rebuilds against the existing package and advisory APIs.
Stage's Pulp-backed file inventory independently confirmed all three releases.
Replaying the captured records through this branch's SQL and DAO passed for
three stage releases/advisories and nine production releases/advisories,
including exact filters, all CVE/GHSA identifiers, pagination, package CVE
query agreement, and no inferred carry-forward or reconstructed history.
Private response captures and the replay harness are retained with the issue
notes rather than in the repository.

Production advisory upstream versions can omit a trailing `.0` present in the
mirrored upstream version. Full `fixed_versions` agree, so exact associations
remain valid. `TestMavenRemediationsConsecutiveRebuilds` covers both upstream
formats and consecutive builds with different recorded CVEs.

Both deployed structured remediation endpoints accepted only Python in the live
checks; repeat the Maven endpoint checks after deployment. Production's contract
does not expose Maven file operations yet, so its independent Pulp inventory
check remains outside this run.

Earlier anonymous 401s and approved-account 500s used incomplete OSV URLs that
omitted `/api/pulp-content/`. Those probes are inconclusive for the published
endpoint. The importer joins the content origin, `ContentPathPrefix`, and the
allowlist `osv_path`. The corrected stage manifest URL is:

```text
https://packages.stage.redhat.com/api/pulp-content/lightwell/osv/java/remediated/PULP_MANIFEST
```

At 14:23–14:24 GMT on 14 December, new read-only requests using the approved
existing stage Pulp account returned HTTP 500 for this manifest and the three
expected advisory filenames under the same prefixed directory. Each response
was 55 bytes with the same SHA-256. The requests used verified TLS, explicit
Basic authentication, rejected redirects, and omitted ambient credentials.
These results establish a failed read with this account at the correct paths;
they do not prove credential acceptance, identify the failing component, or
establish a producer data defect. No production credentials were accessed.

The successful association comparison uses imported producer fields. No raw
manifest or advisory bytes were retrieved, so root `RHLW-*.json` manifest
coverage, manifest checksums/sizes, raw package coordinates, fixed-version
events, CVE/GHSA identifiers, upstream metadata, and real-parser fidelity remain
unverified. The three filenames came from imported advisory IDs; their manifest
membership was not confirmed. Completing those checks requires a successful
read at the exact prefixed URL above. Credential-free diagnostics for the new
requests are retained with the private issue notes separately from the
unchanged incomplete-URL capture; credentials and error bodies were not saved.

No missing association was found in the sampled imported data. Do not infer
cumulative fixes or reconstruct history to fill missing associations.
