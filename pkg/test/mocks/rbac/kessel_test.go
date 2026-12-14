package rbac

import (
	"context"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/project-kessel/kessel-sdk-go/kessel/inventory/v1beta2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func principal(user string) *v1beta2.SubjectReference {
	return &v1beta2.SubjectReference{Resource: &v1beta2.ResourceReference{ResourceType: "principal", ResourceId: "redhat/" + user}}
}

func withMockKessel(t *testing.T, mock config.MockKessel) {
	orig := config.Get().Mocks.Kessel
	t.Cleanup(func() { config.Get().Mocks.Kessel = orig })
	config.Get().Mocks.Kessel = mock
}

func TestMockKesselLightwellPermissions(t *testing.T) {
	withMockKessel(t, config.MockKessel{
		UserRead:        []string{"read-user"},
		UserPermissions: map[string][]string{"lw-user": {"lightwell_packages_novel_read"}},
	})
	s := &MockKesselInventoryServiceServer{}

	check := func(user, relation string) bool {
		resp, err := s.Check(context.Background(), &v1beta2.CheckRequest{Relation: relation, Subject: principal(user)})
		require.NoError(t, err)
		return resp.GetAllowed() == v1beta2.Allowed_ALLOWED_TRUE
	}

	assert.True(t, check("lw-user", "lightwell_packages_novel_read"))
	assert.False(t, check("lw-user", "lightwell_packages_rebuilds_read"))
	assert.False(t, check("lw-user", "content_sources_repository_view"), "lightwell-only users lack the legacy permission")
	assert.True(t, check("read-user", "content_sources_repository_view"))
	assert.False(t, check("read-user", "lightwell_packages_novel_read"), "legacy users are not granted lightwell relations")
}

func TestMockKesselCheckBulk(t *testing.T) {
	withMockKessel(t, config.MockKessel{
		UserPermissions: map[string][]string{"lw-user": {"lightwell_submission_read"}},
	})
	s := &MockKesselInventoryServiceServer{}

	req := &v1beta2.CheckBulkRequest{Items: []*v1beta2.CheckBulkRequestItem{
		{Relation: "lightwell_submission_read", Subject: principal("lw-user")},
		{Relation: "lightwell_submission_upload", Subject: principal("lw-user")},
	}}
	resp, err := s.CheckBulk(context.Background(), req)
	require.NoError(t, err)
	require.Len(t, resp.GetPairs(), 2)
	assert.Equal(t, "lightwell_submission_read", resp.GetPairs()[0].GetRequest().GetRelation())
	assert.Equal(t, v1beta2.Allowed_ALLOWED_TRUE, resp.GetPairs()[0].GetItem().GetAllowed())
	assert.Equal(t, v1beta2.Allowed_ALLOWED_FALSE, resp.GetPairs()[1].GetItem().GetAllowed())
}
