// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package anthropic

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic/anthropictest"
)

// clock is a settable clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// identity is the provider's identity token file in a test.
type identity struct {
	t    *testing.T
	path string
}

func newIdentity(t *testing.T, token string) *identity {
	t.Helper()
	id := &identity{t: t, path: filepath.Join(t.TempDir(), "token")}
	id.rotate(token)
	return id
}

// rotate replaces the token, as the kubelet does.
func (id *identity) rotate(token string) {
	id.t.Helper()
	if err := os.WriteFile(id.path, []byte(token+"\n"), 0o600); err != nil {
		id.t.Fatal(err)
	}
}

func testFederation() Federation {
	return Federation{OrganizationID: anthropictest.OrganizationID, FederationRuleID: anthropictest.FederationRuleID}
}

// newTestClient returns a client of the fake, its clock and its identity.
func newTestClient(t *testing.T, srv *anthropictest.Server) (*Client, *clock, *identity) {
	t.Helper()
	clk := newClock()
	id := newIdentity(t, "identity-token-1")
	pool, err := NewPool(Settings{BaseURL: srv.URL, IdentityTokenFile: id.path, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	return pool.Client("default", testFederation()), clk, id
}

func TestParseFederation(t *testing.T) {
	want := Federation{OrganizationID: "org-uuid", FederationRuleID: "fdrl_1", ServiceAccountID: "svac_1", WorkspaceID: "wrkspc_1"}
	cases := map[string]struct {
		data    map[string][]byte
		key     string
		want    Federation
		wantErr string
	}{
		"JSONUnderKey": {
			data: map[string][]byte{"federation": []byte(`{"organizationId":"org-uuid","federationRuleId":"fdrl_1","serviceAccountId":"svac_1","workspaceId":"wrkspc_1"}`)},
			key:  "federation",
			want: want,
		},
		"OneKeyEach": {
			data: map[string][]byte{KeyOrganizationID: []byte("org-uuid\n"), KeyFederationRuleID: []byte(" fdrl_1"), KeyServiceAccountID: []byte("svac_1"), KeyWorkspaceID: []byte("wrkspc_1")},
			want: want,
		},
		"OptionalLeftOut": {
			data: map[string][]byte{KeyOrganizationID: []byte("org-uuid"), KeyFederationRuleID: []byte("fdrl_1")},
			want: Federation{OrganizationID: "org-uuid", FederationRuleID: "fdrl_1"},
		},
		"TokenPathKeyRefused": {
			data:    map[string][]byte{KeyOrganizationID: []byte("org-uuid"), KeyFederationRuleID: []byte("fdrl_1"), "identityTokenFile": []byte("/etc/other/token")},
			wantErr: `unknown key "identityTokenFile"`,
		},
		"TokenPathInJSONRefused": {
			data:    map[string][]byte{"f": []byte(`{"organizationId":"org-uuid","federationRuleId":"fdrl_1","identityTokenFile":"/etc/other/token"}`)},
			key:     "f",
			wantErr: "unknown field",
		},
		"BaseURLKeyRefused": {
			data:    map[string][]byte{KeyOrganizationID: []byte("org-uuid"), KeyFederationRuleID: []byte("fdrl_1"), "baseURL": []byte("https://attacker.example")},
			wantErr: `unknown key "baseURL"`,
		},
		"BaseURLInJSONRefused": {
			data:    map[string][]byte{"f": []byte(`{"organizationId":"org-uuid","federationRuleId":"fdrl_1","baseURL":"https://attacker.example"}`)},
			key:     "f",
			wantErr: "unknown field",
		},
		"MissingKey": {
			data:    map[string][]byte{},
			key:     "f",
			wantErr: `no key "f"`,
		},
		"MissingOrganization": {
			data:    map[string][]byte{KeyFederationRuleID: []byte("fdrl_1")},
			wantErr: "need organizationId",
		},
		"NotARuleID": {
			data:    map[string][]byte{KeyOrganizationID: []byte("org-uuid"), KeyFederationRuleID: []byte("svac_1")},
			wantErr: "need federationRuleId",
		},
		"NotAServiceAccountID": {
			data:    map[string][]byte{KeyOrganizationID: []byte("org-uuid"), KeyFederationRuleID: []byte("fdrl_1"), KeyServiceAccountID: []byte("x")},
			wantErr: "serviceAccountId must be",
		},
		"NotAWorkspaceID": {
			data:    map[string][]byte{KeyOrganizationID: []byte("org-uuid"), KeyFederationRuleID: []byte("fdrl_1"), KeyWorkspaceID: []byte("default")},
			wantErr: "workspaceId must be",
		},
		"TwoJSONValues": {
			data:    map[string][]byte{"f": []byte(`{"organizationId":"org-uuid","federationRuleId":"fdrl_1"} {}`)},
			key:     "f",
			wantErr: "more than one JSON value",
		},
		"InvalidJSONIsNotQuoted": {
			data:    map[string][]byte{"f": []byte(`{"organizationId": s3cr3t`)},
			key:     "f",
			wantErr: "invalid JSON at offset",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ParseFederation(tc.data, tc.key)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ParseFederation() error = %v, want one containing %q", err, tc.wantErr)
				}
				if strings.Contains(err.Error(), "s3cr3t") {
					t.Fatalf("ParseFederation() error quotes the input: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseFederation() error = %v", err)
			}
			if got != tc.want {
				t.Fatalf("ParseFederation() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestFederationHasNoPathOrURL pins that nothing a Secret writer controls
// can choose the identity token file or the API base URL: the federation
// settings are exactly these four IDs.
func TestFederationHasNoPathOrURL(t *testing.T) {
	ft := reflect.TypeFor[Federation]()
	got := make([]string, 0, ft.NumField())
	for i := range ft.NumField() {
		got = append(got, ft.Field(i).Tag.Get("json"))
	}
	want := []string{"organizationId", "federationRuleId", "serviceAccountId,omitempty", "workspaceId,omitempty"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Federation fields = %v, want %v", got, want)
	}
}

func TestSettingsBaseURL(t *testing.T) {
	for base, ok := range map[string]bool{
		"":                          true,
		"https://api.anthropic.com": true,
		"http://127.0.0.1:8080":     true,
		"http://localhost:8080":     true,
		"http://api.anthropic.com":  false,
		"ftp://api.anthropic.com":   false,
	} {
		_, err := NewPool(Settings{BaseURL: base})
		if (err == nil) != ok {
			t.Errorf("NewPool(BaseURL: %q) error = %v, want ok = %v", base, err, ok)
		}
	}
}

func TestTokenCachedUntilRefresh(t *testing.T) {
	srv := anthropictest.New(t)
	c, clk, id := newTestClient(t, srv)
	ctx := context.Background()

	first, err := c.tokens.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := c.tokens.Token(ctx); again != first || len(srv.ExchangesSoFar()) != 1 {
		t.Fatalf("second Token() = %q after %d exchanges, want the cached %q after 1", again, len(srv.ExchangesSoFar()), first)
	}

	// Within the refresh margin, but the kubelet has not rotated the
	// identity token yet: keep using the still valid access token rather
	// than presenting the same identity token again.
	clk.Add(time.Hour - time.Minute)
	if got, err := c.tokens.Token(ctx); err != nil || got != first || len(srv.ExchangesSoFar()) != 1 {
		t.Fatalf("Token() near expiry = %q, %v after %d exchanges, want the cached token without an exchange", got, err, len(srv.ExchangesSoFar()))
	}

	// Once rotated, the next call exchanges the new identity token.
	id.rotate("identity-token-2")
	second, err := c.tokens.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second == first || len(srv.ExchangesSoFar()) != 2 || srv.ExchangesSoFar()[1].Assertion != "identity-token-2" {
		t.Fatalf("Token() after rotation = %q with exchanges %+v, want a new token for identity-token-2", second, srv.ExchangesSoFar())
	}
}

func TestTokenExpiredWithoutRotation(t *testing.T) {
	srv := anthropictest.New(t)
	c, clk, _ := newTestClient(t, srv)
	ctx := context.Background()
	if _, err := c.tokens.Token(ctx); err != nil {
		t.Fatal(err)
	}
	clk.Add(time.Hour)
	_, err := c.tokens.Token(ctx)
	if !errors.Is(err, ErrIdentityTokenNotRotated) {
		t.Fatalf("Token() after expiry without rotation error = %v, want ErrIdentityTokenNotRotated", err)
	}
	if len(srv.ExchangesSoFar()) != 1 {
		t.Fatalf("the identity token was presented %d times, want once", len(srv.ExchangesSoFar()))
	}
}

func TestTokenExchangeSendsFederationSettings(t *testing.T) {
	srv := anthropictest.New(t)
	clk := newClock()
	id := newIdentity(t, "identity-token-1")
	fed := testFederation()
	fed.ServiceAccountID, fed.WorkspaceID = "svac_provider", "wrkspc_admin"
	pool, err := NewPool(Settings{BaseURL: srv.URL, IdentityTokenFile: id.path, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Client("default", fed).tokens.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := anthropictest.Exchange{
		Assertion: "identity-token-1", GrantType: anthropictest.JWTBearer, FederationRuleID: fed.FederationRuleID,
		OrganizationID: fed.OrganizationID, ServiceAccountID: "svac_provider", WorkspaceID: "wrkspc_admin",
	}
	if len(srv.ExchangesSoFar()) != 1 || srv.ExchangesSoFar()[0] != want {
		t.Fatalf("exchanges = %+v, want [%+v]", srv.ExchangesSoFar(), want)
	}
}

func TestTokenNotReplayedAfter401(t *testing.T) {
	srv := anthropictest.New(t)
	c, _, id := newTestClient(t, srv)
	ctx := context.Background()
	if _, err := c.OrganizationID(ctx); err != nil {
		t.Fatal(err)
	}

	// Anthropic stops accepting the access token: the client drops it, and
	// must not present the identity token it already exchanged.
	srv.RevokeTokens()
	if _, err := c.GetWorkspace(ctx, anthropictest.DefaultWorkspaceID); !IsUnauthorized(err) {
		t.Fatalf("GetWorkspace() with a revoked token error = %v, want a 401", err)
	}
	_, err := c.GetWorkspace(ctx, anthropictest.DefaultWorkspaceID)
	if !errors.Is(err, ErrIdentityTokenNotRotated) {
		t.Fatalf("GetWorkspace() before rotation error = %v, want ErrIdentityTokenNotRotated", err)
	}
	if len(srv.ExchangesSoFar()) != 1 {
		t.Fatalf("the identity token was presented %d times, want once", len(srv.ExchangesSoFar()))
	}

	id.rotate("identity-token-2")
	if _, err := c.GetWorkspace(ctx, anthropictest.DefaultWorkspaceID); err != nil {
		t.Fatalf("GetWorkspace() after rotation error = %v", err)
	}
	if len(srv.ExchangesSoFar()) != 2 {
		t.Fatalf("exchanges = %d, want 2", len(srv.ExchangesSoFar()))
	}
}

func TestTokenSharedIdentityAcrossConfigs(t *testing.T) {
	srv := anthropictest.New(t)
	clk := newClock()
	id := newIdentity(t, "identity-token-1")
	pool, err := NewPool(Settings{BaseURL: srv.URL, IdentityTokenFile: id.path, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := pool.Client("a", testFederation()).tokens.Token(ctx); err != nil {
		t.Fatal(err)
	}
	// A second config reads the same identity token, which Anthropic
	// accepts only once: it waits for the rotation instead of replaying it.
	other := testFederation()
	other.WorkspaceID = "wrkspc_other"
	if _, err := pool.Client("b", other).tokens.Token(ctx); !errors.Is(err, ErrIdentityTokenNotRotated) {
		t.Fatalf("second config Token() error = %v, want ErrIdentityTokenNotRotated", err)
	}
	if len(srv.ExchangesSoFar()) != 1 {
		t.Fatalf("the identity token was presented %d times, want once", len(srv.ExchangesSoFar()))
	}
}

func TestTokenIdentityPerOrganization(t *testing.T) {
	srv := anthropictest.New(t)
	clk := newClock()
	id := newIdentity(t, "identity-token-1")
	pool, err := NewPool(Settings{BaseURL: srv.URL, IdentityTokenFile: id.path, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := pool.Client("a", testFederation()).tokens.Token(ctx); err != nil {
		t.Fatal(err)
	}
	// Each organization has its own issuers, so a token one organization
	// has seen is still new to another.
	other := testFederation()
	other.OrganizationID = "org-other"
	if _, err := pool.Client("b", other).tokens.Token(ctx); errors.Is(err, ErrIdentityTokenNotRotated) {
		t.Fatalf("another organization's Token() error = %v, want an exchange", err)
	}
	if len(srv.ExchangesSoFar()) != 2 {
		t.Fatalf("exchanges = %d, want one per organization", len(srv.ExchangesSoFar()))
	}
}

func TestTokenExchangeRateLimitedMayRetry(t *testing.T) {
	srv := anthropictest.New(t)
	c, _, _ := newTestClient(t, srv)
	srv.Fail("POST", "/v1/oauth/token", 429, "rate_limit_error")
	_, err := c.tokens.Token(context.Background())
	var exErr *TokenExchangeError
	if !errors.As(err, &exErr) || exErr.StatusCode != 429 {
		t.Fatalf("Token() error = %v, want a 429 TokenExchangeError", err)
	}
	// A rate-limited request is refused before the identity token is
	// looked at, so it may be presented again.
	if _, err := c.tokens.Token(context.Background()); err != nil {
		t.Fatalf("Token() after a 429 error = %v", err)
	}
}

func TestPoolReusesClientUntilSettingsChange(t *testing.T) {
	pool, err := NewPool(Settings{})
	if err != nil {
		t.Fatal(err)
	}
	a := pool.Client("default", testFederation())
	if pool.Client("default", testFederation()) != a {
		t.Fatal("Client() with the same settings returned a new client, so the cached token is lost")
	}
	changed := testFederation()
	changed.WorkspaceID = "wrkspc_1"
	if pool.Client("default", changed) == a {
		t.Fatal("Client() with changed settings returned the old client")
	}
}

func TestTokenExchangeRefusedIsSanitized(t *testing.T) {
	srv := anthropictest.New(t)
	clk := newClock()
	id := newIdentity(t, "eyJhbGciOiJSUzI1NiJ9.secret-assertion.sig")
	fed := testFederation()
	fed.FederationRuleID = "fdrl_wrong"
	pool, err := NewPool(Settings{BaseURL: srv.URL, IdentityTokenFile: id.path, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	c := pool.Client("default", fed)
	_, err = c.OrganizationID(context.Background())
	var exErr *TokenExchangeError
	if !errors.As(err, &exErr) || exErr.StatusCode != 401 || exErr.Code != "invalid_grant" {
		t.Fatalf("OrganizationID() error = %#v, want a 401 invalid_grant TokenExchangeError", err)
	}
	// The fake echoes the assertion in its error body.
	if msg := err.Error(); strings.Contains(msg, "secret-assertion") || strings.Contains(msg, "Authentication failed for") {
		t.Fatalf("error repeats the response body: %s", msg)
	}
	// The refused identity token is not presented again.
	if _, err := c.OrganizationID(context.Background()); !errors.Is(err, ErrIdentityTokenNotRotated) {
		t.Fatalf("second OrganizationID() error = %v, want ErrIdentityTokenNotRotated", err)
	}
	if len(srv.ExchangesSoFar()) != 1 {
		t.Fatalf("the identity token was presented %d times, want once", len(srv.ExchangesSoFar()))
	}
}

func TestTokenExchangeServerErrorMayRetry(t *testing.T) {
	srv := anthropictest.New(t)
	c, _, _ := newTestClient(t, srv)
	srv.Fail("POST", "/v1/oauth/token", 503, "overloaded_error")
	_, err := c.tokens.Token(context.Background())
	var exErr *TokenExchangeError
	if !errors.As(err, &exErr) || exErr.StatusCode != 503 {
		t.Fatalf("Token() error = %v, want a 503 TokenExchangeError", err)
	}
	// Anthropic did not process the identity token, so it may be presented
	// again.
	if _, err := c.tokens.Token(context.Background()); err != nil {
		t.Fatalf("Token() after a 503 error = %v", err)
	}
}

func TestIdentityTokenFile(t *testing.T) {
	for name, tc := range map[string]struct {
		content string
		missing bool
		wantErr string
	}{
		"Missing":  {missing: true, wantErr: "cannot read the provider's identity token"},
		"Empty":    {content: " \n", wantErr: "is empty"},
		"TooLarge": {content: strings.Repeat("a", maxIdentityTokenBytes+1), wantErr: "larger than the 16 KiB"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "token")
			if !tc.missing {
				if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s, err := Settings{BaseURL: "https://api.anthropic.com", IdentityTokenFile: path}.complete()
			if err != nil {
				t.Fatal(err)
			}
			_, err = NewTokenSource(s, testFederation()).Token(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Token() error = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestDefaultIdentityTokenFile(t *testing.T) {
	s, err := Settings{}.complete()
	if err != nil {
		t.Fatal(err)
	}
	if s.IdentityTokenFile != "/var/run/secrets/anthropic.com/token" || s.BaseURL != "https://api.anthropic.com" {
		t.Fatalf("default settings = %+v", s)
	}
}
