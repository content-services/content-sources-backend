# LWLP-7007: Maven file listing and downloads

This increment adds Maven artifact file listing and downloads independently of
the Python remediation-list work. It does not implement Maven remediation
listing or close the full ecosystem-support issue.

## Routes and identity

```http
GET /api/lightwell/v0.1/repositories/{uuid}/java_packages/{group}/{name}/{version}/files
GET /api/lightwell/v0.1/repositories/{uuid}/java_packages/{group}/{name}/{version}/files/{filename}
```

The same operations are available under `/api/content-sources/v1.0` and its
`/api/content-sources/v1` alias. `uuid` is a repository configuration UUID,
`group` is the complete Maven group ID, `name` is the artifact ID, and `version`
is the exact full release, including any Lightwell rebuild suffix. Group and
artifact IDs retain case and punctuation; Python name normalization does not
apply. Encode each path segment once. There is no upstream-version grouping or
latest-build fallback.

All routes use the existing identity, repositories-read RBAC, terms, and
entitlement checks. Before privileged Pulp access, resolve the visible
repository, check Lightwell origin and Maven content type, and read the
repository owner's domain mapping. Maven's content type is `maven`; existing
distribution base paths use `java/validated` and `java/remediated`. The caller's
org and a published URL do not supply the privileged content target.

## Inventory and response

Resolve the authorized distribution's repository version once, then query actual
MavenArtifact content by exact group ID, artifact ID, full version, and repository
version. Fetch and validate all upstream pages before deduplicating, sorting,
and applying public pagination. Do not synthesize JAR/POM/classifier filenames
from a package-detail response. Unknown filenames remain available. Conflicting
content identities or filenames and incomplete inventories fail the request.
The distinct file count must match Pulp's advertised count, so overlapping pages
cannot silently omit files. Metadata queries enforce the same check per batch
and use a primary-key tie-breaker for stable ordering when creation times match.

Distributions must expose `repository_version` or `repository`. Legacy mappings
that expose only a publication fail safely; the inventory does not guess a
repository by distribution name. Confirm the target mapping before rollout.

The response uses `data`, `meta`, and `links`. Each item contains:

- `filename`: the actual inventory filename, case-sensitive.
- `category`: `package` for known package extensions, otherwise `unknown`.
- `packagetype`: the recognized extension (`jar`, `pom`, `war`, `ear`, `aar`,
  `zip`, or `tar.gz`), inferred from the filename, otherwise `null`.
- `size`: bytes, or `null` when unknown; zero means a known empty file.
- `sha256`: a lowercase SHA-256 digest, or `null` when unknown.

Maven artifact records do not carry size/checksum fields in the pinned client.
Enrich known artifact references through batched, domain- and repository-scoped
core artifact queries. Never follow inventory hrefs as request URLs. A missing
local artifact keeps size/checksum unknown; a failed metadata request fails the
whole inventory. Internal content paths, hrefs, and storage locations are not
returned to callers.

The public pagination contract follows Python file listing: filename ascending
by default, `sort_by=filename:desc` for descending; default/zero limit 100,
positive limit capped at 200, negative limit unlimited, negative offset selects
from the beginning. Count describes the complete inventory. Pagination links
retain the incoming API prefix and encoded coordinates.

## Download behavior and errors

Select the exact filename from a fresh, complete authorized inventory, regardless
of listing query parameters. Build its relative content path from the matched
Maven group/artifact/full version and discovered filename, then use the configured
content origin and Lightwell service credentials. Client identity, cookies,
conditional headers, and Range are not forwarded. Redirects are not followed.

Downloads reuse Python's bounded streaming implementation: attachment headers,
`private, no-store`, `nosniff`, verified known lengths, cancellation and body idle
timeouts, and a configured byte limit for unknown lengths. Interrupted transfers
abort the stream without appending JSON. Clients must check read completion and
verify the listing SHA-256 when available. Range/resume and conditional downloads
are not supported. Inventory and content requests do not provide an atomic
snapshot of a mutable distribution.

Invalid coordinates or filenames return `400`. Hidden/non-Lightwell repositories,
absent exact releases, and missing filenames return `404`. Wrong repository
content type returns `400`. Mapping, malformed inventory, metadata, and upstream
failures return sanitized `500` responses. Existing identity/RBAC/terms errors
retain their normal behavior. Failed upstream pages never become partial success.

## Remaining work and verification

Repository metadata (`maven-metadata.xml`) and separately stored SBOM, OSV, VEX,
provenance, signature, and checksum sidecar sources are outside this increment.
No files are inferred from naming conventions for those sources. Actual unknown
artifact rows remain in the inventory. Confirm producer associations and naming
(including `*.bom.json` versus the historical `*.cyclonedx.json` proposal) before
extending artifact coverage.

Fixture tests cover exact GAV matching and rebuild rejection, upstream paging
and conflicts, nullable metadata, public pagination, owner-domain mapping,
access failures, all three API prefixes, HTTP/1 and HTTP/2 downloads, binary
integrity, and interrupted streams. Before rollout, verify the inventory and
download path against a real producer release in a target environment, including
a POM, JAR, classifier, and two consecutive rebuilds. The fixtures do not establish
target-environment parity.

A read-only local Pulp check also resolved `java/remediated`, selected one of its
five Maven packages, and retrieved the exact-release file inventory with core
artifact metadata. Core artifact queries use supported `pulp_created,pk` ordering;
the local server rejects `pulp_href` ordering. Live content download remains
unverified because the configured content hostname was not confirmed as local.

Maven remediation listing follows after the Python remediation contract settles.
It must preserve `groupId:artifactId`, match exact release versions, and replace
Python-only normalization in the remediation query.
