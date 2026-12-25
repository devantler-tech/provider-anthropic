// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package anthropic

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"k8s.io/utils/ptr"

	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic/anthropictest"
)

func TestOrganizationIDIsCached(t *testing.T) {
	srv := anthropictest.New(t)
	c, _, _ := newTestClient(t, srv)
	for range 2 {
		id, err := c.OrganizationID(context.Background())
		if err != nil || id != anthropictest.OrganizationID {
			t.Fatalf("OrganizationID() = %q, %v", id, err)
		}
	}
	if n := len(srv.RequestsTo("GET", "/v1/organizations/me")); n != 1 {
		t.Fatalf("GET /me was called %d times, want once", n)
	}
}

func TestRequestsCarryBearerAndBeta(t *testing.T) {
	srv := anthropictest.New(t)
	c, _, _ := newTestClient(t, srv)
	if _, err := c.ListWorkspaces(context.Background()); err != nil {
		t.Fatal(err)
	}
	reqs := srv.RequestsTo("GET", "/v1/organizations/workspaces")
	if len(reqs) == 0 {
		t.Fatal("no request reached the fake")
	}
	for _, r := range reqs {
		if !strings.HasPrefix(r.Authorization, "Bearer sk-ant-oat-fake-") || !strings.Contains(r.Beta, anthropictest.OAuthBeta) {
			t.Fatalf("request %s carries Authorization %q and anthropic-beta %q", r.Path, r.Authorization, r.Beta)
		}
	}
}

func TestAuthorizeRefusesOtherHosts(t *testing.T) {
	srv := anthropictest.New(t)
	c, _, _ := newTestClient(t, srv)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://attacker.example/v1/organizations/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	resp, err := c.authorize(req, func(*http.Request) (*http.Response, error) { called = true; return nil, nil })
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil || called || req.Header.Get("Authorization") != "" {
		t.Fatalf("authorize() to another host: error = %v, sent = %v, Authorization = %q", err, called, req.Header.Get("Authorization"))
	}
	if len(srv.ExchangesSoFar()) != 0 {
		t.Fatal("authorize() to another host exchanged the identity token")
	}
}

func TestErrorMapping(t *testing.T) {
	cases := []struct {
		status int
		is     func(error) bool
		hint   string
	}{
		{http.StatusBadRequest, IsBadRequest, "invalid, or the object is archived"},
		{http.StatusUnauthorized, IsUnauthorized, "rejected the access token"},
		{http.StatusForbidden, IsForbidden, "must grant org:admin"},
		{http.StatusConflict, IsConflict, "already taken"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			srv := anthropictest.New(t)
			c, _, _ := newTestClient(t, srv)
			ws := srv.AddWorkspace("apps")
			if _, err := c.OrganizationID(context.Background()); err != nil {
				t.Fatal(err)
			}
			srv.Fail("GET", "/v1/organizations/workspaces/"+ws.ID, tc.status, "some_error")
			_, err := c.GetWorkspace(context.Background(), ws.ID)
			if !tc.is(err) {
				t.Fatalf("GetWorkspace() error = %v, want HTTP %d", err, tc.status)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Type != "some_error" || apiErr.RequestID != "req_fake" {
				t.Fatalf("GetWorkspace() error = %#v, want an APIError with type and request ID", err)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.hint) {
				t.Errorf("error %q lacks the hint %q", msg, tc.hint)
			}
			// The SDK's own message repeats the path; ours must not, nor
			// any token.
			for _, leak := range []string{"/v1/organizations", ws.ID, "Bearer", "sk-ant-"} {
				if strings.Contains(msg, leak) {
					t.Errorf("error %q repeats %q", msg, leak)
				}
			}
		})
	}
}

