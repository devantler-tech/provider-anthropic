// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package anthropictest is an in-memory fake of the parts of the Anthropic
// API that the provider uses, for tests: the jwt-bearer token exchange at
// /v1/oauth/token, GET /v1/organizations/me, and the workspace, service
// account (with workspace memberships), federation issuer and federation
// rule (with workspace enablements) endpoints of the Admin API. It follows
// https://platform.claude.com/docs/en/manage-claude/wif-admin-api and the
// API reference: bearer tokens with the oauth beta, cursor pagination
// (after_id for workspaces, page for the rest), lists that hide archived
// objects, archiving as an idempotent soft delete, 409 for a taken name,
// 400 for an update of an archived object or an archive that a live rule
// prevents, and single-use identity tokens at the exchange.
package anthropictest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Defaults of the fake organization.
const (
	OrganizationID     = "6f1c3c8e-1f6a-4d2b-9c55-2f1d8f0a7b10"
	OrganizationName   = "Fake Org"
	FederationRuleID   = "fdrl_provider"
	DefaultWorkspaceID = "wrkspc_default"
	// OAuthBeta is the anthropic-beta value the Admin API needs with an
	// OAuth bearer token.
	OAuthBeta = "oauth-2025-04-20"
	// JWTBearer is the grant type of the token exchange.
	JWTBearer = "urn:ietf:params:oauth:grant-type:jwt-bearer"
)

const (
	// typeField is the field of every API object that names its kind.
	typeField = "type"
	// invalidRequest is the error type of a request Anthropic refuses as
	// invalid.
	invalidRequest = "invalid_request_error"
)

var nameRE = regexp.MustCompile(`^[a-z0-9-]{1,255}$`)

// A Request is one request the fake received.
type Request struct {
	Method string
	Path   string
	Query  string
	// Body is the raw request body.
	Body          string
	Authorization string
	Beta          string
}

// An Exchange is one request to the token endpoint.
type Exchange struct {
	Assertion        string `json:"assertion"`
	GrantType        string `json:"grant_type"`
	FederationRuleID string `json:"federation_rule_id"`
	OrganizationID   string `json:"organization_id"`
	ServiceAccountID string `json:"service_account_id"`
	WorkspaceID      string `json:"workspace_id"`
}

// DataResidency of a workspace. AllowedInferenceGeos is "unrestricted" or a
// []string.
type DataResidency struct {
	AllowedInferenceGeos any    `json:"allowed_inference_geos"`
	DefaultInferenceGeo  string `json:"default_inference_geo"`
	WorkspaceGeo         string `json:"workspace_geo"`
}

// A Workspace held by the fake.
type Workspace struct {
	ID            string        `json:"id"`
	Type          string        `json:"type"`
	Name          string        `json:"name"`
	DisplayColor  string        `json:"display_color"`
	DataResidency DataResidency `json:"data_residency"`
	CreatedAt     time.Time     `json:"created_at"`
	ArchivedAt    *time.Time    `json:"archived_at"`
}

// A ServiceAccount held by the fake.
type ServiceAccount struct {
	ID               string     `json:"id"`
	Type             string     `json:"type"`
	Name             string     `json:"name"`
	Description      string     `json:"description"`
	OrganizationRole string     `json:"organization_role"`
	CreatedAt        time.Time  `json:"created_at"`
	ArchivedAt       *time.Time `json:"archived_at"`
}

// A Membership of a service account in a workspace.
type Membership struct {
	Type             string `json:"type"`
	ServiceAccountID string `json:"service_account_id"`
	WorkspaceID      string `json:"workspace_id"`
	WorkspaceRole    string `json:"workspace_role"`
	Implicit         bool   `json:"implicit"`
}

// A FederationIssuer held by the fake.
type FederationIssuer struct {
	ID                    string         `json:"id"`
	Type                  string         `json:"type"`
	Name                  string         `json:"name"`
	IssuerURL             string         `json:"issuer_url"`
	JWKS                  map[string]any `json:"jwks"`
	CheckJTI              bool           `json:"check_jti"`
	MaxJWTLifetimeSeconds int64          `json:"max_jwt_lifetime_seconds"`
	CreatedAt             time.Time      `json:"created_at"`
	ArchivedAt            *time.Time     `json:"archived_at"`
}

// A RuleTarget is the service account a rule mints tokens for.
type RuleTarget struct {
	Type             string `json:"type"`
	ServiceAccountID string `json:"service_account_id"`
}

// A FederationRule held by the fake.
type FederationRule struct {
	ID                     string         `json:"id"`
	Type                   string         `json:"type"`
	Name                   string         `json:"name"`
	Description            string         `json:"description"`
	IssuerID               string         `json:"issuer_id"`
	Match                  map[string]any `json:"match"`
	Target                 RuleTarget     `json:"target"`
	OAuthScope             string         `json:"oauth_scope"`
	TokenLifetimeSeconds   int64          `json:"token_lifetime_seconds"`
	AppliesToAllWorkspaces bool           `json:"applies_to_all_workspaces"`
	WorkspaceIDs           []string       `json:"workspace_ids"`
	// WorkspaceID is the legacy single-workspace binding.
	WorkspaceID *string    `json:"workspace_id"`
	CreatedAt   time.Time  `json:"created_at"`
	ArchivedAt  *time.Time `json:"archived_at"`
}

type failure struct {
	method, path string
	status       int
	errType      string
	body         string
	page         bool
}

