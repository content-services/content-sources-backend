package rbac

import (
	"context"
	"errors"
	"testing"

	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubKesselClient answers checks from fixed data and records bulk calls.
type stubKesselClient struct {
	workspaceErr error
	readAllowed  map[string]bool
	readErr      error
	bulkAllowed  map[string]bool
	bulkErr      error
	bulkCalls    [][]string
}

func (s *stubKesselClient) GetDefaultWorkspaceID(_ context.Context, _ string) (string, int, error) {
	if s.workspaceErr != nil {
		return "", 500, s.workspaceErr
	}
	return "workspace-1", 200, nil
}

func (s *stubKesselClient) CheckRead(_ context.Context, _ string, permission string) (bool, error) {
	return s.readAllowed[permission], s.readErr
}

func (s *stubKesselClient) CheckWrite(_ context.Context, _ string, _ string) (bool, error) {
	return false, nil
}

func (s *stubKesselClient) CheckBulk(_ context.Context, _ string, relations []string) (map[string]bool, error) {
	s.bulkCalls = append(s.bulkCalls, relations)
	if s.bulkErr != nil {
		return nil, s.bulkErr
	}
	result := map[string]bool{}
	for _, r := range relations {
		result[r] = s.bulkAllowed[r]
	}
	return result, nil
}

func kesselTestContext() context.Context {
	return identity.WithIdentity(context.Background(), test_handler.MockIdentity)
}

func TestResolveLightwellAccessLegacySkipsBulkCheck(t *testing.T) {
	stub := &stubKesselClient{readAllowed: map[string]bool{"content_sources_repository_view": true}}
	k := &KesselClientWrapper{kesselClient: stub}

	access, err := k.ResolveLightwellAccess(kesselTestContext())
	require.NoError(t, err)
	assert.True(t, access.Legacy)
	assert.Empty(t, stub.bulkCalls, "legacy callers must not pay for a bulk check")
}

func TestResolveLightwellAccessChecksAllLightwellRelations(t *testing.T) {
	stub := &stubKesselClient{bulkAllowed: map[string]bool{
		"lightwell_packages_rebuilds_read":  true,
		"lightwell_packages_backports_read": true,
	}}
	k := &KesselClientWrapper{kesselClient: stub}

	access, err := k.ResolveLightwellAccess(kesselTestContext())
	require.NoError(t, err)
	assert.False(t, access.Legacy)
	assert.Equal(t, []string{SecurityLevelValidated, SecurityLevelRemediated}, access.SecurityLevels)
	assert.True(t, access.Lens)
	assert.False(t, access.SubmissionRead)
	require.Len(t, stub.bulkCalls, 1)
	assert.ElementsMatch(t, []string{
		"lightwell_packages_rebuilds_read",
		"lightwell_packages_backports_read",
		"lightwell_packages_novel_read",
		"lightwell_submission_read",
		"lightwell_submission_upload",
	}, stub.bulkCalls[0])
}

func TestResolveLightwellAccessNoPermissions(t *testing.T) {
	k := &KesselClientWrapper{kesselClient: &stubKesselClient{}}

	access, err := k.ResolveLightwellAccess(kesselTestContext())
	require.NoError(t, err)
	assert.False(t, LightwellAny(access))
}

func TestResolveLightwellAccessErrors(t *testing.T) {
	tests := map[string]*stubKesselClient{
		"workspace": {workspaceErr: errors.New("workspace down")},
		"legacy":    {readErr: errors.New("check failed")},
		"bulk":      {bulkErr: errors.New("bulk failed")},
	}
	for name, stub := range tests {
		t.Run(name, func(t *testing.T) {
			k := &KesselClientWrapper{kesselClient: stub}
			_, err := k.ResolveLightwellAccess(kesselTestContext())
			assert.Error(t, err)
		})
	}
}

func TestResolveLightwellAccessRequiresIdentity(t *testing.T) {
	k := &KesselClientWrapper{kesselClient: &stubKesselClient{}}
	_, err := k.ResolveLightwellAccess(context.Background())
	assert.Error(t, err)
}
