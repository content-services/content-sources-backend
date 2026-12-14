package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPythonPackageFilesFollowHTTPPaginationLinks(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		for _, version := range []struct{ path, value string }{
			{path: "3.0.1%2Brhlw.2", value: "3.0.1+rhlw.2"},
			{path: "3.0.1%252Brhlw.2", value: "3.0.1%2Brhlw.2"},
		} {
			for _, tc := range []struct {
				query         string
				limit, offset int
				names         []string
			}{
				{query: "limit=1&sort_by=filename:desc", limit: 1, names: []string{"c.whl", "b.tar.gz", "A.whl"}},
				{query: "limit=-1&offset=0&sort_by=filename:asc", limit: -1, names: []string{"A.whl", "b.tar.gz", "c.whl"}},
				{query: "limit=-1&offset=1&sort_by=filename:asc", limit: -1, offset: 1, names: []string{"b.tar.gz", "c.whl"}},
				{query: "limit=-2&offset=-3&sort_by=filename:asc", limit: -2, offset: -3, names: []string{"A.whl", "b.tar.gz", "c.whl"}},
				{query: "limit=-1&offset=9&sort_by=filename:asc", limit: -1, offset: 9, names: []string{}},
			} {
				t.Run(prefix+"/"+version.path+"/"+tc.query, func(t *testing.T) {
					path := prefix + "/repositories/" + downloadRepoUUID + "/python_packages/Lightwell__Fixture/" + version.path + "/files"
					query, err := url.ParseQuery(tc.query)
					require.NoError(t, err)
					query.Del("offset")
					fetch := func(link string) api.PythonPackageFileCollectionResponse {
						t.Helper()
						u, err := url.Parse(link)
						require.NoError(t, err)
						require.Empty(t, u.Host)
						require.Equal(t, path, u.EscapedPath())
						linkQuery := u.Query()
						linkQuery.Del("offset")
						assert.Equal(t, query, linkQuery)
						// Use fresh inventory for each request because descending
						// sorting reverses the returned slice in place.
						files := []zest.PythonPythonPackageContentResponse{
							{Filename: zest.PtrString("A.whl")},
							{Filename: zest.PtrString("b.tar.gz")},
							{Filename: zest.PtrString("c.whl")},
						}
						router := downloadHTTPRouter(t, nil, files, version.value, true)
						req := httptest.NewRequest(http.MethodGet, link, nil)
						req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))
						rr := httptest.NewRecorder()
						router.ServeHTTP(rr, req)
						require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
						var response api.PythonPackageFileCollectionResponse
						require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &response))
						assert.Equal(t, int64(3), response.Meta.Count)
						assert.Equal(t, tc.limit, response.Meta.Limit)
						return response
					}
					response := fetch(path + "?" + tc.query)
					initial := response
					assert.Equal(t, tc.offset, initial.Meta.Offset)
					names := make([]string, 0)
					for pages := 0; ; pages++ {
						require.Less(t, pages, 3, "following next must terminate without repeating files")
						for _, file := range response.Data {
							names = append(names, file.Filename)
						}
						if response.Links.Next == "" {
							break
						}
						response = fetch(response.Links.Next)
					}
					assert.Equal(t, tc.names, names)
					if tc.limit > 0 {
						return
					}
					assert.Empty(t, initial.Links.Next)
					require.NotEmpty(t, initial.Links.First)
					assert.Equal(t, initial.Links.First, initial.Links.Last)
					recoveryLinks := []string{initial.Links.First}
					if tc.offset > 0 {
						require.Equal(t, initial.Links.First, initial.Links.Prev)
						recoveryLinks = append(recoveryLinks, initial.Links.Prev)
					} else {
						assert.Empty(t, initial.Links.Prev)
					}
					for _, link := range recoveryLinks {
						complete := fetch(link)
						completeNames := make([]string, 0, len(complete.Data))
						for _, file := range complete.Data {
							completeNames = append(completeNames, file.Filename)
						}
						assert.Equal(t, []string{"A.whl", "b.tar.gz", "c.whl"}, completeNames)
						assert.Zero(t, complete.Meta.Offset)
						assert.Empty(t, complete.Links.Next)
						assert.Empty(t, complete.Links.Prev)
					}
				})
			}
		}
	}
}