// TestOnlyAnthropicSaysMissing proves that a 404 means a missing object only
// with Anthropic's own error type. A proxy's 404 read as a missing workspace
// would create a second one, or release an archived one that is still live.
func TestOnlyAnthropicSaysMissing(t *testing.T) {
	const missing = `{"type":"error","error":{"type":"not_found_error","message":"workspace not found"}}`
	for name, tc := range map[string]struct {
		status  int
		body    string
		missing bool
	}{
		"Anthropic":  {http.StatusNotFound, missing, true},
		"Empty":      {http.StatusNotFound, "", false},
		"Page":       {http.StatusNotFound, "<html><body>404 Not Found</body></html>", false},
		"OtherJSON":  {http.StatusNotFound, `{"error":{"code":404,"status":"NOT_FOUND"}}`, false},
		"OtherType":  {http.StatusNotFound, `{"error":{"type":"some_error"}}`, false},
		"BadGateway": {http.StatusBadGateway, missing, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := anthropictest.New(t)
			c, _, _ := newTestClient(t, srv)
			ws := srv.AddWorkspace("apps")
			srv.FailFromProxy("GET", "/v1/organizations/workspaces/"+ws.ID, tc.status, tc.body)
			_, err := c.GetWorkspace(context.Background(), ws.ID)
			if err == nil || IsNotFound(err) != tc.missing || strings.Contains(err.Error(), "does not exist") != tc.missing {
				t.Errorf("GetWorkspace() error = %v, want missing %t", err, tc.missing)
			}
		})
	}
}

func TestWithoutPath(t *testing.T) {
	err := withoutPath(&url.Error{Op: "Get", URL: "https://api.anthropic.com/v1/organizations/service_accounts/svac_1?page=abc", Err: errors.New("connection refused")})
	if got := err.Error(); got != `Get "https://api.anthropic.com": connection refused` {
		t.Fatalf("withoutPath() = %q", got)
	}
	err = withoutPath(&url.Error{Op: "Get", URL: "%zz", Err: errors.New("boom")})
	if strings.Contains(err.Error(), "%zz") {
		t.Fatalf("withoutPath() kept an unparsable URL: %q", err)
	}
	// The SDK's token exchange wraps the url.Error in a message it formats
	// right away, so that message already holds the whole URL.
	wrapped := fmt.Errorf("ExchangeFederationAssertion: post: %w", &url.Error{Op: "Post", URL: "https://api.anthropic.com/v1/oauth/token?x=y", Err: errors.New("connection refused")})
	if got := withoutPath(wrapped).Error(); strings.Contains(got, "/v1/") || strings.Contains(got, "x=y") {
		t.Fatalf("withoutPath() of a wrapped error = %q, want it without the path", got)
	}
}