// A Server is the fake. Lock it to read or change its state while a test
// client may be using it.
type Server struct {
	*httptest.Server
	sync.Mutex

	// PageSize is the largest page the lists return, so that tests cross
	// page boundaries.
	PageSize int
	// AcceptAssertion, when set, decides which identity tokens the exchange
	// accepts, as the rule of a real organization does. Unset, it accepts any.
	AcceptAssertion func(assertion string) bool
	// TokenLifetime is the expires_in of exchanged access tokens, in
	// seconds. Zero leaves expires_in out.
	TokenLifetime int
	// LegacyRuleWorkspace makes a rule created or updated with a
	// workspace_id carry only the legacy binding, as older rules do.
	LegacyRuleWorkspace bool

	Requests  []Request
	Exchanges []Exchange

	Workspaces      map[string]*Workspace
	ServiceAccounts map[string]*ServiceAccount
	// Memberships holds the explicit memberships by service account ID.
	Memberships map[string][]Membership
	Issuers     map[string]*FederationIssuer
	Rules       map[string]*FederationRule

	tokens     map[string]bool
	assertions map[string]bool
	failures   []failure
	seq        int
}

// NewServer returns a fake with only the default workspace. It does not listen:
// serve its Handler.
func NewServer() *Server {
	s := &Server{
		PageSize:        2,
		TokenLifetime:   3600,
		Workspaces:      map[string]*Workspace{},
		ServiceAccounts: map[string]*ServiceAccount{},
		Memberships:     map[string][]Membership{},
		Issuers:         map[string]*FederationIssuer{},
		Rules:           map[string]*FederationRule{},
		tokens:          map[string]bool{},
		assertions:      map[string]bool{},
	}
	s.Workspaces[DefaultWorkspaceID] = &Workspace{
		ID: DefaultWorkspaceID, Type: "workspace", Name: "Default", CreatedAt: time.Unix(0, 0).UTC(),
		DataResidency: DataResidency{AllowedInferenceGeos: "unrestricted", DefaultInferenceGeo: "global", WorkspaceGeo: "us"},
	}
	return s
}

// New starts a fake like NewServer. It stops with the test.
func New(t testing.TB) *Server {
	t.Helper()
	s := NewServer()
	s.Server = httptest.NewServer(s.Handler())
	t.Cleanup(s.Close)
	return s
}

