package dao

import (
	"context"
	"errors"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClearinghouseUploadDao(t *testing.T) {
	ctx := context.Background()
	uploads := GetDaoRegistry(db.DB).ClearinghouseUpload
	pool := db.LightwellPool()
	require.NotNil(t, pool)

	orgID := "clearinghouse-dao-" + uuid.NewString()
	uploadID := uuid.New()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM clearinghouse_uploads WHERE uuid = $1", uploadID)
	})

	created, err := uploads.Create(ctx, CreateClearinghouseUploadParams{
		UUID:     uploadID,
		OrgID:    orgID,
		Username: "author",
		Name:     "My Submission",
		Filename: "submission.json",
		Status:   api.ClearinghouseSubmissionStatusPending,
	})
	require.NoError(t, err)
	assert.Equal(t, uploadID, created.UUID)
	assert.Equal(t, "My Submission", created.Name)
	assert.Equal(t, "submission.json", created.Filename)

	fileID := uuid.New()
	extraID := uuid.New()
	_, err = uploads.CreateFiles(ctx, []CreateClearinghouseUploadFileParams{
		{
			UUID:       fileID,
			UploadUUID: uploadID,
			Filename:   "vulnerabilities.json",
			Filepath:   "uploads/" + uploadID.String() + "/vulnerabilities.json",
			Username:   "author",
			Submission: true,
		},
		{
			UUID:       extraID,
			UploadUUID: uploadID,
			Filename:   "reproducer.py",
			Filepath:   "uploads/" + uploadID.String() + "/reproducer.py",
			Username:   "author",
		},
	}, nil)
	require.NoError(t, err)

	submissionFile, err := uploads.GetFileByName(ctx, uploadID, "vulnerabilities.json")
	require.NoError(t, err)
	assert.True(t, submissionFile.Submission)
	reproducerFile, err := uploads.GetFileByName(ctx, uploadID, "reproducer.py")
	require.NoError(t, err)
	assert.False(t, reproducerFile.Submission)

	_, err = uploads.CreateFiles(ctx, []CreateClearinghouseUploadFileParams{{
		UUID:       uuid.New(),
		UploadUUID: uploadID,
		Filename:   "reproducer.py",
		Filepath:   "uploads/" + uploadID.String() + "/reproducer.py",
		Username:   "author",
	}}, nil)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "23505", pgErr.Code)

	called := false
	err = uploads.DeleteFileIfUploading(ctx, uploadID, "reproducer.py", func(file ClearinghouseUploadFile) error {
		called = true
		assert.Equal(t, extraID, file.UUID)
		return errors.New("delete failed")
	})
	require.EqualError(t, err, "delete failed")
	assert.True(t, called)
	_, err = uploads.GetFileByName(ctx, uploadID, "reproducer.py")
	require.ErrorIs(t, err, pgx.ErrNoRows)

	removed := false
	err = uploads.DeleteIfUploading(ctx, uploadID, func(files []ClearinghouseUploadFile) error {
		removed = true
		require.Len(t, files, 1)
		assert.Equal(t, "vulnerabilities.json", files[0].Filename)
		return nil
	})
	require.NoError(t, err)
	assert.True(t, removed)
	_, err = uploads.Get(ctx, uploadID)
	require.ErrorIs(t, err, pgx.ErrNoRows)

	uploadID = uuid.New()
	_, err = uploads.Create(ctx, CreateClearinghouseUploadParams{
		UUID:     uploadID,
		OrgID:    orgID,
		Username: "author",
		Filename: "vulnerabilities.json",
		Status:   api.ClearinghouseSubmissionStatusPending,
	})
	require.NoError(t, err)
	_, err = uploads.Submit(ctx, uploadID, "author")
	require.NoError(t, err)
	err = uploads.DeleteIfUploading(ctx, uploadID, func([]ClearinghouseUploadFile) error {
		t.Fatal("object delete must not run after the submission is closed")
		return nil
	})
	require.ErrorIs(t, err, ErrClearinghouseSubmissionClosed)
	_, err = uploads.Get(ctx, uploadID)
	require.NoError(t, err)

	closedID := uuid.New()
	_, err = uploads.Create(ctx, CreateClearinghouseUploadParams{
		UUID:     closedID,
		OrgID:    orgID,
		Username: "author",
		Filename: "closed.json",
		Status:   api.ClearinghouseSubmissionStatusSubmitted,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM clearinghouse_uploads WHERE uuid = $1", closedID)
	})
	_, err = uploads.CreateFiles(ctx, []CreateClearinghouseUploadFileParams{{
		UUID:       uuid.New(),
		UploadUUID: closedID,
		Filename:   "closed.json",
		Filepath:   "uploads/" + closedID.String() + "/closed.json",
		Username:   "author",
	}}, nil)
	require.ErrorIs(t, err, ErrClearinghouseSubmissionClosed)

	rollbackID := uuid.New()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM clearinghouse_uploads WHERE uuid = $1", rollbackID)
	})
	stored := false
	_, _, err = uploads.CreateWithFiles(ctx, CreateClearinghouseUploadParams{
		UUID:     rollbackID,
		OrgID:    orgID,
		Username: "author",
		Filename: "rollback.json",
		Status:   api.ClearinghouseSubmissionStatusPending,
	}, []CreateClearinghouseUploadFileParams{{
		UUID:       uuid.New(),
		UploadUUID: rollbackID,
		Filename:   "rollback.json",
		Filepath:   "uploads/" + rollbackID.String() + "/rollback.json",
		Username:   "author",
	}}, func([]ClearinghouseUploadFile) error {
		stored = true
		_, getErr := uploads.Get(ctx, rollbackID)
		require.NoError(t, getErr)
		return errors.New("put failed")
	})
	require.EqualError(t, err, "put failed")
	assert.True(t, stored)
	_, err = uploads.Get(ctx, rollbackID)
	require.ErrorIs(t, err, pgx.ErrNoRows)

	keptID := uuid.New()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM clearinghouse_uploads WHERE uuid = $1", keptID)
	})
	_, err = uploads.Create(ctx, CreateClearinghouseUploadParams{
		UUID:     keptID,
		OrgID:    orgID,
		Username: "author",
		Filename: "kept.json",
		Status:   api.ClearinghouseSubmissionStatusPending,
	})
	require.NoError(t, err)
	extraFileID := uuid.New()
	_, err = uploads.CreateFiles(ctx, []CreateClearinghouseUploadFileParams{{
		UUID:       extraFileID,
		UploadUUID: keptID,
		Filename:   "extra.txt",
		Filepath:   "uploads/" + keptID.String() + "/extra.txt",
		Username:   "author",
	}}, func([]ClearinghouseUploadFile) error {
		_, getErr := uploads.GetFileByName(ctx, keptID, "extra.txt")
		require.NoError(t, getErr)
		return errors.New("put failed")
	})
	require.EqualError(t, err, "put failed")
	_, err = uploads.GetFileByName(ctx, keptID, "extra.txt")
	require.ErrorIs(t, err, pgx.ErrNoRows)
	_, err = uploads.Get(ctx, keptID)
	require.NoError(t, err)
}

