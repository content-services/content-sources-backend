package lightwell

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/dao"
	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	"github.com/google/uuid"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/stretchr/testify/mock"
)

const clearinghouseTestDay = 24 * time.Hour

// clearinghouseTAMIdentity is a clearinghouse read user from another org, without the
// clearinghouse customer feature.
func clearinghouseTAMIdentity() identity.XRHID {
	tam := test_handler.MockIdentity
	tam.Identity.OrgID = "tam-org"
	tam.Identity.Internal.OrgID = "tam-org"
	user := *test_handler.MockIdentity.Identity.User
	user.Username = "tam"
	tam.Identity.User = &user
	return tam
}

func (s *ClearinghouseSuite) TestStaleSubmissionHiddenFromReaders() {
	s.enableClearinghouse()
	s.allowClearinghouseTAM("tam")
	id := uuid.New()
	upload := clearinghouseUpload(id, api.ClearinghouseSubmissionStatusStale)
	upload.CreatedAt = time.Now().UTC().Add(-46 * clearinghouseTestDay)
	s.reg.ClearinghouseUpload.On("Get", mock.Anything, id).Return(upload, nil)
	s.reg.ClearinghouseUpload.On("ListFiles", mock.Anything, id).Return([]dao.ClearinghouseUploadFile{}, nil)

	tam := clearinghouseTAMIdentity()
	base := "/clearinghouse/submissions/" + id.String()
	for _, req := range []*http.Request{
		clearinghouseRequestAs(s.T(), http.MethodGet, base, tam),
		clearinghouseRequestAs(s.T(), http.MethodGet, base+"/packages", tam),
		clearinghouseRequestAs(s.T(), http.MethodGet, base+"/archive", tam),
		clearinghouseRequestAs(s.T(), http.MethodPost, base+"/process", tam),
	} {
		code, body := s.serve(req)
		s.Equal(http.StatusNotFound, code, req.URL.Path+": "+string(body))
	}

	// The customer still sees their stale submission, but cannot change it.
	code, body := s.serve(clearinghouseRequest(s.T(), http.MethodGet, base))
	s.Require().Equal(http.StatusOK, code, string(body))
	var fetched api.ClearinghouseSubmissionWithCID
	s.Require().NoError(json.Unmarshal(body, &fetched))
	s.Equal(api.ClearinghouseSubmissionStatusStale, fetched.Status)
	s.Nil(fetched.Retention.StaleAt)
	s.WithinDuration(upload.CreatedAt.Add(52*clearinghouseTestDay), fetched.Retention.FilesDeletionAt, time.Second)
	s.WithinDuration(upload.CreatedAt.Add(90*clearinghouseTestDay), fetched.Retention.ExpiresAt, time.Second)
	s.Require().NotNil(fetched.Retention.Warning)
	s.Equal(api.ClearinghouseRetentionWarningLevelCritical, fetched.Retention.Warning.Level)
	s.Equal(api.ClearinghouseRetentionWarningReasonFilesDeletion, fetched.Retention.Warning.Reason)
	s.Equal(6, fetched.Retention.Warning.DaysRemaining)
	s.False(fetched.CanSubmit)
	s.False(fetched.CanDelete)
	s.False(fetched.CanAddReproducers)

	code, body = s.serve(clearinghouseRequest(s.T(), http.MethodPost, base+"/submit"))
	s.Equal(http.StatusConflict, code, string(body))
	s.Contains(string(body), "not submitted within 45 days")
}

func (s *ClearinghouseSuite) TestListHidesStaleFromReaders() {
	s.allowClearinghouseTAM("tam")
	s.reg.ClearinghouseUpload.On("List", mock.Anything, mock.MatchedBy(func(params dao.ListClearinghouseUploadsParams) bool {
		return params.RestrictOrgIDs && params.HideCustomerOnly && params.CustomerOrgID == nil
	})).Return([]dao.ClearinghouseUpload{}, nil).Once()
	s.reg.ClearinghouseUpload.On("Count", mock.Anything, mock.MatchedBy(func(params dao.ListClearinghouseUploadsParams) bool {
		return params.RestrictOrgIDs && params.HideCustomerOnly && params.CustomerOrgID == nil
	})).Return(int64(0), nil).Once()
	s.reg.ClearinghouseUpload.On("ListFilesByUploads", mock.Anything, mock.Anything).Return([]dao.ClearinghouseUploadFile{}, nil).Maybe()

	code, body := s.serve(clearinghouseRequestAs(s.T(), http.MethodGet, "/clearinghouse/submissions", clearinghouseTAMIdentity()))
	s.Require().Equal(http.StatusOK, code, string(body))
}