// Handler serves the fake API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.routes(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Lock()
		defer s.Unlock()
		var body []byte
		if r.Body != nil {
			body = readAll(r)
		}
		s.Requests = append(s.Requests, Request{
			Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(body),
			Authorization: r.Header.Get("Authorization"), Beta: r.Header.Get("anthropic-beta"),
		})
		r.Body = newBody(body)
		for i, f := range s.failures {
			if f.method == r.Method && f.path == r.URL.Path {
				s.failures = slices.Delete(s.failures, i, i+1)
				if f.page {
					w.WriteHeader(f.status)
					_, _ = io.WriteString(w, f.body) //nolint:errcheck // The client sees a short body.
					return
				}
				writeError(w, f.status, f.errType, "injected failure")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

// Fail makes the next request with the method and path answer status.
func (s *Server) Fail(method, path string, status int, errType string) {
	s.Lock()
	defer s.Unlock()
	s.failures = append(s.failures, failure{method: method, path: path, status: status, errType: errType})
}

// FailFromProxy makes the next request with the method and path answer status
// with a body that Anthropic did not write, as a proxy would.
func (s *Server) FailFromProxy(method, path string, status int, body string) {
	s.Lock()
	defer s.Unlock()
	s.failures = append(s.failures, failure{method: method, path: path, status: status, body: body, page: true})
}

// RevokeTokens makes every access token issued so far invalid.
func (s *Server) RevokeTokens() {
	s.Lock()
	defer s.Unlock()
	s.tokens = map[string]bool{}
}

// RequestsTo returns the requests with the method whose path starts with
// prefix.
func (s *Server) RequestsTo(method, prefix string) []Request {
	s.Lock()
	defer s.Unlock()
	var out []Request
	for _, r := range s.Requests {
		if r.Method == method && strings.HasPrefix(r.Path, prefix) {
			out = append(out, r)
		}
	}
	return out
}

// ResetRequests forgets the requests received so far.
func (s *Server) ResetRequests() {
	s.Lock()
	defer s.Unlock()
	s.Requests = nil
}

// AddWorkspace adds a live workspace and returns it.
func (s *Server) AddWorkspace(name string) *Workspace {
	s.Lock()
	defer s.Unlock()
	w := &Workspace{
		ID: s.id("wrkspc_"), Type: "workspace", Name: name, DisplayColor: "#6C5BB9", CreatedAt: now(),
		DataResidency: DataResidency{AllowedInferenceGeos: "unrestricted", DefaultInferenceGeo: "global", WorkspaceGeo: "us"},
	}
	s.Workspaces[w.ID] = w
	return w
}

// AddServiceAccount adds a live developer service account and returns it.
func (s *Server) AddServiceAccount(name string) *ServiceAccount {
	s.Lock()
	defer s.Unlock()
	a := &ServiceAccount{ID: s.id("svac_"), Type: "service_account", Name: name, OrganizationRole: "developer", CreatedAt: now()}
	s.ServiceAccounts[a.ID] = a
	return a
}

// AddOwnRule adds the federation rule the provider signs in with, and the admin
// service account it targets, as every real organization has them.
func (s *Server) AddOwnRule() {
	account := s.AddServiceAccount("provider")
	issuer := s.AddIssuer("provider", "https://provider.example.com")
	r := s.AddRule("provider", issuer.ID, account.ID, DefaultWorkspaceID)
	s.Lock()
	defer s.Unlock()
	account.OrganizationRole = "admin"
	delete(s.Rules, r.ID)
	r.ID, r.OAuthScope = FederationRuleID, "org:admin"
	s.Rules[r.ID] = r
}

// AddIssuer adds a live discovery issuer and returns it.
func (s *Server) AddIssuer(name, issuerURL string) *FederationIssuer {
	s.Lock()
	defer s.Unlock()
	i := &FederationIssuer{
		ID: s.id("fdis_"), Type: "federation_issuer", Name: name, IssuerURL: issuerURL,
		JWKS: map[string]any{typeField: "discovery"}, CheckJTI: true, MaxJWTLifetimeSeconds: 3600, CreatedAt: now(),
	}
	s.Issuers[i.ID] = i
	return i
}

// AddRule adds a live rule enabled in workspaceID and returns it.
func (s *Server) AddRule(name, issuerID, serviceAccountID, workspaceID string) *FederationRule {
	s.Lock()
	defer s.Unlock()
	r := &FederationRule{
		ID: s.id("fdrl_"), Type: "federation_rule", Name: name, IssuerID: issuerID,
		Match:  map[string]any{"subject_prefix": "system:serviceaccount:apps:app"},
		Target: RuleTarget{Type: "service_account", ServiceAccountID: serviceAccountID}, OAuthScope: "workspace:developer",
		TokenLifetimeSeconds: 3600, WorkspaceIDs: []string{workspaceID}, WorkspaceID: &workspaceID, CreatedAt: now(),
	}
	s.Rules[r.ID] = r
	return r
}

func now() time.Time { return time.Now().UTC().Truncate(time.Second) }

func (s *Server) id(prefix string) string {
	s.seq++
	return fmt.Sprintf("%s%04d", prefix, s.seq)
}

func (s *Server) routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/oauth/token", s.exchange)
	admin := func(pattern string, h func(http.ResponseWriter, *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !s.authorized(w, r) {
				return
			}
			h(w, r)
		})
	}
	admin("GET /v1/organizations/me", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"id": OrganizationID, "name": OrganizationName, typeField: "organization"})
	})

	admin("GET /v1/organizations/workspaces", s.listWorkspaces)
	admin("POST /v1/organizations/workspaces", s.createWorkspace)
	admin("GET /v1/organizations/workspaces/{id}", s.getWorkspace)
	admin("POST /v1/organizations/workspaces/{id}", s.updateWorkspace)
	admin("POST /v1/organizations/workspaces/{id}/archive", s.archiveWorkspace)

	admin("GET /v1/organizations/service_accounts", s.listServiceAccounts)
	admin("POST /v1/organizations/service_accounts", s.createServiceAccount)
	admin("GET /v1/organizations/service_accounts/{id}", s.getServiceAccount)
	admin("POST /v1/organizations/service_accounts/{id}", s.updateServiceAccount)
	admin("POST /v1/organizations/service_accounts/{id}/archive", s.archiveServiceAccount)
	admin("GET /v1/organizations/service_accounts/{id}/workspaces", s.listMemberships)
	admin("POST /v1/organizations/service_accounts/{id}/workspaces", s.addMembership)
	admin("DELETE /v1/organizations/service_accounts/{id}/workspaces/{wid}", s.removeMembership)

	admin("GET /v1/organizations/federation_issuers", s.listIssuers)
	admin("POST /v1/organizations/federation_issuers", s.createIssuer)
	admin("GET /v1/organizations/federation_issuers/{id}", s.getIssuer)
	admin("POST /v1/organizations/federation_issuers/{id}", s.updateIssuer)
	admin("POST /v1/organizations/federation_issuers/{id}/archive", s.archiveIssuer)

	admin("GET /v1/organizations/federation_rules", s.listRules)
	admin("POST /v1/organizations/federation_rules", s.createRule)
	admin("GET /v1/organizations/federation_rules/{id}", s.getRule)
	admin("POST /v1/organizations/federation_rules/{id}", s.updateRule)
	admin("POST /v1/organizations/federation_rules/{id}/archive", s.archiveRule)
	admin("GET /v1/organizations/federation_rules/{id}/workspaces", s.listRuleWorkspaces)
	admin("POST /v1/organizations/federation_rules/{id}/workspaces", s.addRuleWorkspace)
	admin("DELETE /v1/organizations/federation_rules/{id}/workspaces/{wid}", s.removeRuleWorkspace)
}

