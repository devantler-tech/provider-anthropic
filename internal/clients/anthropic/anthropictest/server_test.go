// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package anthropictest

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// call sends one authorized Admin API request to the fake and returns the
// status and the decoded body.
func call(t *testing.T, s *Server, method, path, body string) (int, map[string]any) {
	t.Helper()
	s.Lock()
	s.tokens["test-token"] = true
	s.Unlock()
	req, err := http.NewRequestWithContext(t.Context(), method, s.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("anthropic-beta", OAuthBeta)
	req.Header.Set("anthropic-version", "2023-06-01")
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // Test response.
	out := map[string]any{}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, out
}

// data returns the data list of a list response.
func data(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	raw, err := json.Marshal(body["data"])
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWorkspaceDefaultGeoMustBeAllowed(t *testing.T) {
	s := New(t)
	const path = "/v1/organizations/workspaces"
	cases := map[string]struct {
		residency string
		want      int
	}{
		// The default is global when the request leaves it out.
		"DefaultLeftOut":      {residency: `{"allowed_inference_geos":["us"]}`, want: http.StatusBadRequest},
		"DefaultNotAllowed":   {residency: `{"allowed_inference_geos":["us"],"default_inference_geo":"global"}`, want: http.StatusBadRequest},
		"DefaultAllowed":      {residency: `{"allowed_inference_geos":["us"],"default_inference_geo":"us"}`, want: http.StatusOK},
		"Unrestricted":        {residency: `{"allowed_inference_geos":"unrestricted","default_inference_geo":"us"}`, want: http.StatusOK},
		"ResidencyLeftOut":    {want: http.StatusOK},
		"OnlyDefaultIsGlobal": {residency: `{"default_inference_geo":"global"}`, want: http.StatusOK},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			body := `{"name":"apps"}`
			if tc.residency != "" {
				body = `{"name":"apps","data_residency":` + tc.residency + `}`
			}
			if got, resp := call(t, s, http.MethodPost, path, body); got != tc.want {
				t.Fatalf("create = %d %v, want %d", got, resp, tc.want)
			}
		})
	}

	ws := s.AddWorkspace("us-only")
	if got, _ := call(t, s, http.MethodPost, path+"/"+ws.ID, `{"data_residency":{"allowed_inference_geos":["us"],"default_inference_geo":"us"}}`); got != http.StatusOK {
		t.Fatalf("update to us = %d", got)
	}
	if got, _ := call(t, s, http.MethodPost, path+"/"+ws.ID, `{"data_residency":{"default_inference_geo":"global"}}`); got != http.StatusBadRequest {
		t.Fatalf("update of the default outside the allowed geos = %d, want 400", got)
	}
	s.Lock()
	defer s.Unlock()
	if got := ws.DataResidency.DefaultInferenceGeo; got != "us" {
		t.Fatalf("a refused update changed the default to %q", got)
	}
}

func TestMemberships(t *testing.T) {
	s := New(t)
	sa := s.AddServiceAccount("app")
	ws := s.AddWorkspace("apps")
	path := "/v1/organizations/service_accounts/" + sa.ID + "/workspaces"

	// An explicit default-workspace membership replaces the implicit one.
	if got, _ := call(t, s, http.MethodPost, path, `{"workspace_id":"`+DefaultWorkspaceID+`","workspace_role":"workspace_developer"}`); got != http.StatusOK {
		t.Fatalf("add default = %d", got)
	}
	_, resp := call(t, s, http.MethodGet, path, "")
	if rows := data(t, resp); len(rows) != 1 || rows[0]["implicit"] != false || rows[0]["workspace_role"] != "workspace_developer" {
		t.Fatalf("memberships with an explicit default = %v, want only the explicit row", rows)
	}

	// Removing it reverts to the implicit workspace_user membership.
	if got, _ := call(t, s, http.MethodDelete, path+"/"+DefaultWorkspaceID, ""); got != http.StatusOK {
		t.Fatalf("remove default = %d", got)
	}
	_, resp = call(t, s, http.MethodGet, path, "")
	if rows := data(t, resp); len(rows) != 1 || rows[0]["implicit"] != true || rows[0]["workspace_role"] != "workspace_user" {
		t.Fatalf("memberships after removing the explicit default = %v, want the implicit row", rows)
	}

	// Removal is idempotent.
	if got, _ := call(t, s, http.MethodPost, path, `{"workspace_id":"`+ws.ID+`","workspace_role":"workspace_user"}`); got != http.StatusOK {
		t.Fatalf("add = %d", got)
	}
	for i := range 2 {
		if got, resp := call(t, s, http.MethodDelete, path+"/"+ws.ID, ""); got != http.StatusOK {
			t.Fatalf("remove #%d = %d %v, want 200", i+1, got, resp)
		}
	}

	// An archived service account lists no memberships.
	if got, _ := call(t, s, http.MethodPost, path, `{"workspace_id":"`+ws.ID+`","workspace_role":"workspace_user"}`); got != http.StatusOK {
		t.Fatalf("add = %d", got)
	}
	if got, _ := call(t, s, http.MethodPost, "/v1/organizations/service_accounts/"+sa.ID+"/archive", ""); got != http.StatusOK {
		t.Fatalf("archive = %d", got)
	}
	_, resp = call(t, s, http.MethodGet, path, "")
	if rows := data(t, resp); len(rows) != 0 {
		t.Fatalf("memberships of an archived service account = %v, want none", rows)
	}
}

