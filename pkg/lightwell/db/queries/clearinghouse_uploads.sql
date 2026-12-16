-- name: CreateClearinghouseUpload :one
INSERT INTO clearinghouse_uploads (
    uuid,
    org_id,
    username,
    name,
    filename,
    vulnerability_count,
    status,
    error_message,
    package_summary,
    findings_summary
) VALUES (
    sqlc.arg(uuid),
    sqlc.arg(org_id),
    sqlc.arg(username),
    sqlc.arg(name),
    sqlc.arg(filename),
    sqlc.narg(vulnerability_count),
    sqlc.arg(status),
    sqlc.narg(error_message),
    sqlc.narg(package_summary),
    sqlc.narg(findings_summary)
)
RETURNING *;

-- name: GetClearinghouseUpload :one
SELECT *
FROM clearinghouse_uploads
WHERE uuid = sqlc.arg(uuid);

-- name: GetClearinghouseUploadForUpdate :one
SELECT *
FROM clearinghouse_uploads
WHERE uuid = sqlc.arg(uuid)
FOR UPDATE;

-- name: CreateClearinghouseUploadFile :one
INSERT INTO clearinghouse_upload_files (
    uuid,
    clearinghouse_upload_uuid,
    filename,
    filepath,
    username,
    submission,
    scan_status,
    not_scanned_reason,
    findings_summary
) VALUES (
    sqlc.arg(uuid),
    sqlc.arg(clearinghouse_upload_uuid),
    sqlc.arg(filename),
    sqlc.arg(filepath),
    sqlc.arg(username),
    sqlc.arg(submission),
    sqlc.narg(scan_status),
    sqlc.narg(not_scanned_reason),
    sqlc.narg(findings_summary)
)
RETURNING *;

-- name: ListClearinghouseUploadFiles :many
SELECT *
FROM clearinghouse_upload_files
WHERE clearinghouse_upload_uuid = sqlc.arg(clearinghouse_upload_uuid)
ORDER BY filename;

-- name: ListClearinghouseUploadFilesByUploads :many
SELECT *
FROM clearinghouse_upload_files
WHERE clearinghouse_upload_uuid = ANY(sqlc.arg(upload_uuids)::uuid[])
ORDER BY clearinghouse_upload_uuid, filename;

-- name: GetClearinghouseUploadFileByName :one
SELECT *
FROM clearinghouse_upload_files
WHERE clearinghouse_upload_uuid = sqlc.arg(clearinghouse_upload_uuid)
    AND filename = sqlc.arg(filename);

-- name: ListClearinghouseUploads :many
SELECT *
FROM clearinghouse_uploads
WHERE (sqlc.narg(org_id)::text IS NULL OR org_id = sqlc.narg(org_id)::text)
  AND (
    NOT sqlc.arg(restrict_org_ids)::bool
    OR org_id = ANY(sqlc.arg(org_ids)::text[])
  )
  AND (
    NOT sqlc.arg(hide_customer_only)::bool
    OR NOT (status = 'stale' OR (status = 'deleted' AND submitted_at IS NULL))
    OR org_id = sqlc.narg(customer_org_id)::text
  )
ORDER BY created_at DESC, uuid DESC
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: DeleteClearinghouseUpload :exec
DELETE FROM clearinghouse_uploads
WHERE uuid = sqlc.arg(uuid);

-- name: DeleteClearinghouseUploadFile :exec
DELETE FROM clearinghouse_upload_files
WHERE uuid = sqlc.arg(uuid);

-- name: CountClearinghouseUploads :one
SELECT COUNT(*)::bigint
FROM clearinghouse_uploads
WHERE (sqlc.narg(org_id)::text IS NULL OR org_id = sqlc.narg(org_id)::text)
  AND (
    NOT sqlc.arg(restrict_org_ids)::bool
    OR org_id = ANY(sqlc.arg(org_ids)::text[])
  )
  AND (
    NOT sqlc.arg(hide_customer_only)::bool
    OR NOT (status = 'stale' OR (status = 'deleted' AND submitted_at IS NULL))
    OR org_id = sqlc.narg(customer_org_id)::text
  );

-- name: SubmitClearinghouseUpload :one
UPDATE clearinghouse_uploads
SET status = 'submitted',
    submitted_at = NOW(),
    submitted_by = sqlc.arg(submitted_by)
WHERE uuid = sqlc.arg(uuid)
    AND status = 'pending'
    AND created_at >= sqlc.arg(stale_cutoff)
RETURNING *;

-- name: ProcessClearinghouseUpload :one
UPDATE clearinghouse_uploads
SET status = 'processed',
    processed_at = NOW(),
    processed_by = sqlc.arg(processed_by)
WHERE uuid = sqlc.arg(uuid)
    AND status = 'submitted'
RETURNING *;

-- name: CreateClearinghouseUploadPackages :copyfrom
INSERT INTO clearinghouse_upload_packages (
    uuid,
    clearinghouse_upload_uuid,
    position,
    packageurl,
    ecosystem,
    namespace,
    name,
    version,
    valid_purl,
    invalid_reason,
    invalid_detail
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11
);

-- name: ListClearinghouseUploadPackages :many
SELECT *
FROM clearinghouse_upload_packages
WHERE clearinghouse_upload_uuid = sqlc.arg(clearinghouse_upload_uuid)
    AND (sqlc.narg(ecosystems)::text[] IS NULL OR ecosystem = ANY(sqlc.narg(ecosystems)::text[]))
    AND (sqlc.narg(valid_purl)::boolean IS NULL OR valid_purl = sqlc.narg(valid_purl)::boolean)
ORDER BY position
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: CountClearinghouseUploadPackages :one
SELECT COUNT(*)::bigint
FROM clearinghouse_upload_packages
WHERE clearinghouse_upload_uuid = sqlc.arg(clearinghouse_upload_uuid)
    AND (sqlc.narg(ecosystems)::text[] IS NULL OR ecosystem = ANY(sqlc.narg(ecosystems)::text[]))
    AND (sqlc.narg(valid_purl)::boolean IS NULL OR valid_purl = sqlc.narg(valid_purl)::boolean);

-- name: MarkStaleClearinghouseUploads :execrows
UPDATE clearinghouse_uploads
SET status = 'stale'
WHERE status = 'pending'
    AND created_at < sqlc.arg(stale_cutoff);

-- name: ListClearinghouseUploadsForPurge :many
SELECT *
FROM clearinghouse_uploads
WHERE (status = 'processed' AND (processed_at < sqlc.arg(processed_cutoff)::timestamptz OR created_at < sqlc.arg(expired_cutoff)))
    OR (status = 'stale' AND created_at < sqlc.arg(stale_purge_cutoff))
    OR (status = 'submitted' AND created_at < sqlc.arg(expired_cutoff))
ORDER BY created_at, uuid;

-- name: DeleteClearinghouseUploadFiles :exec
DELETE FROM clearinghouse_upload_files
WHERE clearinghouse_upload_uuid = sqlc.arg(clearinghouse_upload_uuid);

-- name: DeleteClearinghouseUploadPackages :exec
DELETE FROM clearinghouse_upload_packages
WHERE clearinghouse_upload_uuid = sqlc.arg(clearinghouse_upload_uuid);

-- name: MarkClearinghouseUploadDeleted :exec
UPDATE clearinghouse_uploads
SET status = 'deleted',
    deleted_at = NOW(),
    error_message = NULL
WHERE uuid = sqlc.arg(uuid);
