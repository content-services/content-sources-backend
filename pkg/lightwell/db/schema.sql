-- sqlc schema snapshot: current lightwell vulnerabilities tables (see db/migrations)
-- NOTE: This file must be kept in sync with the actual migrations.
-- sqlc uses this for code generation; it is not executed directly.

-- PEP 503 normalization shared by Python package lookups and advisory matching.
CREATE FUNCTION lightwell_normalize_python_name(package_name TEXT)
RETURNS TEXT
LANGUAGE SQL
IMMUTABLE
STRICT
PARALLEL SAFE
AS $$
    SELECT regexp_replace(lower(package_name), '[-_.]+', '-', 'g');
$$;

CREATE TABLE repository_configurations (
    uuid UUID PRIMARY KEY,
    org_id VARCHAR(255) DEFAULT NULL,
    name VARCHAR(255) DEFAULT NULL,
    repository_uuid UUID DEFAULT NULL,
    feature_name VARCHAR(255) DEFAULT NULL,
    deleted_at TIMESTAMPTZ DEFAULT NULL,
    last_import_repository_version TEXT DEFAULT NULL,
    package_import_forced_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE repositories (
    uuid UUID PRIMARY KEY,
    content_type VARCHAR(255) NOT NULL DEFAULT 'rpm',
    security_level VARCHAR(255) DEFAULT NULL,
    origin VARCHAR(255) DEFAULT NULL,
    published_distribution_base_path VARCHAR(255) DEFAULT NULL
);

CREATE TABLE lightwell_advisories (
    uuid UUID UNIQUE NOT NULL PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    repo_name TEXT NOT NULL,
    advisory_id TEXT NOT NULL,
    severity TEXT NOT NULL DEFAULT '',
    severity_score REAL NOT NULL DEFAULT 0,
    details TEXT NOT NULL DEFAULT '',
    reference_urls TEXT[],
    package_name TEXT NOT NULL DEFAULT '',
    fixed_version TEXT NOT NULL DEFAULT '',
    fixed_versions TEXT[] NOT NULL DEFAULT '{}',
    repository_configuration_uuid UUID NOT NULL REFERENCES repository_configurations(uuid) ON DELETE CASCADE,
    checksum TEXT NOT NULL,
    published TIMESTAMPTZ NULL,
    modified TIMESTAMPTZ NULL,
    aliases TEXT[] NOT NULL DEFAULT '{}',
    upstream TEXT[] NOT NULL DEFAULT '{}',
    schema_version TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    package_version TEXT NOT NULL DEFAULT ''
);

CREATE UNIQUE INDEX idx_lightwell_advisories_repo_config_advisory
    ON lightwell_advisories (repository_configuration_uuid, advisory_id, package_name);
CREATE INDEX idx_lightwell_advisories_severity_score
    ON lightwell_advisories (severity_score);
CREATE INDEX idx_lightwell_advisories_package_name
    ON lightwell_advisories (package_name);
CREATE INDEX idx_lightwell_advisories_advisory_id_trgm
    ON lightwell_advisories USING gin (advisory_id gin_trgm_ops);

CREATE TABLE lightwell_advisory_releases (
    advisory_uuid UUID NOT NULL REFERENCES lightwell_advisories(uuid) ON DELETE CASCADE,
    release_version TEXT NOT NULL,
    rhlw_baseline INT NOT NULL DEFAULT 0,
    rhlw_novel INT NOT NULL DEFAULT 0,
    rhlw_hotfix INT NOT NULL DEFAULT 0,
    PRIMARY KEY (advisory_uuid, release_version)
);
CREATE INDEX idx_lightwell_advisory_releases_rank
    ON lightwell_advisory_releases (rhlw_baseline DESC, rhlw_novel DESC, rhlw_hotfix DESC);

CREATE TABLE lightwell_vulnerabilities (
    uuid UUID PRIMARY KEY,
    vulnerability_key TEXT NOT NULL UNIQUE,
    vulnerability_id TEXT NOT NULL,
    purl TEXT,
    component_name TEXT NOT NULL,
    component_version TEXT NOT NULL,
    published_versions TEXT[] NOT NULL DEFAULT '{}',
    title TEXT,
    cwe TEXT,
    description TEXT,
    severity TEXT NOT NULL,
    cvss DOUBLE PRECISION,
    cvss_vector TEXT,
    exploit_tested BOOLEAN NOT NULL DEFAULT false,
    reproducer_included BOOLEAN NOT NULL DEFAULT false,
    customer_priority TEXT,
    stage TEXT NOT NULL,
    language TEXT,
    complexity TEXT NOT NULL,
    submitted_date DATE NOT NULL,
    last_updated TIMESTAMPTZ NOT NULL,
    embargo BOOLEAN NOT NULL DEFAULT false,
    duplicate BOOLEAN NOT NULL DEFAULT false,
    duplicate_of TEXT,
    resolution_reason TEXT,
    jira_status TEXT,
    jira_resolution TEXT,
    on_hold_reasons TEXT[] NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE lightwell_vulnerability_customers (
    customer_id TEXT NOT NULL,
    vulnerability_uuid UUID NOT NULL REFERENCES lightwell_vulnerabilities (uuid) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (customer_id, vulnerability_uuid)
);

CREATE TABLE lightwell_vulnerability_support_tickets (
    vulnerability_uuid UUID NOT NULL,
    customer_id TEXT NOT NULL,
    ticket_id TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (vulnerability_uuid, ticket_id),
    FOREIGN KEY (customer_id, vulnerability_uuid)
        REFERENCES lightwell_vulnerability_customers (customer_id, vulnerability_uuid)
        ON DELETE CASCADE
);

CREATE FUNCTION lightwell_filtered_vulnerabilities(
    p_customer_id TEXT,
    p_severities TEXT[],
    p_stages TEXT[],
    p_complexities TEXT[],
    p_ltwlsupt_ticket_ids TEXT[],
    p_flags TEXT[],
    p_search TEXT
) RETURNS SETOF lightwell_vulnerabilities
LANGUAGE sql
STABLE
AS $$
SELECT v.*
FROM lightwell_vulnerabilities v
INNER JOIN lightwell_vulnerability_customers vc ON vc.vulnerability_uuid = v.uuid
WHERE vc.customer_id = p_customer_id
    AND (
        p_severities IS NULL
        OR cardinality(p_severities) = 0
        OR v.severity = ANY (p_severities)
    )
    AND (
        p_stages IS NULL
        OR cardinality(p_stages) = 0
        OR v.stage = ANY (p_stages)
    )
    AND (
        p_complexities IS NULL
        OR cardinality(p_complexities) = 0
        OR v.complexity = ANY (p_complexities)
    )
    AND (
        p_ltwlsupt_ticket_ids IS NULL
        OR cardinality(p_ltwlsupt_ticket_ids) = 0
        OR EXISTS (
            SELECT 1
            FROM lightwell_vulnerability_support_tickets t
            WHERE t.vulnerability_uuid = v.uuid
                AND t.customer_id = p_customer_id
                AND t.ticket_id = ANY (p_ltwlsupt_ticket_ids)
        )
    )
    AND (
        p_flags IS NULL
        OR cardinality(p_flags) = 0
        OR (
            ('embargo' = ANY (p_flags) AND v.embargo = true)
            OR ('duplicate' = ANY (p_flags) AND v.duplicate = true)
        )
    )
    AND (
        p_search IS NULL
        OR v.vulnerability_id ILIKE '%' || p_search || '%'
        OR v.vulnerability_key ILIKE '%' || p_search || '%'
        OR v.component_name ILIKE '%' || p_search || '%'
        OR v.title ILIKE '%' || p_search || '%'
    )
$$;

CREATE TABLE lightwell_packages (
    uuid UUID PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    repository_configuration_uuid UUID NOT NULL REFERENCES repository_configurations(uuid) ON DELETE CASCADE,
    name TEXT NOT NULL,
    package_group TEXT NOT NULL DEFAULT ''
);

CREATE UNIQUE INDEX idx_lightwell_packages_repo_group_name
    ON lightwell_packages (repository_configuration_uuid, package_group, name);

CREATE TABLE lightwell_package_versions (
    uuid UUID PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    lightwell_package_uuid UUID NOT NULL REFERENCES lightwell_packages(uuid) ON DELETE CASCADE,
    repository_configuration_uuid UUID NOT NULL REFERENCES repository_configurations(uuid) ON DELETE CASCADE,
    version TEXT NOT NULL,
    release TEXT NOT NULL DEFAULT '',
    published_at TEXT NOT NULL DEFAULT '',
    purl TEXT NOT NULL DEFAULT '',
    upstream_version TEXT NOT NULL DEFAULT '',
    project_url TEXT NOT NULL DEFAULT '',
    license TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL DEFAULT '',
    author_email TEXT NOT NULL DEFAULT ''
);

CREATE UNIQUE INDEX idx_lightwell_package_versions_pkg_version
    ON lightwell_package_versions (lightwell_package_uuid, version);

CREATE INDEX idx_lightwell_package_versions_repo
    ON lightwell_package_versions (repository_configuration_uuid);

CREATE INDEX idx_lightwell_package_versions_pkg_upstream
    ON lightwell_package_versions (lightwell_package_uuid, upstream_version);

CREATE TABLE lightwell_beacon_sync (
    id BOOLEAN PRIMARY KEY DEFAULT true CHECK (id),
    last_processed_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE clearinghouse_uploads (
    uuid UUID UNIQUE NOT NULL PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    org_id VARCHAR(255) NOT NULL,
    username TEXT NOT NULL,
    name VARCHAR(255) NOT NULL,
    filename VARCHAR(255) NOT NULL DEFAULT 'submission.json',
    vulnerability_count INTEGER,
    status VARCHAR(255) NOT NULL CHECK (status IN ('pending', 'submitted', 'processed', 'stale', 'deleted')),
    error_message TEXT,
    submitted_at TIMESTAMPTZ,
    submitted_by TEXT,
    processed_at TIMESTAMPTZ,
    processed_by TEXT,
    package_summary JSONB,
    findings_summary JSONB,
    deleted_at TIMESTAMPTZ
);

CREATE INDEX idx_clearinghouse_uploads_org_id ON clearinghouse_uploads (org_id);

CREATE TABLE clearinghouse_upload_files (
    uuid UUID UNIQUE NOT NULL PRIMARY KEY,
    clearinghouse_upload_uuid UUID NOT NULL REFERENCES clearinghouse_uploads(uuid) ON DELETE CASCADE,
    filename VARCHAR(255) NOT NULL,
    filepath TEXT NOT NULL,
    username TEXT NOT NULL,
    submission BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    scan_status TEXT CHECK (scan_status IN ('scanned', 'partially_scanned', 'not_scanned')),
    not_scanned_reason TEXT,
    findings_summary JSONB
);

CREATE UNIQUE INDEX idx_clearinghouse_upload_files_upload_uuid_filename
    ON clearinghouse_upload_files (clearinghouse_upload_uuid, filename);

CREATE TABLE clearinghouse_upload_packages (
    uuid UUID UNIQUE NOT NULL PRIMARY KEY,
    clearinghouse_upload_uuid UUID NOT NULL REFERENCES clearinghouse_uploads(uuid) ON DELETE CASCADE,
    position INTEGER NOT NULL,
    packageurl TEXT NOT NULL,
    ecosystem VARCHAR(255) NOT NULL,
    namespace TEXT,
    name TEXT NOT NULL DEFAULT '',
    version TEXT NOT NULL DEFAULT '',
    valid_purl BOOLEAN NOT NULL,
    invalid_reason TEXT,
    invalid_detail TEXT
);

CREATE UNIQUE INDEX idx_clearinghouse_upload_packages_upload_uuid_position
    ON clearinghouse_upload_packages (clearinghouse_upload_uuid, position);
