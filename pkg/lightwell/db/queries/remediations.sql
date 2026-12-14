-- name: ListLightwellRemediations :many
WITH mirrored AS (
    SELECT
        rc.uuid AS repository_uuid,
        r.content_type AS ecosystem,
        CASE WHEN r.content_type = 'maven' THEN p.package_group || ':' || p.name
            WHEN r.content_type = 'npm' THEN
                CASE WHEN p.package_group IN ('', '-') THEN p.name ELSE p.package_group || '/' || p.name END
            ELSE lightwell_normalize_python_name(p.name)
        END AS package_name,
        COALESCE(MAX(NULLIF(pv.upstream_version, '')), pv.version)::text AS upstream_version,
        pv.version AS release_version
    FROM lightwell_package_versions pv
    JOIN lightwell_packages p ON p.uuid = pv.lightwell_package_uuid
        AND p.repository_configuration_uuid = pv.repository_configuration_uuid
    JOIN repository_configurations rc ON rc.uuid = pv.repository_configuration_uuid
    JOIN repositories r ON r.uuid = rc.repository_uuid
    WHERE rc.deleted_at IS NULL
        AND r.origin = 'lightwell'
        AND r.content_type = sqlc.arg(ecosystem)::text
        AND lower(r.security_level) IN ('remediated', 'predisclosure')
        -- allowed_security_levels is NULL when the caller is not restricted by Lightwell permissions
        AND (sqlc.narg(allowed_security_levels)::text[] IS NULL OR lower(r.security_level) = ANY(sqlc.narg(allowed_security_levels)::text[]))
        AND NOT (rc.name = ANY(sqlc.arg(ignored_names)::text[]))
        AND ((rc.org_id = sqlc.arg(demo_org)::text) = sqlc.arg(is_demo)::bool)
        AND EXISTS (
            SELECT 1
            FROM unnest(string_to_array(rc.feature_name, ',')) AS t(token)
            WHERE btrim(t.token) = ANY(sqlc.arg(entitled_features)::text[])
        )
        AND (sqlc.narg(repository_uuid)::uuid IS NULL OR rc.uuid = sqlc.narg(repository_uuid)::uuid)
        AND (sqlc.narg(package_name)::text IS NULL
            OR CASE WHEN r.content_type = 'maven'
                THEN p.package_group || ':' || p.name = sqlc.narg(package_name)::text
                WHEN r.content_type = 'npm' THEN
                    CASE WHEN p.package_group IN ('', '-') THEN p.name ELSE p.package_group || '/' || p.name END = sqlc.narg(package_name)::text
                ELSE lightwell_normalize_python_name(p.name) = lightwell_normalize_python_name(sqlc.narg(package_name)::text)
            END)
        AND (sqlc.narg(release_version)::text IS NULL OR pv.version = sqlc.narg(release_version)::text)
        -- Filter stored upstream values before equivalent package names are grouped,
        -- so conflicting metadata cannot hide a release from an exact filter.
        AND (sqlc.narg(upstream_version)::text IS NULL
            OR COALESCE(NULLIF(pv.upstream_version, ''), pv.version) = sqlc.narg(upstream_version)::text)
    GROUP BY rc.uuid, r.content_type,
        CASE WHEN r.content_type = 'maven' THEN p.package_group || ':' || p.name
            WHEN r.content_type = 'npm' THEN
                CASE WHEN p.package_group IN ('', '-') THEN p.name ELSE p.package_group || '/' || p.name END
            ELSE lightwell_normalize_python_name(p.name)
        END, pv.version
), filtered AS (
    SELECT * FROM mirrored rel
    WHERE sqlc.narg(cve_id)::text IS NULL OR EXISTS (
        SELECT 1 FROM lightwell_advisories la
        WHERE la.repository_configuration_uuid = rel.repository_uuid
            AND CASE WHEN rel.ecosystem = 'python' THEN lightwell_normalize_python_name(la.package_name)
                ELSE la.package_name
            END = rel.package_name
            AND rel.release_version = ANY(la.fixed_versions)
            AND sqlc.narg(cve_id)::text = ANY(la.upstream)
    )
), page AS (
    SELECT * FROM filtered
    ORDER BY repository_uuid, package_name, release_version, upstream_version
    LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset)
)
SELECT
    totals.total_count,
    COALESCE(page.repository_uuid::text, '')::text AS repository_uuid,
    COALESCE(page.ecosystem, '')::text AS ecosystem,
    COALESCE(page.package_name, '')::text AS package_name,
    COALESCE(page.upstream_version, '')::text AS upstream_version,
    COALESCE(page.release_version, '')::text AS release_version,
    COALESCE((
        SELECT jsonb_agg(jsonb_build_object(
            'advisory_id', la.advisory_id,
            'upstream', COALESCE(la.upstream, '{}'::text[]),
            'summary', la.summary
        ) ORDER BY la.advisory_id, la.uuid)
        FROM lightwell_advisories la
        WHERE la.repository_configuration_uuid = page.repository_uuid
            AND CASE WHEN page.ecosystem = 'python' THEN lightwell_normalize_python_name(la.package_name)
                ELSE la.package_name
            END = page.package_name
            -- fixed_versions records exact associations. The derived release index can
            -- also contain advisory IDs and collapses distinct versions with equal ranks.
            AND page.release_version = ANY(la.fixed_versions)
    ), '[]'::jsonb)::jsonb AS advisories
FROM (SELECT COUNT(*) AS total_count FROM filtered) totals
-- Preserve the count even when the requested offset is past the last release.
LEFT JOIN page ON true
ORDER BY page.repository_uuid, page.package_name, page.release_version, page.upstream_version;