func TestClearinghouseUploadDaoPackages(t *testing.T) {
	ctx := context.Background()
	uploads := GetDaoRegistry(db.DB).ClearinghouseUpload
	pool := db.LightwellPool()
	require.NotNil(t, pool)

	uploadID := uuid.New()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM clearinghouse_uploads WHERE uuid = $1", uploadID)
	})
	summary := &api.ClearinghousePackageSummary{
		Total:        3,
		InvalidPurls: 1,
		Ecosystems: []api.ClearinghousePackageEcosystemSummary{
			{Ecosystem: "Java", Total: 2},
			{Ecosystem: api.ClearinghouseEcosystemUnknown, Total: 1},
		},
	}
	findings := &api.ClearinghouseFindingsSummary{Total: 4, Emails: 1, HomeUsernames: 1, Credentials: 1, IPAddresses: 1}
	created, _, err := uploads.CreateWithFiles(ctx, CreateClearinghouseUploadParams{
		UUID:     uploadID,
		OrgID:    "clearinghouse-dao-" + uuid.NewString(),
		Username: "author",
		Name:     "Packages",
		Filename: "submission.json",
		Status:   api.ClearinghouseSubmissionStatusPending,
		Packages: []CreateClearinghouseUploadPackageParams{
			{Packageurl: "pkg:maven/org.example/b@2.0", Ecosystem: "Java", Namespace: "org.example", Name: "b", Version: "2.0", ValidPurl: true},
			{Packageurl: "not a purl", Ecosystem: api.ClearinghouseEcosystemUnknown,
				InvalidReason: api.ClearinghouseInvalidReasonNotAPurl, InvalidDetail: "purl scheme is not \"pkg\""},
			{Packageurl: "pkg:maven/org.example/a@1.0", Ecosystem: "Java", Namespace: "org.example", Name: "a", Version: "1.0", ValidPurl: true},
		},
		PackageSummary:  summary,
		FindingsSummary: findings,
	}, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, summary, created.PackageSummary)
	assert.Equal(t, findings, created.FindingsSummary)

	fetched, err := uploads.Get(ctx, uploadID)
	require.NoError(t, err)
	assert.Equal(t, summary, fetched.PackageSummary)
	assert.Equal(t, findings, fetched.FindingsSummary)

	all, total, err := uploads.ListPackages(ctx, uploadID, ListClearinghouseUploadPackagesParams{Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, int64(3), total)
	require.Len(t, all, 3)
	assert.Equal(t, []string{"pkg:maven/org.example/b@2.0", "not a purl", "pkg:maven/org.example/a@1.0"},
		[]string{all[0].Packageurl, all[1].Packageurl, all[2].Packageurl}, "packages keep submission order")
	assert.Equal(t, ClearinghouseUploadPackage{Packageurl: "not a purl", Ecosystem: api.ClearinghouseEcosystemUnknown,
		InvalidReason: api.ClearinghouseInvalidReasonNotAPurl, InvalidDetail: "purl scheme is not \"pkg\""}, all[1])
	assert.Equal(t, ClearinghouseUploadPackage{Packageurl: "pkg:maven/org.example/b@2.0", Ecosystem: "Java", Namespace: "org.example", Name: "b", Version: "2.0", ValidPurl: true}, all[0])

	page, total, err := uploads.ListPackages(ctx, uploadID, ListClearinghouseUploadPackagesParams{Limit: 1, Offset: 1})
	require.NoError(t, err)
	assert.Equal(t, int64(3), total)
	require.Len(t, page, 1)
	assert.Equal(t, "not a purl", page[0].Packageurl)

	invalid := false
	invalidOnly, total, err := uploads.ListPackages(ctx, uploadID, ListClearinghouseUploadPackagesParams{ValidPurl: &invalid, Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, invalidOnly, 1)
	assert.Equal(t, "not a purl", invalidOnly[0].Packageurl)

	java, total, err := uploads.ListPackages(ctx, uploadID, ListClearinghouseUploadPackagesParams{Ecosystems: []string{"Java", "Python"}, Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, int64(2), total)
	assert.Len(t, java, 2)

	_, err = pool.Exec(ctx, "DELETE FROM clearinghouse_uploads WHERE uuid = $1", uploadID)
	require.NoError(t, err)
	_, total, err = uploads.ListPackages(ctx, uploadID, ListClearinghouseUploadPackagesParams{Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, int64(0), total, "packages are deleted with their upload")
}

func TestClearinghouseUploadDaoWithoutPackages(t *testing.T) {
	ctx := context.Background()
	uploads := GetDaoRegistry(db.DB).ClearinghouseUpload
	pool := db.LightwellPool()
	require.NotNil(t, pool)

	uploadID := uuid.New()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM clearinghouse_uploads WHERE uuid = $1", uploadID)
	})
	created, _, err := uploads.CreateWithFiles(ctx, CreateClearinghouseUploadParams{
		UUID:     uploadID,
		OrgID:    "clearinghouse-dao-" + uuid.NewString(),
		Username: "author",
		Name:     "Legacy",
		Filename: "submission.json",
		Status:   api.ClearinghouseSubmissionStatusPending,
	}, nil, nil)
	require.NoError(t, err)
	assert.Nil(t, created.PackageSummary)
}

func TestClearinghouseUploadDaoFileScanResult(t *testing.T) {
	ctx := context.Background()
	uploads := GetDaoRegistry(db.DB).ClearinghouseUpload
	pool := db.LightwellPool()
	require.NotNil(t, pool)

	uploadID := uuid.New()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM clearinghouse_uploads WHERE uuid = $1", uploadID)
	})
	_, _, err := uploads.CreateWithFiles(ctx, CreateClearinghouseUploadParams{
		UUID:     uploadID,
		OrgID:    "clearinghouse-dao-" + uuid.NewString(),
		Username: "author",
		Name:     "Scanned",
		Filename: "submission.json",
		Status:   api.ClearinghouseSubmissionStatusPending,
	}, []CreateClearinghouseUploadFileParams{{
		UUID:       uuid.New(),
		UploadUUID: uploadID,
		Filename:   "submission.json",
		Filepath:   "uploads/" + uploadID.String() + "/submission.json",
		Username:   "author",
		Submission: true,
	}}, nil)
	require.NoError(t, err)

	scanned, partial, notScanned := "scanned", "partially_scanned", "not_scanned"
	compressed := "compressed"
	findings := &api.ClearinghouseFindingsSummary{Total: 3, Emails: 2, IPAddresses: 1}
	file := func(name string) CreateClearinghouseUploadFileParams {
		return CreateClearinghouseUploadFileParams{
			UUID:       uuid.New(),
			UploadUUID: uploadID,
			Filename:   name,
			Filepath:   "uploads/" + uploadID.String() + "/" + name,
			Username:   "author",
		}
	}
	text := file("poc.sh")
	text.ScanStatus = &scanned
	text.FindingsSummary = findings
	tarball := file("poc.tar")
	tarball.ScanStatus = &partial
	tarball.FindingsSummary = &api.ClearinghouseFindingsSummary{}
	archive := file("poc.zip")
	archive.ScanStatus = &notScanned
	archive.NotScannedReason = &compressed
	created, err := uploads.CreateFiles(ctx, []CreateClearinghouseUploadFileParams{text, tarball, archive}, nil)
	require.NoError(t, err)
	require.Len(t, created, 3)
	assert.Equal(t, findings, created[0].FindingsSummary)

	files, err := uploads.ListFiles(ctx, uploadID)
	require.NoError(t, err)
	byName := map[string]ClearinghouseUploadFile{}
	for _, f := range files {
		byName[f.Filename] = f
	}

	// The submission JSON has no file scan result; its findings are on the upload.
	assert.Nil(t, byName["submission.json"].ScanStatus)
	assert.Nil(t, byName["submission.json"].NotScannedReason)
	assert.Nil(t, byName["submission.json"].FindingsSummary)

	assert.Equal(t, &scanned, byName["poc.sh"].ScanStatus)
	assert.Nil(t, byName["poc.sh"].NotScannedReason)
	assert.Equal(t, findings, byName["poc.sh"].FindingsSummary)

	assert.Equal(t, &partial, byName["poc.tar"].ScanStatus)
	assert.Equal(t, &api.ClearinghouseFindingsSummary{}, byName["poc.tar"].FindingsSummary)

	assert.Equal(t, &notScanned, byName["poc.zip"].ScanStatus)
	assert.Equal(t, &compressed, byName["poc.zip"].NotScannedReason)
	assert.Nil(t, byName["poc.zip"].FindingsSummary)

	invalid := "maybe"
	bad := file("bad.txt")
	bad.ScanStatus = &invalid
	_, err = uploads.CreateFiles(ctx, []CreateClearinghouseUploadFileParams{bad}, nil)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "23514", pgErr.Code)
}