func (s *ClearinghouseSuite) TestExpiredPendingSubmissionIsClosed() {
	s.enableClearinghouse()
	id := uuid.New()
	// Past the submit window but not yet marked stale by the cleanup job.
	upload := clearinghouseUpload(id, api.ClearinghouseSubmissionStatusPending)
	upload.CreatedAt = time.Now().UTC().Add(-46 * clearinghouseTestDay)
	s.reg.ClearinghouseUpload.On("Get", mock.Anything, id).Return(upload, nil)
	s.reg.ClearinghouseUpload.On("ListFiles", mock.Anything, id).Return([]dao.ClearinghouseUploadFile{}, nil)

	base := "/clearinghouse/submissions/" + id.String()
	code, body := s.serve(clearinghouseRequest(s.T(), http.MethodPost, base+"/submit"))
	s.Equal(http.StatusConflict, code, string(body))
	s.Contains(string(body), "not submitted within 45 days")

	code, body = s.serve(clearinghouseUploadRequest(s.T(), http.MethodPost, base+"/files", "files", map[string]string{"late.txt": "nope"}))
	s.Equal(http.StatusConflict, code, string(body))
	s.Contains(string(body), "not submitted within 45 days")

	code, body = s.serve(clearinghouseRequest(s.T(), http.MethodGet, base))
	s.Require().Equal(http.StatusOK, code, string(body))
	var fetched api.ClearinghouseSubmissionWithCID
	s.Require().NoError(json.Unmarshal(body, &fetched))
	s.Require().NotNil(fetched.Retention.StaleAt)
	s.WithinDuration(upload.CreatedAt.Add(45*clearinghouseTestDay), *fetched.Retention.StaleAt, time.Second)
	s.Require().NotNil(fetched.Retention.Warning)
	s.Equal(api.ClearinghouseRetentionWarningReasonSubmitDeadline, fetched.Retention.Warning.Reason)
	s.Equal(0, fetched.Retention.Warning.DaysRemaining)
	s.False(fetched.CanSubmit)
}

func (s *ClearinghouseSuite) TestAddFilesExpiredInStore() {
	s.enableClearinghouse()
	id := uuid.New()
	s.reg.ClearinghouseUpload.On("Get", mock.Anything, id).Return(clearinghouseUpload(id, api.ClearinghouseSubmissionStatusPending), nil)
	s.reg.ClearinghouseUpload.On("CreateFiles", mock.Anything, mock.Anything, mock.Anything).
		Return(nil, dao.ErrClearinghouseSubmissionExpired).Once()

	code, body := s.serve(clearinghouseUploadRequest(s.T(), http.MethodPost, "/clearinghouse/submissions/"+id.String()+"/files", "files", map[string]string{"late.txt": "nope"}))
	s.Equal(http.StatusConflict, code, string(body))
	s.Contains(string(body), "not submitted within 45 days")
}

func (s *ClearinghouseSuite) TestDeletedSubmission() {
	s.allowClearinghouseTAM("tam")
	id := uuid.New()
	upload := clearinghouseUpload(id, api.ClearinghouseSubmissionStatusDeleted)
	submittedAt := upload.CreatedAt.Add(-19 * clearinghouseTestDay)
	processedAt := upload.CreatedAt.Add(-8 * clearinghouseTestDay)
	deletedAt := time.Now().UTC()
	upload.CreatedAt = upload.CreatedAt.Add(-20 * clearinghouseTestDay)
	upload.SubmittedAt = &submittedAt
	upload.ProcessedAt = &processedAt
	upload.DeletedAt = &deletedAt
	s.reg.ClearinghouseUpload.On("Get", mock.Anything, id).Return(func(context.Context, uuid.UUID) (dao.ClearinghouseUpload, error) {
		return upload, nil
	})
	s.reg.ClearinghouseUpload.On("ListFiles", mock.Anything, id).Return([]dao.ClearinghouseUploadFile{}, nil)

	tam := clearinghouseTAMIdentity()
	base := "/clearinghouse/submissions/" + id.String()
	code, body := s.serve(clearinghouseRequestAs(s.T(), http.MethodGet, base, tam))
	s.Require().Equal(http.StatusOK, code, string(body))
	var fetched api.ClearinghouseSubmissionWithCID
	s.Require().NoError(json.Unmarshal(body, &fetched))
	s.Equal(api.ClearinghouseSubmissionStatusDeleted, fetched.Status)
	s.NotNil(fetched.ProcessedAt, "processed_at shows how far the submission got")
	s.Require().NotNil(fetched.Retention.DeletedAt)
	s.WithinDuration(deletedAt, *fetched.Retention.DeletedAt, time.Second)
	s.WithinDuration(deletedAt, fetched.Retention.FilesDeletionAt, time.Second)
	s.Nil(fetched.Retention.Warning)
	s.Empty(fetched.Files)
	s.False(fetched.CanDownload)
	s.False(fetched.CanProcess)

	for _, path := range []string{base + "/archive", base + "/submission"} {
		code, body = s.serve(clearinghouseRequestAs(s.T(), http.MethodGet, path, tam))
		s.Equal(http.StatusConflict, code, path+": "+string(body))
		s.Contains(string(body), "files have been deleted")
	}

	// A deleted submission that was never submitted is only visible to the customer.
	upload.SubmittedAt = nil
	upload.ProcessedAt = nil
	code, body = s.serve(clearinghouseRequestAs(s.T(), http.MethodGet, base, tam))
	s.Equal(http.StatusNotFound, code, string(body))
}
