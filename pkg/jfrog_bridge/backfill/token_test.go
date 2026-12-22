package backfill

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAccessTokenExchangesAndReuses(t *testing.T) {
	var calls atomic.Int32
	sso := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		require.Equal(t, http.MethodPost, r.Method)
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		form, err := url.ParseQuery(string(body))
		require.NoError(t, err)
		assert.Equal(t, "client_credentials", form.Get("grant_type"))
		assert.Equal(t, "client-id", form.Get("client_id"))
		assert.Equal(t, "client-secret", form.Get("client_secret"))
		assert.Equal(t, ssoAccountScope, form.Get("scope"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"access-1","expires_in":900,"token_type":"Bearer"}`))
	}))
	t.Cleanup(sso.Close)

	src := testTokenSource(t, sso.URL, "client-id", "client-secret")
	now := time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	src.now = func() time.Time { return now }

	first, err := src.accessToken(context.Background())
	require.NoError(t, err)
	second, err := src.accessToken(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "access-1", first)
	assert.Equal(t, first, second)
	assert.Equal(t, int32(1), calls.Load())
}

func TestAccessTokenRefreshesBeforeExpiry(t *testing.T) {
	var calls atomic.Int32
	sso := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		_, _ = w.Write([]byte(`{"access_token":"access-` + string(rune('0'+n)) + `","expires_in":60}`))
	}))
	t.Cleanup(sso.Close)

	src := testTokenSource(t, sso.URL, "client-id", "client-secret")
	now := time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	src.now = func() time.Time { return now }

	first, err := src.accessToken(context.Background())
	require.NoError(t, err)
	now = now.Add(31 * time.Second)
	second, err := src.accessToken(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "access-1", first)
	assert.Equal(t, "access-2", second)
	assert.Equal(t, int32(2), calls.Load())
}

func TestAccessTokenMissingAccountDoesNotCallSSO(t *testing.T) {
	src := testTokenSource(t, "https://sso.test/token", "", "secret")
	src.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("sso called")
		return nil, nil
	})}
	_, err := src.accessToken(context.Background())
	require.ErrorContains(t, err, "clients.lightwell_api.client_id is unset")
}

func TestAccessTokenHTTPErrorOmitsSecret(t *testing.T) {
	sso := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "invalid_client", http.StatusUnauthorized)
	}))
	t.Cleanup(sso.Close)
	src := testTokenSource(t, sso.URL, "client-id", "client-secret")
	_, err := src.accessToken(context.Background())
	require.ErrorContains(t, err, "HTTP 401")
	assert.NotContains(t, err.Error(), "client-secret")
}

func TestAPIRequestUsesExchangedToken(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer access-1", r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"data":[{"repository":"lightwell/java/remediated"}],"meta":{"count":1}}`))
	}))
	t.Cleanup(apiSrv.Close)
	now := time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	client := &apiClient{
		base: apiSrv.URL,
		tokens: &tokenSource{
			clientID:     "client-id",
			clientSecret: "client-secret",
			access:       "access-1",
			expiry:       now.Add(time.Hour),
			now:          func() time.Time { return now },
		},
		http: apiSrv.Client(),
	}
	body, err := client.get(context.Background(), "package_versions", url.Values{})
	require.NoError(t, err)
	assert.Contains(t, string(body), "lightwell/java/remediated")
}

func testTokenSource(t *testing.T, tokenURL, clientID, clientSecret string) *tokenSource {
	t.Helper()
	src := newTokenSource(clientID, clientSecret)
	src.tokenURL = tokenURL
	return src
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