// exchange is the jwt-bearer grant. Its error body echoes the assertion on
// purpose, so that tests prove the provider never repeats it.
func (s *Server) exchange(w http.ResponseWriter, r *http.Request) {
	var e Exchange
	if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "")
		return
	}
	s.Exchanges = append(s.Exchanges, e)
	switch {
	case e.GrantType != JWTBearer:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "")
	case e.Assertion == "":
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "")
	case s.assertions[e.Assertion]:
		writeOAuthError(w, http.StatusUnauthorized, "invalid_grant", "jti_reused: "+e.Assertion)
	case e.OrganizationID != OrganizationID || e.FederationRuleID != FederationRuleID ||
		(s.AcceptAssertion != nil && !s.AcceptAssertion(e.Assertion)):
		s.assertions[e.Assertion] = true
		writeOAuthError(w, http.StatusUnauthorized, "invalid_grant", "Authentication failed for "+e.Assertion)
	default:
		s.assertions[e.Assertion] = true
		token := fmt.Sprintf("sk-ant-oat-fake-%d", len(s.Exchanges))
		s.tokens[token] = true
		resp := map[string]any{"access_token": token, "token_type": "Bearer"}
		if s.TokenLifetime > 0 {
			resp["expires_in"] = s.TokenLifetime
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func (s *Server) authorized(w http.ResponseWriter, r *http.Request) bool {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch {
	case !ok || !s.tokens[token]:
		writeError(w, http.StatusUnauthorized, "authentication_error", "invalid bearer token")
		return false
	case !strings.Contains(r.Header.Get("anthropic-beta"), OAuthBeta):
		writeError(w, http.StatusUnauthorized, "authentication_error", "OAuth authentication requires the oauth beta")
		return false
	case r.Header.Get("anthropic-version") == "":
		writeError(w, http.StatusBadRequest, invalidRequest, "anthropic-version header is required")
		return false
	}
	return true
}

// --- workspaces ---

func (s *Server) listWorkspaces(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var all []*Workspace
	for _, ws := range s.Workspaces {
		if ws.ID == DefaultWorkspaceID && q.Get("include_default") != "true" {
			continue
		}
		if ws.ArchivedAt != nil && q.Get("include_archived") != "true" {
			continue
		}
		all = append(all, ws)
	}
	slices.SortFunc(all, func(a, b *Workspace) int { return strings.Compare(a.ID, b.ID) })
	start := 0
	if after := q.Get("after_id"); after != "" {
		start = len(all)
		for i, ws := range all {
			if ws.ID == after {
				start = i + 1
				break
			}
		}
	}
	end := min(start+s.limit(r), len(all))
	page := all[start:end]
	resp := map[string]any{"data": page, "has_more": end < len(all), "first_id": nil, "last_id": nil}
	if len(page) > 0 {
		resp["first_id"], resp["last_id"] = page[0].ID, page[len(page)-1].ID
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) createWorkspace(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if !decode(w, r, &body) {
		return
	}
	ws := &Workspace{
		ID: s.id("wrkspc_"), Type: "workspace", DisplayColor: "#6C5BB9", CreatedAt: now(),
		DataResidency: DataResidency{AllowedInferenceGeos: "unrestricted", DefaultInferenceGeo: "global", WorkspaceGeo: "us"},
	}
	if !str(body, "name", &ws.Name) || ws.Name == "" {
		writeError(w, http.StatusBadRequest, invalidRequest, "name: field required")
		return
	}
	str(body, "display_color", &ws.DisplayColor)
	if !s.applyResidency(w, body, &ws.DataResidency, true) {
		return
	}
	s.Workspaces[ws.ID] = ws
	writeJSON(w, http.StatusOK, ws)
}

func (s *Server) applyResidency(w http.ResponseWriter, body map[string]json.RawMessage, dr *DataResidency, create bool) bool {
	raw, ok := body["data_residency"]
	if !ok {
		return true
	}
	var in map[string]json.RawMessage
	if err := json.Unmarshal(raw, &in); err != nil {
		writeError(w, http.StatusBadRequest, invalidRequest, "data_residency: invalid")
		return false
	}
	if g, ok := in["allowed_inference_geos"]; ok {
		var geos []string
		if json.Unmarshal(g, &geos) == nil {
			dr.AllowedInferenceGeos = geos
		} else {
			dr.AllowedInferenceGeos = "unrestricted"
		}
	}
	str(in, "default_inference_geo", &dr.DefaultInferenceGeo)
	if _, ok := in["workspace_geo"]; ok {
		if !create {
			writeError(w, http.StatusBadRequest, invalidRequest, "workspace_geo is immutable")
			return false
		}
		str(in, "workspace_geo", &dr.WorkspaceGeo)
	}
	// The default must be one of the allowed geos unless they are
	// unrestricted, also when the request leaves either one out.
	if geos, ok := dr.AllowedInferenceGeos.([]string); ok && !slices.Contains(geos, dr.DefaultInferenceGeo) {
		writeError(w, http.StatusBadRequest, invalidRequest, "data_residency.default_inference_geo: must be one of allowed_inference_geos unless they are unrestricted")
		return false
	}
	return true
}

func (s *Server) workspaceByID(w http.ResponseWriter, id string) (*Workspace, bool) {
	ws, ok := s.Workspaces[id]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found_error", "workspace not found")
	}
	return ws, ok
}

func (s *Server) getWorkspace(w http.ResponseWriter, r *http.Request) {
	if ws, ok := s.workspaceByID(w, r.PathValue("id")); ok {
		writeJSON(w, http.StatusOK, ws)
	}
}

func (s *Server) updateWorkspace(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.workspaceByID(w, r.PathValue("id"))
	if !ok {
		return
	}
	if ws.ArchivedAt != nil {
		writeError(w, http.StatusBadRequest, invalidRequest, "workspace is archived")
		return
	}
	var body map[string]json.RawMessage
	if !decode(w, r, &body) {
		return
	}
	next := *ws
	str(body, "name", &next.Name)
	str(body, "display_color", &next.DisplayColor)
	if !s.applyResidency(w, body, &next.DataResidency, false) {
		return
	}
	*ws = next
	writeJSON(w, http.StatusOK, ws)
}

func (s *Server) archiveWorkspace(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.workspaceByID(w, r.PathValue("id"))
	if !ok {
		return
	}
	if ws.ID == DefaultWorkspaceID {
		writeError(w, http.StatusBadRequest, invalidRequest, "the default workspace cannot be archived")
		return
	}
	if ws.ArchivedAt == nil {
		t := now()
		ws.ArchivedAt = &t
	}
	writeJSON(w, http.StatusOK, ws)
}

// --- service accounts ---

func (s *Server) listServiceAccounts(w http.ResponseWriter, r *http.Request) {
	all := live(s.ServiceAccounts, r, func(a *ServiceAccount) *time.Time { return a.ArchivedAt })
	writePage(w, r, s.limit(r), all)
}

func (s *Server) createServiceAccount(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if !decode(w, r, &body) {
		return
	}
	a := &ServiceAccount{ID: s.id("svac_"), Type: "service_account", OrganizationRole: "developer", CreatedAt: now()}
	str(body, "name", &a.Name)
	str(body, "description", &a.Description)
	str(body, "organization_role", &a.OrganizationRole)
	switch {
	case !nameRE.MatchString(a.Name):
		writeError(w, http.StatusBadRequest, invalidRequest, "name: must match ^[a-z0-9-]+$")
	case a.OrganizationRole == "admin":
		writeError(w, http.StatusForbidden, "permission_error", "an admin service account needs an interactive credential")
	case s.serviceAccountNamed(a.Name, ""):
		writeError(w, http.StatusConflict, "conflict_error", "a service account with this name already exists")
	default:
		s.ServiceAccounts[a.ID] = a
		writeJSON(w, http.StatusOK, a)
	}
}

func (s *Server) serviceAccountNamed(name, except string) bool {
	for _, a := range s.ServiceAccounts {
		if a.Name == name && a.ID != except && a.ArchivedAt == nil {
			return true
		}
	}
	return false
}

func (s *Server) getServiceAccount(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ServiceAccounts[r.PathValue("id")]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found_error", "service account not found")
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) updateServiceAccount(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ServiceAccounts[r.PathValue("id")]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found_error", "service account not found")
		return
	}
	var body map[string]json.RawMessage
	if !decode(w, r, &body) {
		return
	}
	next := *a
	str(body, "description", &next.Description)
	str(body, "organization_role", &next.OrganizationRole)
	_, rename := body["name"]
	switch {
	case a.ArchivedAt != nil:
		writeError(w, http.StatusBadRequest, invalidRequest, "service account is archived")
	case rename:
		writeError(w, http.StatusBadRequest, invalidRequest, "name cannot be changed")
	case hasValue(body, "organization_role", "admin"):
		writeError(w, http.StatusForbidden, "permission_error", "an admin role needs an interactive credential")
	default:
		*a = next
		writeJSON(w, http.StatusOK, a)
	}
}

