package backfill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	ssoEndpoint        = "https://sso.redhat.com/auth/realms/redhat-external/protocol/openid-connect/token"
	ssoAccountScope    = "openid api.iam.service_accounts"
	tokenRefreshMargin = 30 * time.Second
)

// tokenSource exchanges the console service account for a bearer token.
// It requests a new token before the current one expires.
type tokenSource struct {
	clientID     string
	clientSecret string
	tokenURL     string
	http         *http.Client
	now          func() time.Time
	mu           sync.Mutex
	access       string
	expiry       time.Time
}

func newTokenSource(clientID, clientSecret string) *tokenSource {
	return &tokenSource{
		clientID:     clientID,
		clientSecret: clientSecret,
		tokenURL:     ssoEndpoint,
		http: &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (s *tokenSource) accessToken(ctx context.Context) (string, error) {
	if s.clientID == "" {
		return "", errors.New("clients.lightwell_api.client_id is unset")
	}
	if s.clientSecret == "" {
		return "", errors.New("clients.lightwell_api.client_secret is unset")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.current()
	if s.access != "" && current.Add(tokenRefreshMargin).Before(s.expiry) {
		return s.access, nil
	}
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {s.clientID},
		"client_secret": {s.clientSecret},
		"scope":         {ssoAccountScope},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("lightwell api token: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("lightwell api token: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("lightwell api token: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("lightwell api token: HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("lightwell api token: %w", err)
	}
	if parsed.AccessToken == "" {
		return "", errors.New("lightwell api token: empty access_token")
	}
	s.access = parsed.AccessToken
	s.expiry = current
	if parsed.ExpiresIn > 0 {
		s.expiry = current.Add(time.Duration(parsed.ExpiresIn) * time.Second)
	}
	return s.access, nil
}

func (s *tokenSource) current() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}
