-- name: ListLightwellPackages :many
SELECT
    p.uuid,
    p.repository_configuration_uuid,
    rc.name AS repository_name,
    r.content_type AS ecosystem,
    p.name,
    p.package_group,
    array_agg(pv.version ORDER BY pv.version) AS versions,
    array_agg(pv.release ORDER BY pv.version) AS releases,
    array_agg(pv.published_at ORDER BY pv.version) AS published_ats,
    array_agg(pv.upstream_version ORDER BY pv.version) AS upstream_versions,
    MAX(pv.published_at) AS last_publication,
    COUNT(*) OVER() AS total_count
FROM lightwell_packages p
JOIN repository_configurations rc ON rc.uuid = p.repository_configuration_uuid
JOIN repositories r ON r.uuid = rc.repository_uuid
LEFT JOIN lightwell_package_versions pv ON pv.lightwell_package_uuid = p.uuid
WHERE r.origin = 'lightwell'
    AND (sqlc.narg(ecosystem)::text IS NULL OR r.content_type = sqlc.narg(ecosystem)::text)
    AND (sqlc.narg(name)::text IS NULL OR p.name ILIKE '%' || sqlc.narg(name)::text || '%')
    AND (
        sqlc.narg(search)::text IS NULL
        OR p.name ILIKE '%' || sqlc.narg(search)::text || '%'
        OR p.package_group ILIKE '%' || sqlc.narg(search)::text || '%'
    )
    AND (sqlc.narg(repository)::text IS NULL OR lower(rc.name) = lower(sqlc.narg(repository)::text))
    AND (sqlc.narg(security_level)::text IS NULL OR lower(r.security_level) = lower(sqlc.narg(security_level)::text))
    -- allowed_security_levels is NULL when the caller is not restricted by Lightwell permissions
    AND (sqlc.narg(allowed_security_levels)::text[] IS NULL OR lower(r.security_level) = ANY(sqlc.narg(allowed_security_levels)::text[]))
    AND ((rc.org_id = sqlc.arg(demo_org)::text) = sqlc.arg(is_demo)::bool)
    AND (
        sqlc.narg(entitled_features)::text[] IS NULL
        OR EXISTS (
            SELECT 1
            FROM unnest(string_to_array(rc.feature_name, ',')) AS t(token)
            WHERE btrim(t.token) = ANY(sqlc.narg(entitled_features)::text[])
        )
    )
GROUP BY p.uuid, p.repository_configuration_uuid, rc.name, r.content_type, p.name, p.package_group
ORDER BY
    CASE WHEN sqlc.arg(sort_column)::text = 'group_name' AND sqlc.arg(sort_direction)::text = 'asc' THEN p.package_group END ASC,
    CASE WHEN sqlc.arg(sort_column)::text = 'group_name' AND sqlc.arg(sort_direction)::text = 'asc' THEN p.name END ASC,
    CASE WHEN sqlc.arg(sort_column)::text = 'group_name' AND sqlc.arg(sort_direction)::text = 'desc' THEN p.package_group END DESC,
    CASE WHEN sqlc.arg(sort_column)::text = 'group_name' AND sqlc.arg(sort_direction)::text = 'desc' THEN p.name END DESC,
    CASE WHEN sqlc.arg(sort_column)::text = 'name' AND sqlc.arg(sort_direction)::text = 'asc' THEN p.name END ASC,
    CASE WHEN sqlc.arg(sort_column)::text = 'name' AND sqlc.arg(sort_direction)::text = 'desc' THEN p.name END DESC,
    CASE WHEN sqlc.arg(sort_column)::text = 'last_publication' AND sqlc.arg(sort_direction)::text = 'asc' THEN MAX(pv.published_at) END ASC,
    CASE WHEN sqlc.arg(sort_column)::text = 'last_publication' AND sqlc.arg(sort_direction)::text = 'desc' THEN MAX(pv.published_at) END DESC,
    p.package_group, p.name
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: ListLightwellPackageVersions :many
SELECT
    pv.uuid,
    pv.repository_configuration_uuid,
    rc.name AS repository_name,
    r.content_type AS ecosystem,
    p.name,
    p.package_group,
    pv.version,
    pv.release,
    pv.published_at,
    pv.upstream_version,
    pv.purl,
    COUNT(*) OVER() AS total_count
