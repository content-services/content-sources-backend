# Design: Lightwell package import for unversioned Maven repositories

Date: 2026-12-11
Status: Proposed (awaiting approval)
File under change: `pkg/external_repos/commands/import_lightwell_packages.go` (+ one pulp_client helper)

## Intent & why

A new `pulp_maven` release lets a Maven repository be created with
`versioned=False`. These repositories store content directly and serve
their current state dynamically; they have **no repository versions**
(`latest_version_href` is null, `versions/` is empty). Lightwell is
beginning to use unversioned Maven landing repositories.

The package importer (`import_lightwell_packages.go`) decides whether to
re-import a repo by diffing the repo's **latest version href** against the
stored `LastImportRepositoryVersion`. An unversioned repo has no version
href, so today:

- First run: stored value is `""`, current href is `""` →
  `shouldImport` sees them equal → the repo is **never imported**.
- Even if forced once, it then stores `""` and never re-imports.

So unversioned Maven repos are effectively invisible to the importer. We
need change-detection that does not depend on a repository version.

Note: the *fetch* path already works unversioned — `ListMavenFlatPackages`
and `GetMavenRepositoryMetrics` are repo-scoped and ignore the version
href. Only change-detection and the stored "last imported" stamp are
broken.

## Goals

- Unversioned Maven repos are imported on first sight and re-imported
  whenever their packages change (added or removed), at GAV granularity.
- Unchanged unversioned repos are skipped cheaply (no full catalog fetch),
  preserving the existing optimization.
- Versioned repos (Maven, Python, npm) behave exactly as they do today.

## Non-goals

- Unversioned **Python** or **npm** support. (Scope decision: Maven only.)
  Python's fetch *and* incremental both require a version href; that is a
  separate, larger change.
- Bumping `zest`. The pinned `zest` (`v2026.11.1795787774`) does not yet
  expose the `versioned` field, and a bump is a large regenerated diff.

## Anti-goals (what would make this a failure even if it "works")

- Silently skipping an unversioned repo (the current behavior) or
  silently importing it every run regardless of change.
- Breaking the versioned-repo path, the Python incremental path, or the
  force-once (`lightwell_package_import_force_at`) semantics.
- A change token that misses an add+remove **swap** that leaves the
  package count unchanged.

## Constraints

- Detection must work without the `versioned` field: a versioned Maven
  repo always has a non-empty `latest_version_href` (version 0 minimum);
  an unversioned one has it empty. So **empty `latest_version_href` ⟺
  unversioned**.
- `last_import_repository_version` is a plain nullable string column and
  its setter writes any string — so it can hold a synthetic token.
- The cheap pre-check must not fetch the full flat catalog (that is the
  work we are trying to avoid when nothing changed).

## Approaches considered

1. **Unified "repo state token" (chosen).** One helper returns the
   comparable/storable token for any repo: versioned → `latest_version_href`
   (unchanged); unversioned Maven → `unversioned|<build_count>|<newest_last_updated>`.
   `importRepo` compares and stores that token; `shouldImport` stays a
   string compare; the fetch/force/counts logic is untouched. Smallest
   conceptual change, faithful to the existing "store one opaque string
   and compare" design.
2. **Split `importVersionedRepo` / `importUnversionedRepo`.** Explicit but
   duplicates the counts/stamp/skip/force plumbing. Rejected: more surface,
   more drift risk.
3. **Minimal patch with guards on the Python-incremental path.** Smallest
   diff but overloads the "version" concept the most and is easiest to
   misread later. Rejected.

**Chosen: Approach 1.**

## Change token (decided)

For an unversioned Maven repo the token is:

```
unversioned|<build_count>|<newest_last_updated RFC3339Nano, or empty>
```

- `build_count` from `GetMavenRepositoryMetrics(repoHref)` (distinct full
  GAV) — catches **removals** (count drops).
- `newest_last_updated` from the repo-scoped `packages/` endpoint,
  `ordering=-last_updated`, `limit=1` — catches **additions** and
  **add/remove swaps** (any add becomes the newest membership time).
- Empty repo → `unversioned|0|` (stable). First run differs from stored
  `""`, imports (syncs zero packages), then stamps the token; subsequent
  unchanged runs skip.

Why both fields: count alone misses swaps; newest timestamp alone misses
removal of a non-newest package. Together they cover add, remove, and swap
at GAV granularity. Known accepted limitation: a remove-then-re-add of an
identical package reads as "changed" (membership time moved) — acceptable
for a lightweight poll.

## What is decided about the how

- **Detection:** in `importRepo`, after resolving `repoHref`, read the
  latest version href. Non-empty → versioned path (today's logic,
  unchanged). Empty → unversioned path.
- **Unversioned, non-Maven:** log a warning ("unversioned <type> repo not
  supported, skipping") and return without stamping. Still runs
  `saveStoredContentCounts` so counts stay current. Not an error (one
  repo should not fail the whole run).
- **Unversioned Maven:** build the token, run `shouldImport(token, last,
  forced)`. On import, fetch via the existing `ListMavenFlatPackages`
  path and `SyncPackagesForRepository`, then `saveStoredContentCounts`,
  then stamp the token via `InternalOnly_UpdateLastImportRepositoryVersion`.
  `force` and `forceRequest` semantics are unchanged.
- **New pulp_client helper:** a focused method returning the newest Maven
  package membership time for a repo (e.g. `GetMavenNewestPackageLastUpdated(ctx, repoHref) (time.Time, bool, error)`),
  implemented with `RepositoriesMavenMavenPackages` + `Ordering(["-last_updated"])`
  + `Limit(1)`; returns `(zero, false, nil)` for an empty repo. Added to
  the `PulpClient` interface and the generated mock.
- **Token threading:** the version href is still read for the fetch path
  where ecosystems need it (Python). For unversioned Maven the fetch
  ignores it, so a placeholder/empty version href is passed through
  safely; the token — not the href — drives `shouldImport` and storage.

## Left to the builder

- Exact token format string and the helper's name/signature (sketched
  above; builder may refine for clarity/testing).
- Where detection branches inside `importRepo` vs a small extracted
  function (`currentRepoStateToken(...)`), keeping `importRepo` readable.
- Test coverage mirroring existing `import_lightwell_packages` tests and
  the pulp_client mock: first import, no-change skip, add, remove, swap,
  empty repo, forced import, and the unversioned-non-Maven warn-and-skip.
- Regenerating the pulp_client mock for the new interface method per repo
  conventions (mockery).