func (s *Server) archiveServiceAccount(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ServiceAccounts[r.PathValue("id")]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found_error", "service account not found")
		return
	}
	for _, rule := range s.Rules {
		if rule.ArchivedAt == nil && rule.Target.ServiceAccountID == a.ID {
			writeError(w, http.StatusBadRequest, invalidRequest, "a live federation rule targets this service account")
			return
		}
	}
	if a.ArchivedAt == nil {
		t := now()
		a.ArchivedAt = &t
	}
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) listMemberships(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ServiceAccounts[r.PathValue("id")]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found_error", "service account not found")
		return
	}
	// Memberships are listed only while the service account is active.
	all := []Membership{}
	if a.ArchivedAt == nil {
		explicit := s.Memberships[a.ID]
		// The implicit default-workspace membership is listed only when
		// there is no explicit one.
		if !slices.ContainsFunc(explicit, func(m Membership) bool { return m.WorkspaceID == DefaultWorkspaceID }) {
			all = append(all, Membership{Type: "service_account_workspace_member", ServiceAccountID: a.ID, WorkspaceID: DefaultWorkspaceID, WorkspaceRole: "workspace_user", Implicit: true})
		}
		all = append(all, explicit...)
	}
	writePage(w, r, s.limit(r), all)
}

func (s *Server) addMembership(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ServiceAccounts[r.PathValue("id")]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found_error", "service account not found")
		return
	}
	var body struct {
		WorkspaceID   string `json:"workspace_id"`
		WorkspaceRole string `json:"workspace_role"`
	}
	if !decode(w, r, &body) {
		return
	}
	ws, ok := s.Workspaces[body.WorkspaceID]
	switch {
	case a.ArchivedAt != nil:
		writeError(w, http.StatusBadRequest, invalidRequest, "service account is archived")
		return
	case !ok:
		writeError(w, http.StatusNotFound, "not_found_error", "workspace not found")
		return
	case ws.ArchivedAt != nil:
		writeError(w, http.StatusBadRequest, invalidRequest, "workspace is archived")
		return
	}
	m := Membership{Type: "service_account_workspace_member", ServiceAccountID: a.ID, WorkspaceID: ws.ID, WorkspaceRole: body.WorkspaceRole}
	list := s.Memberships[a.ID]
	if i := slices.IndexFunc(list, func(m Membership) bool { return m.WorkspaceID == ws.ID }); i >= 0 {
		list[i] = m
	} else {
		list = append(list, m)
	}
	s.Memberships[a.ID] = list
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) removeMembership(w http.ResponseWriter, r *http.Request) {
	id, wid := r.PathValue("id"), r.PathValue("wid")
	resp := map[string]string{typeField: "service_account_workspace_member_deleted", "service_account_id": id, "workspace_id": wid}
	// Removal is idempotent. Removing an explicit default-workspace
	// membership reverts to the implicit one, which cannot be removed.
	// Archived workspaces return 400.
	if ws, ok := s.Workspaces[wid]; ok && ws.ArchivedAt != nil {
		writeError(w, http.StatusBadRequest, invalidRequest, "workspace is archived")
		return
	}
	if list, ok := s.Memberships[id]; ok {
		s.Memberships[id] = slices.DeleteFunc(list, func(m Membership) bool { return m.WorkspaceID == wid })
	}
	writeJSON(w, http.StatusOK, resp)
}

// --- federation issuers ---

func (s *Server) listIssuers(w http.ResponseWriter, r *http.Request) {
	all := live(s.Issuers, r, func(i *FederationIssuer) *time.Time { return i.ArchivedAt })
	writePage(w, r, s.limit(r), all)
}

func (s *Server) issuerNamed(name, except string) bool {
	for _, i := range s.Issuers {
		if i.Name == name && i.ID != except && i.ArchivedAt == nil {
			return true
		}
	}
	return false
}

