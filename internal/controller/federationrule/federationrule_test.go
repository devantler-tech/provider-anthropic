// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package federationrule

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/devantler-tech/provider-anthropic/apis/v1alpha1"
	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic"
	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic/anthropictest"
	"github.com/devantler-tech/provider-anthropic/internal/controller/controllertest"
)

const subject = "system:serviceaccount:apps:app"

// fixture is an issuer, a service account and a workspace a rule can use.
type fixture struct {
	srv       *anthropictest.Server
	c         *anthropic.Client
	issuer    string
	account   string
	workspace string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	srv, c := controllertest.Client(t)
	return fixture{
		srv: srv, c: c,
		issuer:    srv.AddIssuer("cluster", "https://oidc.example.com").ID,
		account:   srv.AddServiceAccount("ci").ID,
		workspace: srv.AddWorkspace("apps").ID,
	}
}

func (f fixture) cr(name string) *v1alpha1.FederationRule {
	return &v1alpha1.FederationRule{
		ObjectMeta: metav1.ObjectMeta{Namespace: "anthropic-admin", Name: "example"},
		Spec: v1alpha1.FederationRuleSpec{ForProvider: v1alpha1.FederationRuleParameters{
			Name:        name,
			IssuerID:    ptr.To(f.issuer),
			Match:       v1alpha1.FederationRuleMatch{SubjectPrefix: ptr.To(subject)},
			Target:      v1alpha1.FederationRuleTarget{ServiceAccountID: ptr.To(f.account)},
			WorkspaceID: ptr.To(f.workspace),
			OAuthScope:  "workspace:developer",
		}},
	}
}

func (f fixture) rule(id string) *anthropictest.FederationRule {
	f.srv.Lock()
	defer f.srv.Unlock()
	r := *f.srv.Rules[id]
	return &r
}