FROM lightwell_package_versions pv
JOIN lightwell_packages p ON p.uuid = pv.lightwell_package_uuid
JOIN repository_configurations rc ON rc.uuid = pv.repository_configuration_uuid
JOIN repositories r ON r.uuid = rc.repository_uuid
WHERE r.origin = 'lightwell'
    AND (sqlc.narg(ecosystem)::text IS NULL OR r.content_type = sqlc.narg(ecosystem)::text)
    AND (sqlc.narg(name)::text IS NULL OR p.name ILIKE '%' || sqlc.narg(name)::text || '%')
    AND (sqlc.narg(repository)::text IS NULL OR lower(rc.name) = lower(sqlc.narg(repository)::text))
    AND (sqlc.narg(security_level)::text IS NULL OR lower(r.security_level) = lower(sqlc.narg(security_level)::text))
    -- allowed_security_levels is NULL when the caller is not restricted by Lightwell permissions
    AND (sqlc.narg(allowed_security_levels)::text[] IS NULL OR lower(r.security_level) = ANY(sqlc.narg(allowed_security_levels)::text[]))
    AND ((rc.org_id = sqlc.arg(demo_org)::text) = sqlc.arg(is_demo)::bool)
    AND (
        sqlc.narg(entitled_features)::text[] IS NULL
        OR EXISTS (
            SELECT 1
            FROM unnest(string_to_array(rc.feature_name, ',')) AS t(token)
            WHERE btrim(t.token) = ANY(sqlc.narg(entitled_features)::text[])
        )
    )
    AND (
        -- Match an element of upstream. If this lookup gets slow, add a GIN index on lightwell_advisories.upstream.
        sqlc.narg(resolves_cve_id)::text IS NULL
        OR EXISTS (
            SELECT 1 FROM lightwell_advisories la
            WHERE la.repository_configuration_uuid = rc.uuid
                AND CASE WHEN r.content_type = 'python'
                    THEN lightwell_normalize_python_name(la.package_name)
                        = lightwell_normalize_python_name(p.name)
                    WHEN r.content_type = 'maven' THEN la.package_name = p.package_group || ':' || p.name
                    WHEN r.content_type = 'npm' THEN la.package_name =
                        CASE WHEN p.package_group IN ('', '-') THEN p.name ELSE p.package_group || '/' || p.name END
                    ELSE la.package_name = p.name
                END
                AND sqlc.narg(resolves_cve_id)::text = ANY(la.upstream)
                AND pv.version = ANY(la.fixed_versions)
        )
    )
    AND (
        -- Match an element of upstream. If this lookup gets slow, add a GIN index on lightwell_advisories.upstream.
        sqlc.narg(vulnerable_to_cve_id)::text IS NULL
        OR (
            EXISTS (
                SELECT 1 FROM lightwell_advisories la
                WHERE la.repository_configuration_uuid = rc.uuid
                    AND CASE WHEN r.content_type = 'python'
                        THEN lightwell_normalize_python_name(la.package_name)
                            = lightwell_normalize_python_name(p.name)
                        WHEN r.content_type = 'maven' THEN la.package_name = p.package_group || ':' || p.name
                        WHEN r.content_type = 'npm' THEN la.package_name =
                            CASE WHEN p.package_group IN ('', '-') THEN p.name ELSE p.package_group || '/' || p.name END
                        ELSE la.package_name = p.name
                    END
                    AND sqlc.narg(vulnerable_to_cve_id)::text = ANY(la.upstream)
            )
            AND NOT EXISTS (
                SELECT 1 FROM lightwell_advisories la
                WHERE la.repository_configuration_uuid = rc.uuid
                    AND CASE WHEN r.content_type = 'python'
                        THEN lightwell_normalize_python_name(la.package_name)
                            = lightwell_normalize_python_name(p.name)
                        WHEN r.content_type = 'maven' THEN la.package_name = p.package_group || ':' || p.name
                        WHEN r.content_type = 'npm' THEN la.package_name =
                            CASE WHEN p.package_group IN ('', '-') THEN p.name ELSE p.package_group || '/' || p.name END
                        ELSE la.package_name = p.name
                    END
                    AND sqlc.narg(vulnerable_to_cve_id)::text = ANY(la.upstream)
                    AND pv.version = ANY(la.fixed_versions)
            )
        )
    )
ORDER BY p.package_group, p.name, pv.version
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: ListLensCatalog :many
SELECT
    r.content_type AS ecosystem,
    p.package_group,
    p.name,
    pv.version,
    pv.upstream_version,
    pv.published_at
FROM lightwell_package_versions pv
JOIN lightwell_packages p ON p.uuid = pv.lightwell_package_uuid
JOIN repository_configurations rc ON rc.uuid = pv.repository_configuration_uuid
JOIN repositories r ON r.uuid = rc.repository_uuid
WHERE rc.org_id = sqlc.arg(org_id)::text
    AND r.origin = 'lightwell'
    AND NOT (rc.name = ANY(sqlc.arg(ignored_names)::text[]))
    AND (r.content_type IN ('maven', 'python')
        OR (r.content_type = 'npm' AND lower(r.security_level) = 'validated'))
    AND lower(r.security_level) IN ('validated', 'remediated')
