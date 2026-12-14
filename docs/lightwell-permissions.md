# Lightwell permissions (LWLP-6988)

## Goal

Every Lightwell route keeps accepting the old `content-sources:repositories:read` permission. It now
also accepts five new Lightwell permissions. Once everyone is on the new permissions, the old one can
be removed.

| Permission | What it grants |
|---|---|
| `lightwell:packages.rebuilds:read` | `validated` repos |
| `lightwell:packages.backports:read` | `remediated` repos |
| `lightwell:packages.novel:read` | `predisclosure` repos |
| `lightwell:submission:read` | Clearinghouse reads and Beacon |
| `lightwell:submission:upload` | Clearinghouse writes |

Lens (coverage reports) needs both rebuilds and backports.

## Where the new permissions apply

- **Kessel only.** On the RBAC v1 backend, behaviour is unchanged: only the old permission works.
- **Behind a feature flag.** `features.lightwell_rbac` (accounts, users, organizations) controls it.
  With the flag off, Kessel also checks only the old permission.

## What happens on a request

See `pkg/middleware/rbac.go`.

1. **Exemption check.** If the route has an exemption that matches the caller (see
   [Exemptions](#exemptions)), the request skips permission checks entirely.
2. **Old permission first.** On the Kessel path with the flag on, `ResolveLightwellAccess`
   (`pkg/rbac/kessel.go`) checks the old permission. If the caller has it, they get full access,
   with no extra Kessel calls.
3. **Otherwise, one bulk check.** It makes a single `CheckBulk` call for all five Kessel relations.
   A relation name is the permission with `:` and `.` replaced by `_`, e.g.
   `lightwell_packages_rebuilds_read`.
4. **Build the caller's access.** The result becomes a `LightwellAccess`: whether the caller has the
   old permission, which security levels they may see, and flags for Lens, submission read and
   submission upload.
5. **Apply the route's rule.** The rule decides allow or 401. The access is then stored in the
   request context for the data layer.

## Rules per route

Each route registers a rule. Rules are keyed by namespace (`lightwell` vs `content-sources`),
because both APIs have a `GET /repositories` route at the same path.

| Rule | Routes |
|---|---|
| `LightwellPackagesAny` | Repos, packages, package versions, advisories, remediations, and repo-scoped package routes, under both prefixes |
| `LightwellAny` | Terms, `/features/` |
| `LightwellLens` | Coverage reports |
| `LightwellSubmissionRead` | Clearinghouse reads, Beacon |
| `LightwellSubmissionUpload` | Clearinghouse writes |

Routes with no rule, such as the generic content-sources `/repositories/`, templates and snapshots,
still accept only the old permission.

## Filtering by security level

Passing the route check doesn't mean seeing every repo. The data layer reads
`rbac.LightwellSecurityLevelFilter(ctx)`:

- `nil` means no restriction (old permission, or the flag off).
- A list of levels restricts results to those levels.

The filter applies to `RepositoryConfig.List` and to the SQL queries for packages, package
versions, advisories and remediations. A repo above the caller's levels behaves as if it doesn't
exist: lookups return 404 and lists leave it out.

## Exemptions

Exemptions are registered in `rbac.ServiceExemptions`. They apply on every backend, whether the
flag is on or off.

- **Clearinghouse `process` is always exempt.** STAMS uses it, and its handler already enforces the
  CID→username mapping.
- **Clearinghouse reads and Beacon routes are exempt for users in the CID mapping.** Users outside
  the mapping still need `submission:read`. Beacon's own middleware already rejects unmapped users,
  so in practice Beacon needs no permission at all.

## Rollout

- **Config and deployment.** `FEATURES_LIGHTWELL_RBAC_*` parameters are added, and the mock Kessel
  server takes `mocks.kessel.user_permissions` for local testing. See
  [lightwell-permissions-testing.md](lightwell-permissions-testing.md).
- **Before turning the flag on in stage:** confirm the real Kessel relation names with the Kessel
  schema owners, and check what Kessel does while those relations don't exist yet.
