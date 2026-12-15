package lightwell_content_client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenNpmPackageFileScopedPathsAndBytes(t *testing.T) {
	for _, tc := range []struct{ relative, escaped string }{
		{"@scope/package/-/package-1.0.0+rhlw.2.tgz", "@scope/package/-/package-1.0.0%2Brhlw.2.tgz"},
		{"package/-/discovered%2Bname.tgz", "package/-/discovered%252Bname.tgz"},
	} {
		t.Run(tc.relative, func(t *testing.T) {
			expected := []byte{31, 139, 0, 255, 128, 10}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/pulp-content/owner/javascript/remediated/"+tc.escaped, r.RequestURI)
				user, password, ok := r.BasicAuth()
				assert.True(t, ok)
				assert.Equal(t, "service-user", user)
				assert.Equal(t, "service-password", password)
				assert.Empty(t, r.Header.Get("X-Rh-Identity"))
				assert.Empty(t, r.Header.Get("Cookie"))
				_, _ = w.Write(expected)
			}))
			defer server.Close()
			testConfig(t, server.URL)
			opened, err := testClient(t).OpenNpmPackageFile(context.Background(), "owner", "javascript/remediated", tc.relative, nil)
			require.NoError(t, err)
			actual, err := io.ReadAll(opened.Body)
			require.NoError(t, err)
			require.NoError(t, opened.Body.Close())
			assert.Equal(t, expected, actual)
		})
	}
}
