package backfill

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFetchVersionsJoinsFullBuildFromPurl(t *testing.T) {
	const body = `{"data":[{
		"name":"demo","group":"org.example","version":"1.2.3","release":"rhlw-00001",
		"purl":"pkg:maven/org.example/demo@1.2.3.rhlw-00001",
		"repository":"lightwell/java/remediated","ecosystem":"maven"
	}],"meta":{"count":1}}`
	versions := fetchVersionPage(t, body)
	require.Len(t, versions, 1)
	assert.Equal(t, "1.2.3.rhlw-00001", versions[0].Version)

	releases := joinReleases(&mavenSource{}, versions, []advisoryRow{
		advisory("org.example:demo", []string{"1.2.3.rhlw-00001"}, []string{"CVE-2024-11111"}),
	})
	require.Len(t, releases, 1)
	assert.Equal(t, "1.2.3.rhlw-00001", releases[0].Version)
	assert.Equal(t, "1.2.3", releases[0].BaseVersion)
	assert.Equal(t, "pkg:maven/org.example/demo@1.2.3.rhlw-00001", releases[0].Purl)
}

func TestFetchVersionsRejectsReleaseWhenPurlLacksFullBuild(t *testing.T) {
	cases := []string{
		`{"data":[{"name":"demo","group":"org.example","version":"1.2.3","release":"rhlw-00001","repository":"lightwell/java/remediated"}],"meta":{"count":1}}`,
		`{"data":[{"name":"demo","group":"org.example","version":"1.2.3","release":"rhlw-00001","purl":"pkg:maven/org.example/demo@1.2.3","repository":"lightwell/java/remediated"}],"meta":{"count":1}}`,
	}
	for _, body := range cases {
		_, err := fetchVersions(context.Background(), versionInput(t, body), catalogRow{Repository: "lightwell/java/remediated", Ecosystem: "maven"}, zerolog.Nop())
		require.ErrorContains(t, err, "full version is not in the purl")
	}
}

func TestFullBuildVersionUsesAPIVersionWhenReleaseIsEmpty(t *testing.T) {
	got, err := fullBuildVersion(api.LightwellPackageVersionResponse{Group: "org.example", Name: "demo", Version: "1.2.3"})
	require.NoError(t, err)
	assert.Equal(t, "1.2.3", got)
}

func fetchVersionPage(t *testing.T, body string) []versionRow {
	t.Helper()
	rows, err := fetchVersions(context.Background(), versionInput(t, body), catalogRow{Repository: "lightwell/java/remediated", Ecosystem: "maven"}, zerolog.Nop())
	require.NoError(t, err)
	return rows
}

func versionInput(t *testing.T, body string) Input {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	in := remediatedInput()
	in.APIURL = srv.URL
	in.tokens = readyToken()
	return in
}