func TestRuleRefusesConstantTrueCondition(t *testing.T) {
	s := New(t)
	issuer := s.AddIssuer("cluster", "https://kubernetes.default.svc")
	sa := s.AddServiceAccount("app")
	body := func(condition string) string {
		return `{"name":"app","issuer_id":"` + issuer.ID + `","target":{"type":"service_account","service_account_id":"` + sa.ID +
			`"},"match":{"condition":"` + condition + `"},"oauth_scope":"workspace:developer","workspace_id":"` + DefaultWorkspaceID + `"}`
	}
	if got, _ := call(t, s, http.MethodPost, "/v1/organizations/federation_rules", body(" true ")); got != http.StatusBadRequest {
		t.Fatalf("create with a constant-true condition = %d, want 400", got)
	}
	if got, resp := call(t, s, http.MethodPost, "/v1/organizations/federation_rules", body("claims.x == 'y'")); got != http.StatusOK {
		t.Fatalf("create with a claim condition = %d %v, want 200", got, resp)
	}
}

func TestRuleWorkspaces(t *testing.T) {
	s := New(t)
	issuer := s.AddIssuer("cluster", "https://kubernetes.default.svc")
	sa := s.AddServiceAccount("app")
	ws := s.AddWorkspace("apps")
	rule := s.AddRule("app", issuer.ID, sa.ID, ws.ID)
	path := "/v1/organizations/federation_rules/" + rule.ID

	// Disabling is idempotent.
	for i := range 2 {
		if got, resp := call(t, s, http.MethodDelete, path+"/workspaces/"+ws.ID, ""); got != http.StatusOK {
			t.Fatalf("disable #%d = %d %v, want 200", i+1, got, resp)
		}
	}

	// The subresource lists only explicit enablements, not the legacy one.
	s.Lock()
	rule.WorkspaceIDs, rule.WorkspaceID = []string{}, &ws.ID
	s.Unlock()
	_, resp := call(t, s, http.MethodGet, path+"/workspaces", "")
	if rows := data(t, resp); len(rows) != 0 {
		t.Fatalf("enablements of a legacy rule = %v, want none", rows)
	}

	// An archived rule cannot be enabled again.
	if got, _ := call(t, s, http.MethodPost, path+"/archive", ""); got != http.StatusOK {
		t.Fatalf("archive = %d", got)
	}
	if got, _ := call(t, s, http.MethodPost, path+"/workspaces", `{"workspace_id":"`+ws.ID+`"}`); got != http.StatusBadRequest {
		t.Fatalf("enable on an archived rule = %d, want 400", got)
	}
	s.Lock()
	defer s.Unlock()
	if len(rule.WorkspaceIDs) != 0 {
		t.Fatalf("a refused enablement left the rule enabled in %v", rule.WorkspaceIDs)
	}
}

func TestArchiveRefusesConsoleRule(t *testing.T) {
	s := New(t)
	issuer := s.AddIssuer("cluster", "https://kubernetes.default.svc")
	sa := s.AddServiceAccount("admin")
	rule := s.AddRule("admin", issuer.ID, sa.ID, DefaultWorkspaceID)
	s.Lock()
	rule.OAuthScope = "org:admin"
	s.Unlock()
	if got, _ := call(t, s, http.MethodPost, "/v1/organizations/federation_rules/"+rule.ID+"/archive", ""); got != http.StatusForbidden {
		t.Fatalf("archive of an org:admin rule = %d, want 403", got)
	}
	s.Lock()
	defer s.Unlock()
	if rule.ArchivedAt != nil {
		t.Fatalf("a refused archive set archived_at to %v", *rule.ArchivedAt)
	}
}