func (s *Server) applyIssuer(w http.ResponseWriter, body map[string]json.RawMessage, i *FederationIssuer) bool {
	str(body, "name", &i.Name)
	str(body, "issuer_url", &i.IssuerURL)
	if raw, ok := body["jwks"]; ok {
		var jwks map[string]any
		if err := json.Unmarshal(raw, &jwks); err != nil || jwks[typeField] == nil {
			writeError(w, http.StatusBadRequest, invalidRequest, "jwks: invalid")
			return false
		}
		i.JWKS = jwks
	}
	if raw, ok := body["check_jti"]; ok {
		_ = json.Unmarshal(raw, &i.CheckJTI)
	}
	if raw, ok := body["max_jwt_lifetime_seconds"]; ok {
		_ = json.Unmarshal(raw, &i.MaxJWTLifetimeSeconds)
	}
	switch {
	case !nameRE.MatchString(i.Name):
		writeError(w, http.StatusBadRequest, invalidRequest, "name: must match ^[a-z0-9-]+$")
		return false
	case i.IssuerURL == "":
		writeError(w, http.StatusBadRequest, invalidRequest, "issuer_url: field required")
		return false
	case i.MaxJWTLifetimeSeconds < 1 || i.MaxJWTLifetimeSeconds > 176400:
		writeError(w, http.StatusBadRequest, invalidRequest, "max_jwt_lifetime_seconds: out of range")
		return false
	}
	return true
}

func (s *Server) createIssuer(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if !decode(w, r, &body) {
		return
	}
	i := &FederationIssuer{
		ID: s.id("fdis_"), Type: "federation_issuer", JWKS: map[string]any{typeField: "discovery"},
		CheckJTI: true, MaxJWTLifetimeSeconds: 3600, CreatedAt: now(),
	}
	if !s.applyIssuer(w, body, i) {
		return
	}
	if s.issuerNamed(i.Name, "") {
		writeError(w, http.StatusConflict, "conflict_error", "an issuer with this name already exists")
		return
	}
	s.Issuers[i.ID] = i
	writeJSON(w, http.StatusOK, i)
}

func (s *Server) getIssuer(w http.ResponseWriter, r *http.Request) {
	i, ok := s.Issuers[r.PathValue("id")]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found_error", "issuer not found")
		return
	}
	writeJSON(w, http.StatusOK, i)
}

func (s *Server) updateIssuer(w http.ResponseWriter, r *http.Request) {
	i, ok := s.Issuers[r.PathValue("id")]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found_error", "issuer not found")
		return
	}
	if i.ArchivedAt != nil {
		writeError(w, http.StatusBadRequest, invalidRequest, "issuer is archived")
		return
	}
	var body map[string]json.RawMessage
	if !decode(w, r, &body) {
		return
	}
	next := *i
	if !s.applyIssuer(w, body, &next) {
		return
	}
	if s.issuerNamed(next.Name, i.ID) {
		writeError(w, http.StatusConflict, "conflict_error", "an issuer with this name already exists")
		return
	}
	*i = next
	writeJSON(w, http.StatusOK, i)
}

func (s *Server) archiveIssuer(w http.ResponseWriter, r *http.Request) {
	i, ok := s.Issuers[r.PathValue("id")]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found_error", "issuer not found")
		return
	}
	for _, rule := range s.Rules {
		if rule.ArchivedAt == nil && rule.IssuerID == i.ID {
			writeError(w, http.StatusBadRequest, invalidRequest, "a live federation rule uses this issuer")
			return
		}
	}
	if i.ArchivedAt == nil {
		t := now()
		i.ArchivedAt = &t
	}
	writeJSON(w, http.StatusOK, i)
}

// --- federation rules ---

func (s *Server) listRules(w http.ResponseWriter, r *http.Request) {
	all := live(s.Rules, r, func(rule *FederationRule) *time.Time { return rule.ArchivedAt })
	writePage(w, r, s.limit(r), all)
}

func (s *Server) ruleNamed(name, except string) bool {
	for _, rule := range s.Rules {
		if rule.Name == name && rule.ID != except && rule.ArchivedAt == nil {
			return true
		}
	}
	return false
}

// liveWorkspace reports whether id names a live workspace.
func (s *Server) liveWorkspace(id string) bool {
	ws, ok := s.Workspaces[id]
	return ok && ws.ArchivedAt == nil
}