ORDER BY r.content_type, p.package_group, p.name, pv.version;

-- name: ListStoredPackageVersions :many
SELECT pv.version
FROM lightwell_package_versions pv
JOIN lightwell_packages p ON p.uuid = pv.lightwell_package_uuid
WHERE p.repository_configuration_uuid = sqlc.arg(repository_configuration_uuid)::uuid
    AND p.package_group = sqlc.arg(package_group)
    AND p.name = sqlc.arg(name)
ORDER BY pv.version;

-- name: CountStoredPackageContent :one
SELECT
    (SELECT COUNT(*) FROM lightwell_packages p
        WHERE p.repository_configuration_uuid = sqlc.arg(repository_configuration_uuid)::uuid) AS package_count,
    (SELECT COUNT(DISTINCT (p.package_group, p.name, pv.upstream_version))
        FROM lightwell_package_versions pv
        JOIN lightwell_packages p ON p.uuid = pv.lightwell_package_uuid
        WHERE p.repository_configuration_uuid = sqlc.arg(repository_configuration_uuid)::uuid) AS version_count,
    (SELECT COUNT(*) FROM lightwell_package_versions pv
        WHERE pv.repository_configuration_uuid = sqlc.arg(repository_configuration_uuid)::uuid) AS build_count;

-- name: ListLightwellPythonPackageDetail :many
SELECT
    p.name,
    pv.version,
    pv.release,
    pv.upstream_version,
    pv.summary,
    pv.description,
    pv.published_at,
    pv.license,
    pv.author,
    pv.author_email,
    pv.project_url
FROM lightwell_packages p
JOIN lightwell_package_versions pv ON pv.lightwell_package_uuid = p.uuid
WHERE p.repository_configuration_uuid = sqlc.arg(repository_configuration_uuid)::uuid
    AND p.package_group = ''
    AND p.name = sqlc.arg(name)
    AND (
        pv.upstream_version = sqlc.arg(version)
        OR (pv.upstream_version = '' AND pv.version = sqlc.arg(version))
    )
ORDER BY pv.published_at DESC, pv.version DESC;

-- name: ListLightwellPythonPackageVersions :many
SELECT
    p.name,
    pv.version,
    pv.release,
    pv.upstream_version,
    pv.summary,
    pv.description,
    pv.published_at,
    pv.license,
    pv.author,
    pv.author_email,
    pv.project_url
FROM lightwell_packages p
JOIN lightwell_package_versions pv ON pv.lightwell_package_uuid = p.uuid
WHERE p.repository_configuration_uuid = sqlc.arg(repository_configuration_uuid)::uuid
    AND p.package_group = ''
    AND p.name = sqlc.arg(name)
ORDER BY pv.published_at DESC, pv.version DESC;

-- name: ListLightwellMavenPackageVersions :many
SELECT
    p.package_group,
    p.name,
    pv.version,
    pv.release,
    pv.upstream_version,
    pv.published_at,
    pv.summary,
    pv.license,
    pv.author,
    pv.project_url
FROM lightwell_packages p
JOIN lightwell_package_versions pv ON pv.lightwell_package_uuid = p.uuid
WHERE p.repository_configuration_uuid = sqlc.arg(repository_configuration_uuid)::uuid
    AND p.package_group = sqlc.arg(package_group)
    AND p.name = sqlc.arg(name)
ORDER BY pv.published_at DESC, pv.version DESC;

-- name: ListLightwellMavenPackageDetail :many
SELECT
    p.package_group,
    p.name,
    pv.version,
    pv.release,
    pv.upstream_version,
    pv.published_at,
    pv.summary,
    pv.license,
    pv.author,
    pv.project_url
FROM lightwell_packages p
JOIN lightwell_package_versions pv ON pv.lightwell_package_uuid = p.uuid
WHERE p.repository_configuration_uuid = sqlc.arg(repository_configuration_uuid)::uuid
    AND p.package_group = sqlc.arg(package_group)
    AND p.name = sqlc.arg(name)
    AND (
        pv.upstream_version = sqlc.arg(version)
        OR (pv.upstream_version = '' AND pv.version = sqlc.arg(version))
    )
ORDER BY pv.published_at DESC, pv.version DESC;

-- name: ListLightwellNpmPackageVersions :many
SELECT
    p.package_group,
    p.name,
    pv.version,
    pv.release,
    pv.upstream_version,
    pv.published_at