// wantDetails checks the connection details have exactly the four keys.
func wantDetails(t *testing.T, got managed.ConnectionDetails, ruleID, accountID, workspaceID string) {
	t.Helper()
	want := map[string]string{
		"FEDERATION_RULE_ID": ruleID,
		"ORGANIZATION_ID":    anthropictest.OrganizationID,
		"SERVICE_ACCOUNT_ID": accountID,
		"WORKSPACE_ID":       workspaceID,
	}
	if !slices.Equal(slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want))) {
		t.Fatalf("connection detail keys = %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
	for k, v := range want {
		if string(got[k]) != v {
			t.Errorf("connection detail %s = %q, want %q", k, got[k], v)
		}
	}
}

func TestConnectionDetailKeys(t *testing.T) {
	keys := []string{v1alpha1.ConnectionKeyFederationRuleID, v1alpha1.ConnectionKeyOrganizationID, v1alpha1.ConnectionKeyServiceAccountID, v1alpha1.ConnectionKeyWorkspaceID}
	if !slices.Equal(keys, []string{"FEDERATION_RULE_ID", "ORGANIZATION_ID", "SERVICE_ACCOUNT_ID", "WORKSPACE_ID"}) {
		t.Fatalf("connection detail keys = %v", keys)
	}
}

func TestObserveNotFound(t *testing.T) {
	f := newFixture(t)
	cr := f.cr("ci")
	obs, err := NewExternal(f.c).Observe(context.Background(), cr)
	if err != nil || obs.ResourceExists || meta.GetExternalName(cr) != "" {
		t.Fatalf("Observe() = %+v, %v; want no rule", obs, err)
	}
}

func TestObserveAdoptsByName(t *testing.T) {
	f := newFixture(t)
	r := f.srv.AddRule("ci", f.issuer, f.account, f.workspace)
	cr := f.cr("ci")
	obs, err := NewExternal(f.c).Observe(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	if !obs.ResourceExists || !obs.ResourceUpToDate || !obs.ResourceLateInitialized || meta.GetExternalName(cr) != r.ID {
		t.Fatalf("Observe() = %+v (diff %q), external name %q; want %s adopted", obs, obs.Diff, meta.GetExternalName(cr), r.ID)
	}
	if ptr.Deref(cr.Spec.ForProvider.TokenLifetimeSeconds, 0) != 3600 || cr.Spec.ForProvider.Description == nil {
		t.Fatalf("late-initialized spec = %+v", cr.Spec.ForProvider)
	}
	if a := cr.Status.AtProvider; a.ID != r.ID || !slices.Equal(a.WorkspaceIDs, []string{f.workspace}) {
		t.Fatalf("status.atProvider = %+v", a)
	}
	// The observed match shows exactly what the live rule matches, so that
	// an adopted rule's spec can be written to match it before any update.
	if m := cr.Status.AtProvider.Match; m == nil || ptr.Deref(m.SubjectPrefix, "") != "system:serviceaccount:apps:app" ||
		m.Audience != nil || m.Claims != nil || m.Condition != nil {
		t.Fatalf("status.atProvider.match = %+v, want only the live subject prefix", m)
	}
	wantDetails(t, obs.ConnectionDetails, r.ID, f.account, f.workspace)
}

func TestObserveAmbiguousName(t *testing.T) {
	f := newFixture(t)
	f.srv.AddRule("ci", f.issuer, f.account, f.workspace)
	r := f.srv.AddRule("other", f.issuer, f.account, f.workspace)
	f.srv.Lock()
	f.srv.Rules[r.ID].Name = "ci"
	f.srv.Unlock()
	_, err := NewExternal(f.c).Observe(context.Background(), f.cr("ci"))
	if err == nil || !strings.Contains(err.Error(), `2 live federation rules are named "ci"`) {
		t.Fatalf("Observe() error = %v, want the ambiguity", err)
	}
}

func TestObserveArchived(t *testing.T) {
	f := newFixture(t)
	r := f.srv.AddRule("ci", f.issuer, f.account, f.workspace)
	f.srv.Lock()
	f.srv.Rules[r.ID].ArchivedAt = ptr.To(time.Now())
	f.srv.Unlock()
	for name, externalName := range map[string]string{"ByID": r.ID, "ByName": ""} {
		t.Run(name, func(t *testing.T) {
			cr := f.cr("ci")
			meta.SetExternalName(cr, externalName)
			obs, err := NewExternal(f.c).Observe(context.Background(), cr)
			if err != nil || obs.ResourceExists {
				t.Fatalf("Observe() = %+v, %v; an archived rule does not exist", obs, err)
			}
		})
	}
}

func TestCreate(t *testing.T) {
	f := newFixture(t)
	cr := f.cr("ci")
	cr.Spec.ForProvider.OAuthScope = "workspace:inference"
	cre, err := NewExternal(f.c).Create(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	id := meta.GetExternalName(cr)
	r := f.rule(id)
	if r.Name != "ci" || r.IssuerID != f.issuer || r.Target.ServiceAccountID != f.account || r.OAuthScope != "workspace:inference" ||
		r.Match["subject_prefix"] != subject || r.AppliesToAllWorkspaces {
		t.Fatalf("Create() made %+v", r)
	}
	wantDetails(t, cre.ConnectionDetails, id, f.account, f.workspace)
	obs, err := NewExternal(f.c).Observe(context.Background(), cr)
	if err != nil || !obs.ResourceUpToDate {
		t.Fatalf("Observe() after Create() = %+v, %v", obs, err)
	}
}

func TestCreateAppliesToAllWorkspaces(t *testing.T) {
	f := newFixture(t)
	cr := f.cr("ci")
	cr.Spec.ForProvider.WorkspaceID = nil
	cr.Spec.ForProvider.AppliesToAllWorkspaces = ptr.To(true)
	cre, err := NewExternal(f.c).Create(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	if !f.rule(meta.GetExternalName(cr)).AppliesToAllWorkspaces {
		t.Fatal("Create() did not make a rule for every workspace")
	}
	wantDetails(t, cre.ConnectionDetails, meta.GetExternalName(cr), f.account, "")
}

// TestCreateLegacyWorkspace creates a rule that Anthropic binds to its
// workspace only through the legacy workspace_id.
func TestCreateLegacyWorkspace(t *testing.T) {
	f := newFixture(t)
	f.srv.LegacyRuleWorkspace = true
	cr := f.cr("ci")
	cre, err := NewExternal(f.c).Create(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	if r := f.rule(meta.GetExternalName(cr)); len(r.WorkspaceIDs) != 0 {
		t.Fatalf("the fake listed workspaces %v for a legacy rule", r.WorkspaceIDs)
	}
	wantDetails(t, cre.ConnectionDetails, meta.GetExternalName(cr), f.account, f.workspace)
	obs, err := NewExternal(f.c).Observe(context.Background(), cr)
	if err != nil || !obs.ResourceUpToDate {
		t.Fatalf("Observe() of a legacy rule = %+v (diff %q), %v", obs, obs.Diff, err)
	}
}

func TestCreateUnresolved(t *testing.T) {
	f := newFixture(t)
	cases := map[string]func(*v1alpha1.FederationRuleParameters){
		"issuerId":                func(p *v1alpha1.FederationRuleParameters) { p.IssuerID = nil },
		"target.serviceAccountId": func(p *v1alpha1.FederationRuleParameters) { p.Target.ServiceAccountID = nil },
		"workspaceId":             func(p *v1alpha1.FederationRuleParameters) { p.WorkspaceID = nil },
	}
	for field, unset := range cases {
		t.Run(field, func(t *testing.T) {
			cr := f.cr("ci")
			unset(&cr.Spec.ForProvider)
			_, err := NewExternal(f.c).Create(context.Background(), cr)
			if err == nil || !strings.Contains(err.Error(), "spec.forProvider."+field+" is not resolved") {
				t.Fatalf("Create() error = %v", err)
			}
		})
	}
	if n := len(f.srv.RequestsTo("POST", "/v1/organizations/federation_rules")); n != 0 {
		t.Fatalf("Create() of an unresolved rule sent %d requests", n)
	}
}

func TestCreateNameTaken(t *testing.T) {
	f := newFixture(t)
	f.srv.AddRule("ci", f.issuer, f.account, f.workspace)
	if _, err := NewExternal(f.c).Create(context.Background(), f.cr("ci")); !anthropic.IsConflict(err) {
		t.Fatalf("Create() error = %v, want a conflict", err)
	}
}

// TestUpdateNarrowsWorkspaces moves a rule enabled in two workspaces to a
// third: Anthropic replaces only a single enablement, so one is disabled
// first.
func TestUpdateNarrowsWorkspaces(t *testing.T) {
	f := newFixture(t)
	second := f.srv.AddWorkspace("second").ID
	third := f.srv.AddWorkspace("third").ID
	r := f.srv.AddRule("ci", f.issuer, f.account, f.workspace)
	f.srv.Lock()
	f.srv.Rules[r.ID].WorkspaceIDs = []string{f.workspace, second}
	f.srv.Rules[r.ID].WorkspaceID = nil
	f.srv.Unlock()
	cr := f.cr("ci")
	cr.Spec.ForProvider.WorkspaceID = ptr.To(third)
	meta.SetExternalName(cr, r.ID)
	e := NewExternal(f.c)
	obs, err := e.Observe(context.Background(), cr)
	if err != nil || obs.Diff != "workspaces" {
		t.Fatalf("Observe() = %+v, %v; want the workspaces to differ", obs, err)
	}
	wantDetails(t, obs.ConnectionDetails, r.ID, f.account, "")
	upd, err := e.Update(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.rule(r.ID); !slices.Equal(got.WorkspaceIDs, []string{third}) {
		t.Fatalf("rule enabled in %v after Update(), want only %s", got.WorkspaceIDs, third)
	}
	wantDetails(t, upd.ConnectionDetails, r.ID, f.account, third)
	if n := len(f.srv.RequestsTo("DELETE", "/v1/organizations/federation_rules/"+r.ID+"/workspaces/")); n != 1 {
		t.Fatalf("Update() disabled %d workspaces, want 1", n)
	}
}

func TestUpdateFromAllWorkspaces(t *testing.T) {
	f := newFixture(t)
	r := f.srv.AddRule("ci", f.issuer, f.account, f.workspace)
	f.srv.Lock()
	f.srv.Rules[r.ID].AppliesToAllWorkspaces = true
	f.srv.Rules[r.ID].WorkspaceIDs = nil
	f.srv.Rules[r.ID].WorkspaceID = nil
	f.srv.Unlock()
	cr := f.cr("ci")
	meta.SetExternalName(cr, r.ID)
	e := NewExternal(f.c)
	if _, err := e.Observe(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Update(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	if got := f.rule(r.ID); got.AppliesToAllWorkspaces || !slices.Equal(got.WorkspaceIDs, []string{f.workspace}) {
		t.Fatalf("rule after Update() applies to all %v, workspaces %v", got.AppliesToAllWorkspaces, got.WorkspaceIDs)
	}
}

// TestUpdateSendsOnlyChangedFields changes the token lifetime: the
// description Observe late-initialized and the unchanged fields stay out.
func TestUpdateSendsOnlyChangedFields(t *testing.T) {
	f := newFixture(t)
	r := f.srv.AddRule("ci", f.issuer, f.account, f.workspace)
	cr := f.cr("ci")
	cr.Spec.ForProvider.TokenLifetimeSeconds = ptr.To[int64](900)
	meta.SetExternalName(cr, r.ID)
	e := NewExternal(f.c)
	obs, err := e.Observe(context.Background(), cr)
	if err != nil || obs.Diff != "tokenLifetimeSeconds" {
		t.Fatalf("Observe() = %+v, %v", obs, err)
	}
	if _, err := e.Update(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	for _, req := range f.srv.RequestsTo("POST", "/v1/organizations/federation_rules/"+r.ID) {
		if req.Path == "/v1/organizations/federation_rules/"+r.ID {
			if err := json.Unmarshal([]byte(req.Body), &body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(body) != 1 || body["token_lifetime_seconds"] != float64(900) {
		t.Fatalf("update body = %v, want only the token lifetime", body)
	}
}

func TestUpdateWithoutChange(t *testing.T) {
	f := newFixture(t)
	r := f.srv.AddRule("ci", f.issuer, f.account, f.workspace)
	cr := f.cr("ci")
	meta.SetExternalName(cr, r.ID)
	e := NewExternal(f.c)
	if _, err := e.Observe(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	upd, err := e.Update(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(f.srv.RequestsTo("POST", "/v1/organizations/federation_rules/")); n != 0 {
		t.Fatalf("Update() without a change sent %d requests", n)
	}
	wantDetails(t, upd.ConnectionDetails, r.ID, f.account, f.workspace)
}

func TestUpdateRefusesIssuerChange(t *testing.T) {
	f := newFixture(t)
	other := f.srv.AddIssuer("other", "https://other.example.com").ID
	r := f.srv.AddRule("ci", f.issuer, f.account, f.workspace)
	cr := f.cr("ci")
	cr.Spec.ForProvider.IssuerID = ptr.To(other)
	meta.SetExternalName(cr, r.ID)
	e := NewExternal(f.c)
	obs, err := e.Observe(context.Background(), cr)
	if err != nil || obs.Diff != "issuerId" {
		t.Fatalf("Observe() = %+v, %v", obs, err)
	}
	if _, err := e.Update(context.Background(), cr); err == nil || !strings.Contains(err.Error(), "cannot move a rule to another issuer") {
		t.Fatalf("Update() error = %v, want the issuer refusal", err)
	}
	if n := len(f.srv.RequestsTo("POST", "/v1/organizations/federation_rules/")); n != 0 {
		t.Fatalf("Update() sent %d requests for a change Anthropic cannot make", n)
	}
}

func TestDelete(t *testing.T) {
	f := newFixture(t)
	r := f.srv.AddRule("ci", f.issuer, f.account, f.workspace)
	cr := f.cr("ci")
	meta.SetExternalName(cr, r.ID)
	if _, err := NewExternal(f.c).Delete(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	if f.rule(r.ID).ArchivedAt == nil {
		t.Fatal("Delete() did not archive the rule")
	}
	obs, err := NewExternal(f.c).Observe(context.Background(), cr)
	if err != nil || obs.ResourceExists {
		t.Fatalf("Observe() after Delete() = %+v, %v", obs, err)
	}
}

func TestDeleteGone(t *testing.T) {
	f := newFixture(t)
	cr := f.cr("ci")
	meta.SetExternalName(cr, "fdrl_missing")
	if _, err := NewExternal(f.c).Delete(context.Background(), cr); err != nil {
		t.Fatalf("Delete() of a rule that is gone = %v", err)
	}
}

func TestObserveWithoutLateInitializeKeepsSpec(t *testing.T) {
	f := newFixture(t)
	r := f.srv.AddRule("ci", f.issuer, f.account, f.workspace)
	cr := f.cr("ci")
	controllertest.WithoutLateInitialize(cr)
	obs, err := NewExternal(f.c).Observe(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	if !obs.ResourceLateInitialized || meta.GetExternalName(cr) != r.ID {
		t.Fatalf("Observe() = %+v, external name %q; want %s adopted", obs, meta.GetExternalName(cr), r.ID)
	}
	if p := cr.Spec.ForProvider; p.TokenLifetimeSeconds != nil || p.Description != nil {
		t.Fatalf("spec = %+v; want it left unset without LateInitialize", p)
	}
}

func TestObserveRefusesConsoleOnlyRule(t *testing.T) {
	f := newFixture(t)
	r := f.srv.AddRule("ci", f.issuer, f.account, f.workspace)
	f.srv.Lock()
	f.srv.Rules[r.ID].OAuthScope = "org:admin"
	f.srv.Unlock()
	cr := f.cr("ci")
	// A rule only the Console may change is never adopted: every update
	// would fail, and a delete could lock the provider out.
	if _, err := NewExternal(f.c).Observe(context.Background(), cr); err == nil || !strings.Contains(err.Error(), "only the Console") {
		t.Fatalf("Observe() error = %v, want the org:admin rule refused", err)
	}
}

func TestObserveRefusesOwnRule(t *testing.T) {
	f := newFixture(t)
	r := f.srv.AddRule("ci", f.issuer, f.account, f.workspace)
	f.srv.Lock()
	own := *f.srv.Rules[r.ID]
	own.ID = anthropictest.FederationRuleID
	f.srv.Rules[own.ID] = &own
	delete(f.srv.Rules, r.ID)
	f.srv.Unlock()
	cr := f.cr("ci")
	if _, err := NewExternal(f.c).Observe(context.Background(), cr); err == nil || !strings.Contains(err.Error(), "signs in with") {
		t.Fatalf("Observe() error = %v, want the provider's own rule refused", err)
	}
}