// enabled returns the workspaces a rule is enabled in.
func enabled(rule *FederationRule) []string {
	out := slices.Clone(rule.WorkspaceIDs)
	if rule.WorkspaceID != nil {
		out = append(out, *rule.WorkspaceID)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// applyRule applies a create or update body to rule and validates it.
func (s *Server) applyRule(w http.ResponseWriter, body map[string]json.RawMessage, rule *FederationRule, create bool) bool {
	decodeRule(body, rule)
	if !s.applyRuleWorkspace(w, body, rule, create) {
		return false
	}
	if status, errType, message := s.ruleProblem(rule); status != 0 {
		writeError(w, status, errType, message)
		return false
	}
	return true
}

// decodeRule copies the plain fields of a create or update body to rule.
func decodeRule(body map[string]json.RawMessage, rule *FederationRule) {
	str(body, "name", &rule.Name)
	str(body, "description", &rule.Description)
	str(body, "oauth_scope", &rule.OAuthScope)
	if raw, ok := body["match"]; ok {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		rule.Match = m
	}
	if raw, ok := body["target"]; ok {
		var t RuleTarget
		_ = json.Unmarshal(raw, &t)
		rule.Target = t
	}
	if raw, ok := body["token_lifetime_seconds"]; ok {
		_ = json.Unmarshal(raw, &rule.TokenLifetimeSeconds)
	}
	if raw, ok := body["applies_to_all_workspaces"]; ok {
		_ = json.Unmarshal(raw, &rule.AppliesToAllWorkspaces)
	}
}

// applyRuleWorkspace applies the workspace_id of a body. An update cannot
// replace the workspace of a rule enabled in several.
func (s *Server) applyRuleWorkspace(w http.ResponseWriter, body map[string]json.RawMessage, rule *FederationRule, create bool) bool {
	var workspaceID string
	if !str(body, "workspace_id", &workspaceID) {
		return true
	}
	if !create && len(enabled(rule)) > 1 {
		writeError(w, http.StatusBadRequest, invalidRequest, "workspace_id: the rule is enabled in more than one workspace")
		return false
	}
	if !s.liveWorkspace(workspaceID) {
		writeError(w, http.StatusBadRequest, invalidRequest, "workspace_id: not found")
		return false
	}
	rule.WorkspaceID = &workspaceID
	rule.WorkspaceIDs = []string{workspaceID}
	if s.LegacyRuleWorkspace {
		rule.WorkspaceIDs = []string{}
	}
	return true
}

// ruleProblem returns why Anthropic would refuse rule, or a zero status.
func (s *Server) ruleProblem(rule *FederationRule) (status int, errType, message string) {
	switch {
	case !nameRE.MatchString(rule.Name):
		return http.StatusBadRequest, invalidRequest, "name: must match ^[a-z0-9-]+$"
	case consoleOnly(rule):
		return http.StatusForbidden, "permission_error", errConsoleOnly
	case !s.liveIssuer(rule.IssuerID):
		return http.StatusBadRequest, invalidRequest, "issuer_id: not found"
	case !s.liveServiceAccount(rule.Target.ServiceAccountID):
		return http.StatusBadRequest, invalidRequest, "target.service_account_id: not found"
	case matchProblem(rule.Match) != "":
		return http.StatusBadRequest, invalidRequest, matchProblem(rule.Match)
	case !rule.AppliesToAllWorkspaces && len(enabled(rule)) == 0:
		return http.StatusBadRequest, invalidRequest, "workspace_id: required unless applies_to_all_workspaces is true"
	case rule.TokenLifetimeSeconds < 60 || rule.TokenLifetimeSeconds > 86400:
		return http.StatusBadRequest, invalidRequest, "token_lifetime_seconds: out of range"
	}
	return 0, "", ""
}

func (s *Server) liveIssuer(id string) bool {
	i, ok := s.Issuers[id]
	return ok && i.ArchivedAt == nil
}

func (s *Server) liveServiceAccount(id string) bool {
	a, ok := s.ServiceAccounts[id]
	return ok && a.ArchivedAt == nil
}

// matchProblem returns why Anthropic would refuse a rule's match, or "": it
// needs a matcher besides the audience, and a condition must not be the
// constant true. The fake does not evaluate CEL, so it only recognizes the
// literal.
func matchProblem(m map[string]any) string {
	switch c, _ := m["condition"].(string); {
	case m["subject_prefix"] == nil && m["claims"] == nil && m["condition"] == nil:
		return "match: set at least one of subject_prefix, claims and condition"
	case strings.TrimSpace(c) == "true":
		return "match.condition: a constant-true expression is not allowed"
	}
	return ""
}

// errConsoleOnly is why Anthropic refuses an OAuth caller a rule whose
// scope only a Console session may manage.
const errConsoleOnly = "OAuth callers may only manage workspace:developer and workspace:inference rules"

// consoleOnly reports whether only a Console session may manage rule.
func consoleOnly(rule *FederationRule) bool {
	return !slices.Contains([]string{"workspace:developer", "workspace:inference"}, rule.OAuthScope)
}

func (s *Server) createRule(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if !decode(w, r, &body) {
		return
	}
	rule := &FederationRule{ID: s.id("fdrl_"), Type: "federation_rule", TokenLifetimeSeconds: 3600, WorkspaceIDs: []string{}, CreatedAt: now()}
	str(body, "issuer_id", &rule.IssuerID)
	if !s.applyRule(w, body, rule, true) {
		return
	}
	if s.ruleNamed(rule.Name, "") {
		writeError(w, http.StatusConflict, "conflict_error", "a rule with this name already exists")
		return
	}
	rule.Target.Type = "service_account"
	s.Rules[rule.ID] = rule
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) ruleByID(w http.ResponseWriter, id string) (*FederationRule, bool) {
	rule, ok := s.Rules[id]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found_error", "rule not found")
	}
	return rule, ok
}

func (s *Server) getRule(w http.ResponseWriter, r *http.Request) {
	if rule, ok := s.ruleByID(w, r.PathValue("id")); ok {
		writeJSON(w, http.StatusOK, rule)
	}
}

func (s *Server) updateRule(w http.ResponseWriter, r *http.Request) {
	rule, ok := s.ruleByID(w, r.PathValue("id"))
	if !ok {
		return
	}
	var body map[string]json.RawMessage
	if !decode(w, r, &body) {
		return
	}
	if rule.ArchivedAt != nil {
		writeError(w, http.StatusBadRequest, invalidRequest, "rule is archived")
		return
	}
	if _, ok := body["issuer_id"]; ok {
		writeError(w, http.StatusBadRequest, invalidRequest, "issuer_id is immutable")
		return
	}
	next := *rule
	next.WorkspaceIDs = slices.Clone(rule.WorkspaceIDs)
	if !s.applyRule(w, body, &next, false) {
		return
	}
	if s.ruleNamed(next.Name, rule.ID) {
		writeError(w, http.StatusConflict, "conflict_error", "a rule with this name already exists")
		return
	}
	*rule = next
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) archiveRule(w http.ResponseWriter, r *http.Request) {
	rule, ok := s.mutableRuleByID(w, r.PathValue("id"))
	if !ok {
		return
	}
	if rule.ArchivedAt == nil {
		t := now()
		rule.ArchivedAt = &t
		rule.WorkspaceIDs, rule.WorkspaceID, rule.AppliesToAllWorkspaces = []string{}, nil, false
	}
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) listRuleWorkspaces(w http.ResponseWriter, r *http.Request) {
	rule, ok := s.ruleByID(w, r.PathValue("id"))
	if !ok {
		return
	}
	// Only the explicit enablements: a legacy workspace_id or
	// applies_to_all_workspaces is reported on the rule itself.
	data := []map[string]any{}
	for _, id := range rule.WorkspaceIDs {
		data = append(data, map[string]any{typeField: "federation_rule_workspace", "federation_rule_id": rule.ID, "workspace_id": id, "workspace_name": s.Workspaces[id].Name, "created_at": rule.CreatedAt})
	}
	// The subresource returns the whole set without pagination.
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "next_page": nil})
}