FROM lightwell_packages p
JOIN lightwell_package_versions pv ON pv.lightwell_package_uuid = p.uuid
WHERE p.repository_configuration_uuid = sqlc.arg(repository_configuration_uuid)::uuid
    AND p.package_group = sqlc.arg(package_group)
    AND p.name = sqlc.arg(name)
ORDER BY pv.published_at DESC, pv.version DESC;

-- name: ListLightwellNpmPackageDetail :many
SELECT
    p.package_group,
    p.name,
    pv.version,
    pv.release,
    pv.upstream_version,
    pv.published_at
FROM lightwell_packages p
JOIN lightwell_package_versions pv ON pv.lightwell_package_uuid = p.uuid
WHERE p.repository_configuration_uuid = sqlc.arg(repository_configuration_uuid)::uuid
    AND p.package_group = sqlc.arg(package_group)
    AND p.name = sqlc.arg(name)
    AND (
        pv.upstream_version = sqlc.arg(version)
        OR (pv.upstream_version = '' AND pv.version = sqlc.arg(version))
    )
ORDER BY pv.published_at DESC, pv.version DESC;

-- name: ListLightwellRepositoryPackages :many
SELECT
    p.name,
    p.package_group,
    array_agg(pv.version ORDER BY pv.version) AS versions,
    array_agg(pv.release ORDER BY pv.version) AS releases,
    array_agg(pv.published_at ORDER BY pv.version) AS published_ats,
    array_agg(pv.upstream_version ORDER BY pv.version) AS upstream_versions,
    COUNT(*) OVER() AS total_count
FROM lightwell_packages p
LEFT JOIN lightwell_package_versions pv ON pv.lightwell_package_uuid = p.uuid
WHERE p.repository_configuration_uuid = sqlc.arg(repository_configuration_uuid)::uuid
    AND (
        sqlc.arg(search)::text = ''
        OR p.name ILIKE '%' || sqlc.arg(search)::text || '%'
        OR p.package_group ILIKE '%' || sqlc.arg(search)::text || '%'
        OR (p.package_group <> '' AND (p.package_group || ':' || p.name) ILIKE '%' || sqlc.arg(search)::text || '%')
        OR (p.package_group <> '' AND (p.package_group || '/' || p.name) ILIKE '%' || sqlc.arg(search)::text || '%')
    )
GROUP BY p.uuid, p.name, p.package_group
ORDER BY
    CASE WHEN sqlc.arg(sort_field)::text = 'name' AND sqlc.arg(sort_dir)::text = 'asc' THEN p.name END ASC,
    CASE WHEN sqlc.arg(sort_field)::text = 'name' AND sqlc.arg(sort_dir)::text = 'desc' THEN p.name END DESC,
    CASE WHEN sqlc.arg(sort_field)::text = 'group/name' AND sqlc.arg(sort_dir)::text = 'asc' THEN p.package_group END ASC,
    CASE WHEN sqlc.arg(sort_field)::text = 'group/name' AND sqlc.arg(sort_dir)::text = 'asc' THEN p.name END ASC,
    CASE WHEN sqlc.arg(sort_field)::text = 'group/name' AND sqlc.arg(sort_dir)::text = 'desc' THEN p.package_group END DESC,
    CASE WHEN sqlc.arg(sort_field)::text = 'group/name' AND sqlc.arg(sort_dir)::text = 'desc' THEN p.name END DESC,
    CASE WHEN sqlc.arg(sort_field)::text = 'last_updated' AND sqlc.arg(sort_dir)::text = 'asc' THEN MAX(pv.published_at) END ASC NULLS LAST,
    CASE WHEN sqlc.arg(sort_field)::text = 'last_updated' AND sqlc.arg(sort_dir)::text = 'desc' THEN MAX(pv.published_at) END DESC NULLS LAST,
    p.package_group ASC,
    p.name ASC
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: ListPackageVersionPublishTimes :many
SELECT
    p.package_group,
    p.name,
    pv.version,
    pv.published_at
FROM lightwell_package_versions pv
JOIN lightwell_packages p ON p.uuid = pv.lightwell_package_uuid
JOIN repository_configurations rc ON rc.uuid = p.repository_configuration_uuid
JOIN repositories r ON r.uuid = rc.repository_uuid
WHERE pv.version = ANY(sqlc.arg(versions)::text[])
    AND btrim(pv.published_at) <> ''
    AND rc.org_id = sqlc.arg(org_id)::text
    AND EXISTS (
        SELECT 1
        FROM unnest(sqlc.arg(path_suffixes)::text[]) AS path_suffix
        WHERE right(
            rtrim(btrim(COALESCE(r.published_distribution_base_path, '')), '/'),
            length(path_suffix)
        ) = path_suffix
    );
