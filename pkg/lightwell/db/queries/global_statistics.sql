-- name: GlobalStatistics :one
-- Trailing 12 calendar months in UTC, including the current month. Every series
-- returns all 12 months, oldest first, with a zero count when that month has no
-- rows. month is 1-12; the timestamp used for ORDER BY still carries the year,
-- so December precedes January.
--
-- total_vulnerabilities counts non-duplicate vulnerabilities in Lightwell
-- Network. global_count is every such vulnerability. cid_count is those linked
-- to this CID. The month is the earliest publish time of the builds listed in
-- published_versions for this component. A later build of the same package
-- version does not move it. When the catalog has no publish time, the month
-- is last_updated.
--
-- shared_vulnerabilities counts trackers linked to this CID and at least one
-- other CID, by submitted_date. A duplicate tracker stays its own row.
--
-- shared_packages counts packages (language, component name, component version)
-- this CID has a vulnerability for when another CID also has one. The month is
-- this CID's earliest submitted_date on that package.
WITH params AS (
    SELECT
        sqlc.arg(customer_id)::text AS customer_id,
        sqlc.arg(org_id)::text AS org_id,
        sqlc.arg(path_suffixes)::text[] AS path_suffixes,
        date_trunc('month', now() AT TIME ZONE 'UTC') AS current_month,
        date_trunc('month', now() AT TIME ZONE 'UTC') - interval '11 months' AS start_month
),
months AS (
    SELECT generate_series(p.start_month, p.current_month, interval '1 month') AS month_start
    FROM params p
),
shipped AS (
    SELECT
        coalesce(first_ship.shipped_at, v.last_updated) AS shipped_at,
        EXISTS (
            SELECT 1
            FROM lightwell_vulnerability_customers c
            WHERE c.vulnerability_uuid = v.uuid
              AND c.customer_id = p.customer_id
        ) AS for_cid
    FROM lightwell_vulnerabilities v
    CROSS JOIN params p
    LEFT JOIN LATERAL (
        SELECT min(btrim(pv.published_at)::timestamptz) AS shipped_at
        FROM lightwell_package_versions pv
        JOIN lightwell_packages pkg ON pkg.uuid = pv.lightwell_package_uuid
        JOIN repository_configurations rc ON rc.uuid = pkg.repository_configuration_uuid
        JOIN repositories r ON r.uuid = rc.repository_uuid
        WHERE pv.version = ANY (v.published_versions)
          AND btrim(pv.published_at) ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}[T ][0-9]{2}:[0-9]{2}:[0-9]{2}'
          AND rc.org_id = p.org_id
          AND btrim(pkg.name) <> ''
          AND EXISTS (
              SELECT 1
              FROM unnest(p.path_suffixes) AS path_suffix
              WHERE right(
                  rtrim(btrim(COALESCE(r.published_distribution_base_path, '')), '/'),
                  length(path_suffix)
              ) = path_suffix
          )
          AND (
              (
                  lower(btrim(coalesce(v.language, ''))) IN ('python', 'pypi')
                  AND btrim(pkg.package_group) = ''
                  AND regexp_replace(lower(btrim(v.component_name)), '[-_.]+', '-', 'g')
                      = regexp_replace(lower(btrim(pkg.name)), '[-_.]+', '-', 'g')
              )
              OR (
                  lower(btrim(coalesce(v.language, ''))) NOT IN ('python', 'pypi')
                  AND (
                      lower(btrim(v.component_name)) = lower(btrim(pkg.name))
                      OR (
                          btrim(pkg.package_group) <> ''
                          AND (
                              lower(btrim(v.component_name)) = lower(btrim(pkg.package_group) || ':' || btrim(pkg.name))
                              OR lower(btrim(v.component_name)) = lower(btrim(pkg.package_group) || '/' || btrim(pkg.name))
                          )
                      )
                  )
              )
          )
    ) first_ship ON true
    WHERE v.duplicate = false
      AND v.stage = 'Lightwell Network'
),
fixed AS (
    SELECT
        date_trunc('month', s.shipped_at AT TIME ZONE 'UTC') AS month_start,
        s.for_cid
    FROM shipped s
    CROSS JOIN params p
    WHERE s.shipped_at >= (p.start_month AT TIME ZONE 'UTC')
      AND s.shipped_at < ((p.current_month + interval '1 month') AT TIME ZONE 'UTC')
),
total_by_month AS (
    SELECT
        m.month_start,
        count(f.month_start)::bigint AS global_count,
        count(f.month_start) FILTER (WHERE f.for_cid)::bigint AS cid_count
    FROM months m
    LEFT JOIN fixed f ON f.month_start = m.month_start
    GROUP BY m.month_start
),
shared_vulns AS (
    SELECT
        date_trunc('month', v.submitted_date::timestamp) AS month_start,
        count(*)::bigint AS cid_count
    FROM lightwell_vulnerabilities v
    JOIN lightwell_vulnerability_customers mine
        ON mine.vulnerability_uuid = v.uuid
    CROSS JOIN params p
    WHERE mine.customer_id = p.customer_id
      AND v.submitted_date >= p.start_month::date
      AND v.submitted_date < (p.current_month + interval '1 month')::date
      AND EXISTS (
          SELECT 1
          FROM lightwell_vulnerability_customers other
          WHERE other.vulnerability_uuid = v.uuid
            AND other.customer_id <> p.customer_id
      )
    GROUP BY 1
),
cid_packages AS (
    SELECT
        coalesce(v.language, '') AS ecosystem,
        v.component_name,
        v.component_version,
        min(v.submitted_date) AS earliest
    FROM lightwell_vulnerabilities v
    JOIN lightwell_vulnerability_customers mine
        ON mine.vulnerability_uuid = v.uuid
    CROSS JOIN params p
    WHERE mine.customer_id = p.customer_id
    GROUP BY 1, 2, 3
),
other_packages AS (
    SELECT DISTINCT
        coalesce(v.language, '') AS ecosystem,
        v.component_name,
        v.component_version
    FROM lightwell_vulnerabilities v
    JOIN lightwell_vulnerability_customers other
        ON other.vulnerability_uuid = v.uuid
    CROSS JOIN params p
    WHERE other.customer_id <> p.customer_id
),
shared_packages AS (
    SELECT
        date_trunc('month', c.earliest::timestamp) AS month_start,
        count(*)::bigint AS cid_count
    FROM cid_packages c
    JOIN other_packages o USING (ecosystem, component_name, component_version)
    CROSS JOIN params p
    WHERE c.earliest >= p.start_month::date
      AND c.earliest < (p.current_month + interval '1 month')::date
    GROUP BY 1
)
SELECT
    coalesce((
        SELECT jsonb_agg(
            jsonb_build_object(
                'month', extract(month FROM month_start)::int,
                'global_count', global_count,
                'cid_count', cid_count
            )
            ORDER BY month_start
        )
        FROM total_by_month
    ), '[]'::jsonb)::jsonb AS total_vulnerabilities,
    coalesce((
        SELECT jsonb_agg(
            jsonb_build_object(
                'month', extract(month FROM m.month_start)::int,
                'cid_count', coalesce(s.cid_count, 0)
            )
            ORDER BY m.month_start
        )
        FROM months m
        LEFT JOIN shared_vulns s ON s.month_start = m.month_start
    ), '[]'::jsonb)::jsonb AS shared_vulnerabilities,
    coalesce((
        SELECT jsonb_agg(
            jsonb_build_object(
                'month', extract(month FROM m.month_start)::int,
                'cid_count', coalesce(p.cid_count, 0)
            )
            ORDER BY m.month_start
        )
        FROM months m
        LEFT JOIN shared_packages p ON p.month_start = m.month_start
    ), '[]'::jsonb)::jsonb AS shared_packages;