func TestTransportErrorIsSanitized(t *testing.T) {
	srv := anthropictest.New(t)
	c, _, _ := newTestClient(t, srv)
	if _, err := c.OrganizationID(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv.Close()
	_, err := c.GetServiceAccount(context.Background(), "svac_secretpath")
	if err == nil || strings.Contains(err.Error(), "svac_secretpath") || strings.Contains(err.Error(), "/v1/") {
		t.Fatalf("GetServiceAccount() on a closed server error = %v, want one without the path", err)
	}
}

func TestExchangeTransportErrorIsSanitized(t *testing.T) {
	srv := anthropictest.New(t)
	c, _, _ := newTestClient(t, srv)
	srv.Close()
	_, err := c.GetServiceAccount(context.Background(), "svac_secretpath")
	if err == nil || !strings.Contains(err.Error(), "cannot exchange") || strings.Contains(err.Error(), "/v1/") {
		t.Fatalf("GetServiceAccount() with an unreachable token endpoint error = %v, want an exchange error without the path", err)
	}
}

func TestTruncate(t *testing.T) {
	long := strings.Repeat("é", 150)
	got := truncate(long)
	if len(got) > maxErrorMessageBytes+3 || !strings.HasSuffix(got, "...") || !strings.HasPrefix(long, strings.TrimSuffix(got, "...")) {
		t.Fatalf("truncate() = %q", got)
	}
}

func TestWorkspaces(t *testing.T) {
	srv := anthropictest.New(t)
	c, _, _ := newTestClient(t, srv)
	ctx := context.Background()

	for i := range 5 {
		srv.AddWorkspace(fmt.Sprintf("ws-%d", i))
	}
	created, err := c.CreateWorkspace(ctx, WorkspaceParams{
		Name: ptr.To("apps"), DisplayColor: ptr.To("#112233"),
		AllowedInferenceGeos: []string{"us"}, DefaultInferenceGeo: ptr.To("us"), WorkspaceGeo: ptr.To("us"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Name != "apps" || created.DisplayColor != "#112233" || !slices.Equal(created.AllowedInferenceGeos, []string{"us"}) || created.DefaultInferenceGeo != "us" || created.WorkspaceGeo != "us" {
		t.Fatalf("CreateWorkspace() = %+v", created)
	}

	archived := srv.AddWorkspace("old")
	if err := c.ArchiveWorkspace(ctx, archived.ID); err != nil {
		t.Fatal(err)
	}
	// Archiving is idempotent.
	if err := c.ArchiveWorkspace(ctx, archived.ID); err != nil {
		t.Fatalf("second ArchiveWorkspace() error = %v", err)
	}
	got, err := c.GetWorkspace(ctx, archived.ID)
	if err != nil || !got.Archived() {
		t.Fatalf("GetWorkspace(archived) = %+v, %v; want an archived workspace", got, err)
	}

	list, err := c.ListWorkspaces(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Five, the created one, across pages of two; not the archived one
	// nor the default workspace.
	if len(list) != 6 {
		t.Fatalf("ListWorkspaces() returned %d workspaces, want 6: %+v", len(list), list)
	}
	if len(srv.RequestsTo("GET", "/v1/organizations/workspaces")) < 3 {
		t.Fatal("ListWorkspaces() did not follow the pages")
	}

	updated, err := c.UpdateWorkspace(ctx, created.ID, WorkspaceParams{Name: ptr.To("apps-2"), AllowedInferenceGeos: []string{Unrestricted}, DefaultInferenceGeo: ptr.To("global"), WorkspaceGeo: ptr.To("us")})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "apps-2" || !slices.Equal(updated.AllowedInferenceGeos, []string{Unrestricted}) || updated.DefaultInferenceGeo != "global" || updated.DisplayColor != "#112233" {
		t.Fatalf("UpdateWorkspace() = %+v", updated)
	}
	// The workspace geo is never sent on update.
	last := srv.RequestsTo("POST", "/v1/organizations/workspaces/"+created.ID)
	if body := last[len(last)-1].Body; strings.Contains(body, "workspace_geo") || strings.Contains(body, "display_color") {
		t.Fatalf("update body %s sends fields that were not asked for", body)
	}

	if _, err := c.GetWorkspace(ctx, "wrkspc_missing"); !IsNotFound(err) {
		t.Fatalf("GetWorkspace(missing) error = %v, want 404", err)
	}
}

func TestServiceAccounts(t *testing.T) {
	srv := anthropictest.New(t)
	c, _, _ := newTestClient(t, srv)
	ctx := context.Background()

	sa, err := c.CreateServiceAccount(ctx, ServiceAccountParams{Name: ptr.To("deployer"), Description: ptr.To("deploys"), OrganizationRole: ptr.To("developer")})
	if err != nil {
		t.Fatal(err)
	}
	if sa.Name != "deployer" || sa.Description != "deploys" || sa.OrganizationRole != "developer" || !strings.HasPrefix(sa.ID, ServiceAccountIDPrefix) {
		t.Fatalf("CreateServiceAccount() = %+v", sa)
	}
	if _, err := c.CreateServiceAccount(ctx, ServiceAccountParams{Name: ptr.To("deployer")}); !IsConflict(err) {
		t.Fatalf("CreateServiceAccount(taken name) error = %v, want 409", err)
	}

	srv.ResetRequests()
	if _, err := c.CreateServiceAccount(ctx, ServiceAccountParams{Name: ptr.To("root"), OrganizationRole: ptr.To(RoleAdmin)}); !errors.Is(err, ErrAdminRole) {
		t.Fatalf("CreateServiceAccount(admin) error = %v, want ErrAdminRole", err)
	}
	if _, err := c.UpdateServiceAccount(ctx, sa.ID, ServiceAccountParams{OrganizationRole: ptr.To(RoleAdmin)}); !errors.Is(err, ErrAdminRole) {
		t.Fatalf("UpdateServiceAccount(admin) error = %v, want ErrAdminRole", err)
	}
	if n := len(srv.RequestsTo("POST", "/v1/organizations/service_accounts")); n != 0 {
		t.Fatalf("an admin role reached Anthropic in %d requests", n)
	}

	updated, err := c.UpdateServiceAccount(ctx, sa.ID, ServiceAccountParams{Name: ptr.To("ignored"), Description: ptr.To("changed")})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Description != "changed" || updated.Name != "deployer" {
		t.Fatalf("UpdateServiceAccount() = %+v", updated)
	}

	for i := range 3 {
		srv.AddServiceAccount(fmt.Sprintf("other-%d", i))
	}
	list, err := c.ListServiceAccounts(ctx)
	if err != nil || len(list) != 4 {
		t.Fatalf("ListServiceAccounts() = %d, %v; want 4 across pages", len(list), err)
	}

	ws := srv.AddWorkspace("apps")
	if err := c.SetMembership(ctx, sa.ID, ws.ID, "workspace_developer"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetMembership(ctx, sa.ID, ws.ID, "workspace_user"); err != nil {
		t.Fatal(err)
	}
	members, err := c.ListMemberships(ctx, sa.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []Membership{
		{WorkspaceID: anthropictest.DefaultWorkspaceID, WorkspaceRole: "workspace_user", Implicit: true},
		{WorkspaceID: ws.ID, WorkspaceRole: "workspace_user"},
	}
	if !slices.Equal(members, want) {
		t.Fatalf("ListMemberships() = %+v, want %+v", members, want)
	}
	if err := c.RemoveMembership(ctx, sa.ID, ws.ID); err != nil {
		t.Fatal(err)
	}
	if members, _ := c.ListMemberships(ctx, sa.ID); len(members) != 1 {
		t.Fatalf("after RemoveMembership() the memberships are %+v", members)
	}

	if err := c.ArchiveServiceAccount(ctx, sa.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.UpdateServiceAccount(ctx, sa.ID, ServiceAccountParams{Description: ptr.To("x")}); !IsBadRequest(err) {
		t.Fatalf("UpdateServiceAccount(archived) error = %v, want 400", err)
	}
	if list, _ := c.ListServiceAccounts(ctx); len(list) != 3 {
		t.Fatalf("ListServiceAccounts() lists the archived account: %+v", list)
	}
}

func TestFederationIssuers(t *testing.T) {
	srv := anthropictest.New(t)
	c, _, _ := newTestClient(t, srv)
	ctx := context.Background()

	key := map[string]any{"kty": "RSA", "kid": "k1", "n": "abc", "e": "AQAB"}
	issuer, err := c.CreateFederationIssuer(ctx, FederationIssuerParams{
		Name: ptr.To("cluster"), IssuerURL: ptr.To("https://kubernetes.default.svc"),
		JWKS: &JWKS{Type: JWKSInline, Keys: []map[string]any{key}}, CheckJTI: ptr.To(true), MaxJWTLifetimeSeconds: ptr.To(int64(7200)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if issuer.Name != "cluster" || issuer.JWKS.Type != JWKSInline || len(issuer.JWKS.Keys) != 1 || issuer.JWKS.Keys[0]["kid"] != "k1" || !issuer.CheckJTI || issuer.MaxJWTLifetimeSeconds != 7200 {
		t.Fatalf("CreateFederationIssuer() = %+v", issuer)
	}
	if _, err := c.CreateFederationIssuer(ctx, FederationIssuerParams{Name: ptr.To("cluster"), IssuerURL: ptr.To("https://x")}); !IsConflict(err) {
		t.Fatalf("CreateFederationIssuer(taken name) error = %v, want 409", err)
	}

	updated, err := c.UpdateFederationIssuer(ctx, issuer.ID, FederationIssuerParams{
		JWKS: &JWKS{Type: JWKSExplicitURL, URL: "https://keys.example/jwks.json", CACertPEM: "pem"}, CheckJTI: ptr.To(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.JWKS.Type != JWKSExplicitURL || updated.JWKS.URL != "https://keys.example/jwks.json" || updated.JWKS.CACertPEM != "pem" || updated.CheckJTI {
		t.Fatalf("UpdateFederationIssuer() = %+v", updated)
	}
	updated, err = c.UpdateFederationIssuer(ctx, issuer.ID, FederationIssuerParams{JWKS: &JWKS{Type: JWKSDiscovery, DiscoveryBase: "https://oidc.example"}})
	if err != nil || updated.JWKS.Type != JWKSDiscovery || updated.JWKS.DiscoveryBase != "https://oidc.example" {
		t.Fatalf("UpdateFederationIssuer(discovery) = %+v, %v", updated, err)
	}

	sa := srv.AddServiceAccount("app")
	rule := srv.AddRule("app", issuer.ID, sa.ID, anthropictest.DefaultWorkspaceID)
	if err := c.ArchiveFederationIssuer(ctx, issuer.ID); !IsBadRequest(err) {
		t.Fatalf("ArchiveFederationIssuer() with a live rule error = %v, want 400", err)
	}
	if err := c.ArchiveFederationRule(ctx, rule.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.ArchiveFederationIssuer(ctx, issuer.ID); err != nil {
		t.Fatal(err)
	}
	if list, err := c.ListFederationIssuers(ctx); err != nil || len(list) != 0 {
		t.Fatalf("ListFederationIssuers() = %+v, %v; want none live", list, err)
	}
}

func TestFederationRules(t *testing.T) {
	srv := anthropictest.New(t)
	c, _, _ := newTestClient(t, srv)
	ctx := context.Background()
	issuer := srv.AddIssuer("cluster", "https://kubernetes.default.svc")
	sa := srv.AddServiceAccount("app")
	ws := srv.AddWorkspace("apps")
	other := srv.AddWorkspace("other")

	rule, err := c.CreateFederationRule(ctx, FederationRuleParams{
		Name: ptr.To("app"), IssuerID: ptr.To(issuer.ID), ServiceAccountID: ptr.To(sa.ID), WorkspaceID: ptr.To(ws.ID),
		Match:      &RuleMatch{SubjectPrefix: "system:serviceaccount:apps:app", Audience: "https://api.anthropic.com", Claims: map[string]string{"k": "v"}},
		OAuthScope: ptr.To("workspace:inference"), TokenLifetimeSeconds: ptr.To(int64(600)), Description: ptr.To("d"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rule.IssuerID != issuer.ID || rule.ServiceAccountID != sa.ID || !slices.Equal(rule.EnabledWorkspaces(), []string{ws.ID}) ||
		rule.Match.SubjectPrefix != "system:serviceaccount:apps:app" || rule.Match.Claims["k"] != "v" || rule.OAuthScope != "workspace:inference" || rule.TokenLifetimeSeconds != 600 {
		t.Fatalf("CreateFederationRule() = %+v", rule)
	}
	if _, err := c.CreateFederationRule(ctx, FederationRuleParams{Name: ptr.To("app"), IssuerID: ptr.To(issuer.ID), ServiceAccountID: ptr.To(sa.ID), WorkspaceID: ptr.To(ws.ID), Match: &RuleMatch{SubjectPrefix: "x"}, OAuthScope: ptr.To("workspace:developer")}); !IsConflict(err) {
		t.Fatalf("CreateFederationRule(taken name) error = %v, want 409", err)
	}

	srv.Lock()
	srv.Rules[rule.ID].WorkspaceIDs = append(srv.Rules[rule.ID].WorkspaceIDs, other.ID)
	srv.Unlock()
	if err := c.DisableFederationRuleWorkspace(ctx, rule.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	updated, err := c.UpdateFederationRule(ctx, rule.ID, FederationRuleParams{Match: &RuleMatch{Condition: "claims.x == 'y'"}, IssuerID: ptr.To("fdis_ignored"), WorkspaceID: ptr.To(other.ID)})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Match.SubjectPrefix != "" || updated.Match.Condition != "claims.x == 'y'" || !slices.Equal(updated.EnabledWorkspaces(), []string{other.ID}) {
		t.Fatalf("UpdateFederationRule() = %+v", updated)
	}

	if err := c.ArchiveFederationRule(ctx, rule.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.UpdateFederationRule(ctx, rule.ID, FederationRuleParams{Description: ptr.To("x")}); !IsBadRequest(err) {
		t.Fatalf("UpdateFederationRule(archived) error = %v, want 400", err)
	}
	if list, err := c.ListFederationRules(ctx); err != nil || len(list) != 0 {
		t.Fatalf("ListFederationRules() = %+v, %v; want none live", list, err)
	}
}

func TestFederationRuleLegacyWorkspace(t *testing.T) {
	srv := anthropictest.New(t)
	srv.LegacyRuleWorkspace = true
	c, _, _ := newTestClient(t, srv)
	issuer := srv.AddIssuer("cluster", "https://kubernetes.default.svc")
	sa := srv.AddServiceAccount("app")
	ws := srv.AddWorkspace("apps")
	rule, err := c.CreateFederationRule(context.Background(), FederationRuleParams{
		Name: ptr.To("app"), IssuerID: ptr.To(issuer.ID), ServiceAccountID: ptr.To(sa.ID), WorkspaceID: ptr.To(ws.ID),
		Match: &RuleMatch{SubjectPrefix: "x"}, OAuthScope: ptr.To("workspace:developer"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rule.WorkspaceIDs) != 0 || rule.LegacyWorkspaceID != ws.ID || !slices.Equal(rule.EnabledWorkspaces(), []string{ws.ID}) {
		t.Fatalf("rule with a legacy binding = %+v", rule)
	}
}
