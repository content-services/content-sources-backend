# LWLP-7285: npm remediations for an exact release

`GET /api/lightwell/v0.1/remediations` accepts `ecosystem=npm`, independently
of the npm file listing/download work in LWLP-7284. Omitting `ecosystem` still
selects Python; Maven retains its existing behavior.

Select a release with its repository configuration UUID, full npm name and
literal stored release version. This synthetic example encodes `@example/lib`
and the `+` in `1.0.0+rhlw.2`:

```http
GET /api/lightwell/v0.1/remediations?ecosystem=npm&repository_uuid=11111111-1111-4111-8111-111111111111&package_name=%40example%2Flib&release_version=1.0.0%2Brhlw.2
```

For unscoped packages use `package_name=lib`. The `-` sentinel used in
`javascript_packages/-/lib` routes is not part of a remediation package name.
Stored empty or `-` groups both identify unscoped packages. Scoped packages
retain their `@scope/name` identity. Matching preserves case and punctuation;
Python name normalization does not apply. Query values are URL-decoded once.

The response retains `data`, `meta` and `links`. Each release contains
`repository_uuid`, `ecosystem`, `package_name`, `upstream_version`,
`release_version` and `advisories`. Each advisory contains `advisory_id`,
`upstream` (recorded CVE and other identifiers) and `summary`.

## Matching and existing behavior

Start with currently mirrored releases in accessible Lightwell remediated or
predisclosure repositories. Existing identity, read permission, terms,
entitlement, demo, deleted-repository and ignored-repository checks apply.
Validated repositories are excluded.

An advisory must belong to the same repository, match the full package name
and explicitly include the full release in `fixed_versions`. The existing
package-version `resolves_cve_id` and `vulnerable_to_cve_id` filters now use the
same npm identity comparison. Their existing vulnerability semantics are
unchanged; these filters do not establish a complete vulnerability inventory.

Rebuild ranks, advisory IDs and upstream versions cannot establish an exact
association. Fixes do not carry into later builds without an explicit record.
Missing mirror history is not reconstructed from advisories. An unmatched
filter returns HTTP 200 with an empty collection. A mirrored release with no
recorded associations returns `advisories: []`, which does not establish that
it has no vulnerabilities or patches. Missing advisory identifiers return
`upstream: []`. Legacy upstream metadata falls back to the stored release.

The existing repository, package, upstream version, full release, CVE and demo
filters apply. A CVE filter selects releases and retains all associated
advisories. Counts and pagination apply to releases, ordered lexically by
repository UUID, full package name and release. Default/zero limit is 100;
positive limits are capped at 200. Negative pagination, offsets above
2147483647, invalid UUIDs, unsupported ecosystems and malformed typed filters
return HTTP 400. Query failures return HTTP 500. Missing entitlement or a
feature-service error retains the existing empty-collection response.

## Validation and producer gaps

Rollback database tests cover scope/name collisions, case and punctuation,
both unscoped storage conventions, full rebuild identity, literal plus and
hyphen suffixes, multiple advisories/CVEs, repository isolation, missing history,
legacy upstream metadata, CVE query agreement, filtering and pagination.
Repository visibility and ignored-repository tests include all three ecosystems.
HTTP tests cover encoded scoped names, literal plus suffixes, pagination links,
access failures, empty results and DAO errors. A synthetic OSV parser regression
checks full scoped names, consecutive fixed releases and multiple CVE aliases.
The sqlc store and Lightwell OpenAPI specification are generated from source.

These fixtures establish implementation behavior, not producer format
verification. Existing local npm file validation used synthetic Pulp content;
it did not validate real producer OSV records. No real npm producer advisory
sample was available in this work. Before closing producer validation, compare
real scoped and unscoped package records and consecutive builds against raw
OSV `package.name`, `fixed` events and CVE identifiers, then verify the deployed
remediation endpoint. Any missing or differently encoded producer association
must be recorded rather than inferred. No deployment is part of this change.