func (s *Server) addRuleWorkspace(w http.ResponseWriter, r *http.Request) {
	rule, ok := s.ruleByID(w, r.PathValue("id"))
	if !ok {
		return
	}
	var body struct {
		WorkspaceID string `json:"workspace_id"`
	}
	if !decode(w, r, &body) {
		return
	}
	switch {
	case consoleOnly(rule):
		writeError(w, http.StatusForbidden, "permission_error", errConsoleOnly)
		return
	case rule.ArchivedAt != nil:
		writeError(w, http.StatusBadRequest, invalidRequest, "rule is archived")
		return
	case !s.liveWorkspace(body.WorkspaceID):
		writeError(w, http.StatusBadRequest, invalidRequest, "workspace_id: not found")
		return
	}
	if !slices.Contains(rule.WorkspaceIDs, body.WorkspaceID) {
		rule.WorkspaceIDs = append(rule.WorkspaceIDs, body.WorkspaceID)
	}
	writeJSON(w, http.StatusOK, map[string]any{typeField: "federation_rule_workspace", "federation_rule_id": rule.ID, "workspace_id": body.WorkspaceID, "created_at": now()})
}

func (s *Server) removeRuleWorkspace(w http.ResponseWriter, r *http.Request) {
	rule, ok := s.mutableRuleByID(w, r.PathValue("id"))
	if !ok {
		return
	}
	// Disabling is idempotent.
	wid := r.PathValue("wid")
	rule.WorkspaceIDs = slices.DeleteFunc(rule.WorkspaceIDs, func(id string) bool { return id == wid })
	if rule.WorkspaceID != nil && *rule.WorkspaceID == wid {
		rule.WorkspaceID = nil
	}
	writeJSON(w, http.StatusOK, map[string]string{typeField: "federation_rule_workspace_deleted", "federation_rule_id": rule.ID, "workspace_id": wid})
}

func (s *Server) mutableRuleByID(w http.ResponseWriter, id string) (*FederationRule, bool) {
	rule, ok := s.ruleByID(w, id)
	if !ok {
		return nil, false
	}
	if consoleOnly(rule) {
		writeError(w, http.StatusForbidden, "permission_error", errConsoleOnly)
		return nil, false
	}
	return rule, true
}

// --- helpers ---

func (s *Server) limit(r *http.Request) int {
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 && n < s.PageSize {
		return n
	}
	return s.PageSize
}

// live returns the objects of m sorted by ID, without the archived ones
// unless the request asks for them.
func live[T any](m map[string]*T, r *http.Request, archivedAt func(*T) *time.Time) []*T {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var out []*T
	for _, id := range ids {
		if archivedAt(m[id]) != nil && r.URL.Query().Get("include_archived") != "true" {
			continue
		}
		out = append(out, m[id])
	}
	return out
}

// writePage writes one page of all, starting at the page cursor.
func writePage[T any](w http.ResponseWriter, r *http.Request, size int, all []T) {
	start, _ := strconv.Atoi(r.URL.Query().Get("page"))
	start = min(max(start, 0), len(all))
	end := min(start+size, len(all))
	resp := map[string]any{"data": all[start:end], "next_page": nil}
	if end < len(all) {
		resp["next_page"] = strconv.Itoa(end)
	}
	writeJSON(w, http.StatusOK, resp)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, invalidRequest, "invalid JSON body")
		return false
	}
	return true
}

// str sets *dst from a string field of body, and reports whether the field
// was there and not null.
func str(body map[string]json.RawMessage, key string, dst *string) bool {
	raw, ok := body[key]
	if !ok || string(raw) == "null" {
		return false
	}
	return json.Unmarshal(raw, dst) == nil
}

func hasValue(body map[string]json.RawMessage, key, want string) bool {
	var got string
	return str(body, key, &got) && got == want
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Request-Id", "req_fake")
	out, err := json.Marshal(v)
	if err != nil {
		status, out = http.StatusInternalServerError, []byte(`{"type":"error","error":{"type":"api_error","message":"the fake cannot encode its answer"}}`)
	}
	w.WriteHeader(status)
	_, _ = w.Write(out)
}

func writeError(w http.ResponseWriter, status int, errType, message string) {
	writeJSON(w, status, map[string]any{
		typeField:    "error",
		"error":      map[string]string{typeField: errType, "message": message},
		"request_id": "req_fake",
	})
}

func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	body := map[string]string{"error": code}
	if description != "" {
		body["error_description"] = description
	}
	writeJSON(w, status, body)
}

func readAll(r *http.Request) []byte {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	return body
}

func newBody(body []byte) io.ReadCloser { return io.NopCloser(bytes.NewReader(body)) }

// ExchangesSoFar returns the token exchanges received so far.
func (s *Server) ExchangesSoFar() []Exchange {
	s.Lock()
	defer s.Unlock()
	return slices.Clone(s.Exchanges)
}
