package lightwell

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/test"
	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type LightwellFeaturesSuite struct {
	LightwellSuite
	savedFeatures config.FeatureSet
	savedMapping  config.ClearinghouseMapping
}

func TestLightwellFeaturesSuite(t *testing.T) {
	suite.Run(t, new(LightwellFeaturesSuite))
}

func (s *LightwellFeaturesSuite) SetupTest() {
	s.LightwellSuite.SetupTest()
	s.savedFeatures = config.Get().Features
	s.savedMapping = config.Get().Clients.Lightwell.ClearinghouseMapping
}

func (s *LightwellFeaturesSuite) TearDownTest() {
	config.Get().Features = s.savedFeatures
	config.Get().Clients.Lightwell.ClearinghouseMapping = s.savedMapping
}

func (s *LightwellFeaturesSuite) listFeatures() api.FeatureSet {
	t := s.T()
	req := httptest.NewRequest(http.MethodGet, LightwellAPIPath+"/features/", nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := s.serveRouter(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code, string(body))

	var set api.FeatureSet
	require.NoError(t, json.Unmarshal(body, &set))
	return set
}

// enableLensViaEntitlement makes lightwelllens access depend only on the
// org's lightwell-network entitlement from the feature service.
func (s *LightwellFeaturesSuite) enableLensViaEntitlement() {
	entitled := []string{"lightwell-network"}
	noOrgs := []string{}
	config.Get().Features.LightwellLens = config.Feature{Enabled: true, Organizations: &noOrgs}
	config.Get().Features.LightwellLensInternalEntitledFeatures = &entitled
}

func (s *LightwellFeaturesSuite) TestOnlyLightwellFeatures() {
	s.enableLensViaEntitlement()
	config.Get().Clients.Lightwell.ClearinghouseMapping = config.ParseClearinghouseMappings(`{}`, `{}`)
	s.fsClient.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
		Return([]string{}, nil).Maybe()

	set := s.listFeatures()

	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	assert.ElementsMatch(s.T(), []string{
		"network", "store_uploads", "lens_coverage_tracking", "notifications", "terms",
		"clearinghouse", "clearinghouse_read", "beacon",
	}, keys)
}

func (s *LightwellFeaturesSuite) TestClearinghouseRead() {
	s.enableLensViaEntitlement()
	config.Get().Clients.Lightwell.ClearinghouseMapping = config.ParseClearinghouseMappings(
		`{"CID-00000":["some-other-org"]}`, `{"CID-00000":["user"]}`)
	s.fsClient.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
		Return([]string{}, nil)

	set := s.listFeatures()

	assert.Equal(s.T(), api.Feature{Enabled: false, Accessible: false}, set["clearinghouse"])
	assert.Equal(s.T(), api.Feature{Enabled: true, Accessible: true}, set["clearinghouse_read"])
	assert.Equal(s.T(), api.Feature{Enabled: true, Accessible: true}, set["beacon"])
}

func (s *LightwellFeaturesSuite) TestConfiguredFeatures() {
	s.enableLensViaEntitlement()
	config.Get().Features.LightwellTerms = config.Feature{Enabled: true}
	config.Get().Features.LightwellNotifications = config.Feature{Enabled: false}
	config.Get().Clients.Lightwell.ClearinghouseMapping = config.ParseClearinghouseMappings(`{}`, `{}`)
	s.fsClient.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
		Return([]string{}, nil).Maybe()

	set := s.listFeatures()

	assert.Equal(s.T(), api.Feature{Enabled: true, Accessible: true}, set["terms"])
	assert.Equal(s.T(), api.Feature{Enabled: false, Accessible: false}, set["notifications"])
}

func (s *LightwellFeaturesSuite) TestNotEntitled() {
	s.enableLensViaEntitlement()
	config.Get().Clients.Lightwell.ClearinghouseMapping = config.ParseClearinghouseMappings(`{}`, `{}`)
	s.fsClient.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
		Return([]string{"RHEL-OS-x86_64"}, nil)

	set := s.listFeatures()

	assert.Equal(s.T(), api.Feature{Enabled: true, Accessible: false}, set["network"])
	assert.Equal(s.T(), api.Feature{Enabled: false, Accessible: false}, set["clearinghouse"])
}

func (s *LightwellFeaturesSuite) TestNetworkOnly() {
	s.enableLensViaEntitlement()
	config.Get().Clients.Lightwell.ClearinghouseMapping = config.ParseClearinghouseMappings(`{}`, `{}`)
	s.fsClient.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
		Return([]string{"lightwell-network"}, nil)

	set := s.listFeatures()

	assert.Equal(s.T(), api.Feature{Enabled: true, Accessible: true}, set["network"])
	assert.Equal(s.T(), api.Feature{Enabled: false, Accessible: false}, set["clearinghouse"])
}

func (s *LightwellFeaturesSuite) TestClearinghouse() {
	s.enableLensViaEntitlement()
	config.Get().Clients.Lightwell.ClearinghouseMapping = config.ParseClearinghouseMappings(
		`{"CID-00000":["`+test_handler.MockOrgId+`"]}`, `{}`)
	s.fsClient.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
		Return([]string{"lightwell-network"}, nil)

	set := s.listFeatures()

	assert.Equal(s.T(), api.Feature{Enabled: true, Accessible: true}, set["network"])
	assert.Equal(s.T(), api.Feature{Enabled: true, Accessible: true}, set["clearinghouse"])
	assert.Equal(s.T(), api.Feature{Enabled: false, Accessible: false}, set["clearinghouse_read"])
}
