// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package serviceaccount

import (
	"context"
	"encoding/json"
	"errors"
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

func newCR(name string, workspaces ...string) *v1alpha1.ServiceAccount {
	return &v1alpha1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: "anthropic-admin", Name: "example"},
		Spec: v1alpha1.ServiceAccountSpec{ForProvider: v1alpha1.ServiceAccountParameters{
			Name: name, WorkspaceIDs: workspaces,
		}},
	}
}

// explicit returns the explicit memberships of the service account as
// workspace ID → role.
func explicit(srv *anthropictest.Server, id string) map[string]string {
	srv.Lock()
	defer srv.Unlock()
	out := map[string]string{}
	for _, m := range srv.Memberships[id] {
		out[m.WorkspaceID] = m.WorkspaceRole
	}
	return out
}

func TestObserveNotFound(t *testing.T) {
	_, c := controllertest.Client(t)
	cr := newCR("ci")
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil || obs.ResourceExists || meta.GetExternalName(cr) != "" {
		t.Fatalf("Observe() = %+v, %v, external name %q; want no service account", obs, err, meta.GetExternalName(cr))
	}
}

func TestObserveAdoptsByName(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("ci")
	cr := newCR("ci")
	obs := controllertest.ObserveAdopted(t, NewExternal(c), cr, a.ID)
	if !obs.ResourceExists || !obs.ResourceUpToDate {
		t.Fatalf("Observe() = %+v, want an existing and up-to-date service account", obs)
	}
	if ptr.Deref(cr.Spec.ForProvider.OrganizationRole, "") != "developer" {
		t.Fatalf("organizationRole = %v, want it late-initialized", cr.Spec.ForProvider.OrganizationRole)
	}
	ws := cr.Status.AtProvider.Workspaces
	if len(ws) != 1 || ws[0].WorkspaceID != anthropictest.DefaultWorkspaceID || !ws[0].Implicit {
		t.Fatalf("status.atProvider.workspaces = %+v, want the implicit default membership", ws)
	}
}

func TestObserveAmbiguousName(t *testing.T) {
	srv, c := controllertest.Client(t)
	srv.AddServiceAccount("ci")
	a := srv.AddServiceAccount("other")
	srv.Lock()
	a.Name = "ci" // The fake refuses a duplicate name, which Anthropic may not.
	srv.Unlock()
	_, err := NewExternal(c).Observe(context.Background(), newCR("ci"))
	if err == nil || !strings.Contains(err.Error(), `2 live service accounts are named "ci"`) {
		t.Fatalf("Observe() error = %v, want the ambiguity", err)
	}
}

func TestObserveArchived(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("ci")
	srv.Lock()
	a.ArchivedAt = ptr.To(time.Now())
	srv.Unlock()
	for name, externalName := range map[string]string{"ByID": a.ID, "ByName": ""} {
		t.Run(name, func(t *testing.T) {
			cr := newCR("ci")
			meta.SetExternalName(cr, externalName)
			obs, err := NewExternal(c).Observe(context.Background(), cr)
			if err != nil || obs.ResourceExists {
				t.Fatalf("Observe() = %+v, %v; an archived service account does not exist", obs, err)
			}
		})
	}
}

func TestObserveWhileDeletingSkipsMemberships(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("ci")
	cr := newCR("ci", "wrkspc_elsewhere")
	meta.SetExternalName(cr, a.ID)
	cr.SetDeletionTimestamp(ptr.To(metav1.Now()))
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil || !obs.ResourceExists || !obs.ResourceUpToDate {
		t.Fatalf("Observe() = %+v, %v", obs, err)
	}
	if n := len(srv.RequestsTo("GET", "/v1/organizations/service_accounts/"+a.ID+"/workspaces")); n != 0 {
		t.Fatalf("Observe() of a deleting service account listed its memberships %d times", n)
	}
}

func TestCreate(t *testing.T) {
	srv, c := controllertest.Client(t)
	cr := newCR("ci")
	cr.Spec.ForProvider.Description = ptr.To("CI deploys")
	cr.Spec.ForProvider.OrganizationRole = ptr.To("developer")
	if _, err := NewExternal(c).Create(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	id := meta.GetExternalName(cr)
	srv.Lock()
	a, ok := srv.ServiceAccounts[id]
	srv.Unlock()
	if !ok || a.Name != "ci" || a.Description != "CI deploys" || a.OrganizationRole != "developer" {
		t.Fatalf("Create() made %+v under external name %q", a, id)
	}
}

func TestCreateAdminRefused(t *testing.T) {
	srv, c := controllertest.Client(t)
	cr := newCR("ci")
	cr.Spec.ForProvider.OrganizationRole = ptr.To("admin")
	if _, err := NewExternal(c).Create(context.Background(), cr); !errors.Is(err, anthropic.ErrAdminRole) {
		t.Fatalf("Create() error = %v, want %v", err, anthropic.ErrAdminRole)
	}
	if n := len(srv.RequestsTo("POST", "/v1/organizations/service_accounts")); n != 0 {
		t.Fatalf("Create() of an admin service account sent %d requests", n)
	}
}

func TestCreateNameTaken(t *testing.T) {
	srv, c := controllertest.Client(t)
	srv.AddServiceAccount("ci")
	_, err := NewExternal(c).Create(context.Background(), newCR("ci"))
	if !anthropic.IsConflict(err) {
		t.Fatalf("Create() error = %v, want a conflict", err)
	}
}

// workspaceUser is the role of the implicit default-workspace membership.
const workspaceUser = "workspace_user"

// TestMemberships drives the explicit memberships to exactly the listed
// workspaces: one is added, one has its role changed, one not listed is
// removed, and the default workspace, where the account is only an implicit
// workspace_user, gets the listed role.
func TestMemberships(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("ci")
	add, change, stale := srv.AddWorkspace("add"), srv.AddWorkspace("change"), srv.AddWorkspace("stale")
	srv.Lock()
	srv.Memberships[a.ID] = []anthropictest.Membership{
		{ServiceAccountID: a.ID, WorkspaceID: change.ID, WorkspaceRole: workspaceUser},
		{ServiceAccountID: a.ID, WorkspaceID: stale.ID, WorkspaceRole: defaultWorkspaceRole},
	}
	srv.Unlock()
	cr := newCR("ci", add.ID, change.ID, anthropictest.DefaultWorkspaceID)
	cr.Spec.ForProvider.WorkspaceRole = ptr.To(defaultWorkspaceRole)
	meta.SetExternalName(cr, a.ID)

	updateMemberships(t, NewExternal(c), cr)
	want := map[string]string{
		add.ID: defaultWorkspaceRole, change.ID: defaultWorkspaceRole,
		// The implicit membership has the role workspace_user.
		anthropictest.DefaultWorkspaceID: defaultWorkspaceRole,
	}
	if got := explicit(srv, a.ID); !maps.Equal(got, want) {
		t.Fatalf("memberships after Update() = %v, want %v", got, want)
	}
	if n := len(srv.RequestsTo("DELETE", "/v1/organizations/service_accounts/"+a.ID+"/workspaces/"+anthropictest.DefaultWorkspaceID)); n != 0 {
		t.Fatal("Update() removed the implicit membership")
	}
	for _, r := range srv.RequestsTo("POST", "/v1/organizations/service_accounts/"+a.ID) {
		if r.Path == "/v1/organizations/service_accounts/"+a.ID {
			t.Fatalf("Update() updated a service account whose fields did not change: %s", r.Body)
		}
	}

	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil || !obs.ResourceUpToDate {
		t.Fatalf("Observe() after Update() = %+v, %v", obs, err)
	}
}

// TestMembershipsUnsetRole adopts a service account without a workspaceRole in the
// spec: the roles it has in listed workspaces stay, also the implicit one, and
// only a new membership gets the default role.
func TestMembershipsUnsetRole(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("ci")
	add, user, admin := srv.AddWorkspace("add"), srv.AddWorkspace("user"), srv.AddWorkspace("admin")
	srv.Lock()
	srv.Memberships[a.ID] = []anthropictest.Membership{
		{ServiceAccountID: a.ID, WorkspaceID: user.ID, WorkspaceRole: workspaceUser},
		{ServiceAccountID: a.ID, WorkspaceID: admin.ID, WorkspaceRole: "workspace_admin"},
	}
	srv.Unlock()
	cr := newCR("ci", user.ID, admin.ID, anthropictest.DefaultWorkspaceID)
	meta.SetExternalName(cr, a.ID)
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil || !obs.ResourceUpToDate {
		t.Fatalf("Observe() = %+v, %v; want roles that the spec does not set left alone", obs, err)
	}

	cr.Spec.ForProvider.WorkspaceIDs = append(cr.Spec.ForProvider.WorkspaceIDs, add.ID)
	controllertest.UpdateObserved(t, NewExternal(c), cr)
	want := map[string]string{user.ID: workspaceUser, admin.ID: "workspace_admin", add.ID: defaultWorkspaceRole}
	if got := explicit(srv, a.ID); !maps.Equal(got, want) {
		t.Fatalf("memberships after Update() = %v, want %v", got, want)
	}
}

func TestMembershipsRole(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("ci")
	w := srv.AddWorkspace("apps")
	cr := newCR("ci", w.ID)
	cr.Spec.ForProvider.WorkspaceRole = ptr.To(workspaceUser)
	meta.SetExternalName(cr, a.ID)
	controllertest.UpdateObserved(t, NewExternal(c), cr)
	if got := explicit(srv, a.ID); got[w.ID] != workspaceUser {
		t.Fatalf("memberships = %v, want %s as workspace_user", got, w.ID)
	}
}

// updateMemberships expects the memberships to differ from the spec and
// corrects them.
func updateMemberships(t *testing.T, e managed.TypedExternalClient[*v1alpha1.ServiceAccount], cr *v1alpha1.ServiceAccount) {
	t.Helper()
	obs, err := e.Observe(context.Background(), cr)
	if err != nil || obs.ResourceUpToDate || obs.Diff != "workspaceIds" {
		t.Fatalf("Observe() = %+v, %v; want the workspaces to differ", obs, err)
	}
	if _, err := e.Update(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
}

func TestMembershipsUnmanagedWithoutWorkspaceIDs(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("ci")
	w := srv.AddWorkspace("apps")
	srv.Lock()
	srv.Memberships[a.ID] = []anthropictest.Membership{{ServiceAccountID: a.ID, WorkspaceID: w.ID, WorkspaceRole: workspaceUser}}
	srv.Unlock()
	cr := newCR("ci")
	meta.SetExternalName(cr, a.ID)
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil || !obs.ResourceUpToDate {
		t.Fatalf("Observe() = %+v, %v, want unmanaged memberships", obs, err)
	}
}

func TestMembershipsClearExplicit(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("ci")
	apps, data := srv.AddWorkspace("apps"), srv.AddWorkspace("data")
	srv.Lock()
	srv.Memberships[a.ID] = []anthropictest.Membership{
		{ServiceAccountID: a.ID, WorkspaceID: apps.ID, WorkspaceRole: workspaceUser},
		{ServiceAccountID: a.ID, WorkspaceID: data.ID, WorkspaceRole: "workspace_admin"},
	}
	srv.Unlock()
	cr := newCR("ci")
	cr.Spec.ForProvider.WorkspaceIDs = []string{}
	meta.SetExternalName(cr, a.ID)
	updateMemberships(t, NewExternal(c), cr)
	if got := explicit(srv, a.ID); len(got) != 0 {
		t.Fatalf("explicit memberships after clearing = %v", got)
	}
	if n := len(srv.RequestsTo("DELETE", "/v1/organizations/service_accounts/"+a.ID+"/workspaces/"+anthropictest.DefaultWorkspaceID)); n != 0 {
		t.Fatal("attempted to remove the implicit membership")
	}
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil || !obs.ResourceUpToDate {
		t.Fatalf("Observe() after clearing = %+v, %v, want up to date", obs, err)
	}
	if got := cr.Status.AtProvider.Workspaces; len(got) != 1 || !got[0].Implicit || got[0].WorkspaceID != anthropictest.DefaultWorkspaceID {
		t.Fatalf("memberships after clearing = %+v, want only the implicit default", got)
	}
}

// TestUpdateKeepsConsoleAdmin changes the description of an admin service
// account made in the Console: the unchanged admin role is not sent, because
// Anthropic refuses it from the provider.
func TestUpdateKeepsConsoleAdmin(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("ci")
	srv.Lock()
	a.OrganizationRole = "admin"
	srv.Unlock()
	cr := newCR("ci")
	cr.Spec.ForProvider.Description = ptr.To("new")
	meta.SetExternalName(cr, a.ID)
	e := NewExternal(c)
	obs, err := e.Observe(context.Background(), cr)
	if err != nil || obs.Diff != "description" {
		t.Fatalf("Observe() = %+v, %v; want the description to differ", obs, err)
	}
	if _, err := e.Update(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	for _, r := range srv.RequestsTo("POST", "/v1/organizations/service_accounts/"+a.ID) {
		if r.Path == "/v1/organizations/service_accounts/"+a.ID {
			if err := json.Unmarshal([]byte(r.Body), &body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, ok := body["organization_role"]; ok || body["description"] != "new" {
		t.Fatalf("update body = %v, want only the description", body)
	}
}

func TestUpdateRefusesRename(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("old")
	cr := newCR("new")
	meta.SetExternalName(cr, a.ID)
	e := NewExternal(c)
	obs, err := e.Observe(context.Background(), cr)
	if err != nil || obs.Diff != "name" {
		t.Fatalf("Observe() = %+v, %v", obs, err)
	}
	if _, err := e.Update(context.Background(), cr); err == nil || !strings.Contains(err.Error(), "cannot rename") {
		t.Fatalf("Update() error = %v, want the rename refusal", err)
	}
}

func TestDelete(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("ci")
	cr := newCR("ci")
	meta.SetExternalName(cr, a.ID)
	controllertest.DeleteAndObserveGone(t, NewExternal(c), cr)
}

func TestDeleteWhileTargeted(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("ci")
	i := srv.AddIssuer("cluster", "https://issuer.example")
	srv.AddRule("ci", i.ID, a.ID, anthropictest.DefaultWorkspaceID)
	cr := newCR("ci")
	meta.SetExternalName(cr, a.ID)
	_, err := NewExternal(c).Delete(context.Background(), cr)
	if !anthropic.IsBadRequest(err) {
		t.Fatalf("Delete() error = %v, want Anthropic's refusal while a rule targets it", err)
	}
}

func TestDeleteGone(t *testing.T) {
	_, c := controllertest.Client(t)
	cr := newCR("ci")
	meta.SetExternalName(cr, "svac_missing")
	if _, err := NewExternal(c).Delete(context.Background(), cr); err != nil {
		t.Fatalf("Delete() of a service account that is gone = %v", err)
	}
}

func TestMembershipChanges(t *testing.T) {
	observed := []anthropic.Membership{
		{WorkspaceID: "wrkspc_default", WorkspaceRole: workspaceUser, Implicit: true},
		{WorkspaceID: "wrkspc_a", WorkspaceRole: defaultWorkspaceRole},
		{WorkspaceID: "wrkspc_b", WorkspaceRole: defaultWorkspaceRole},
	}
	p := v1alpha1.ServiceAccountParameters{WorkspaceIDs: []string{"wrkspc_c", "wrkspc_a", "wrkspc_c"}}
	add, remove := membershipChanges(p, observed)
	if !slices.Equal(add, []string{"wrkspc_c"}) || !slices.Equal(remove, []string{"wrkspc_b"}) {
		t.Fatalf("membershipChanges() = %v, %v", add, remove)
	}
}

func TestObserveWithoutLateInitializeKeepsSpec(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("ci")
	cr := newCR("ci")
	controllertest.WithoutLateInitialize(cr)
	controllertest.ObserveAdopted(t, NewExternal(c), cr, a.ID)
	if p := cr.Spec.ForProvider; p.OrganizationRole != nil || p.Description != nil {
		t.Fatalf("spec = %+v; want it left unset without LateInitialize", p)
	}
}

// TestObserveRefusesOwnServiceAccount leaves the service account the provider
// signs in with alone, however a resource reaches it: a changed role or a
// removed membership would lock the provider out.
func TestObserveRefusesOwnServiceAccount(t *testing.T) {
	for name, tc := range map[string]struct{ byID, deleted bool }{
		"ByName":  {},
		"ByID":    {byID: true},
		"Deleted": {byID: true, deleted: true},
	} {
		t.Run(name, func(t *testing.T) {
			srv, c := controllertest.Client(t)
			srv.Lock()
			own := srv.ServiceAccounts[srv.Rules[anthropictest.FederationRuleID].Target.ServiceAccountID]
			srv.Unlock()
			cr := newCR(own.Name, "wrkspc_elsewhere")
			cr.Spec.ForProvider.OrganizationRole = ptr.To("developer")
			if tc.byID {
				meta.SetExternalName(cr, own.ID)
			}
			if tc.deleted {
				cr.SetDeletionTimestamp(ptr.To(metav1.Now()))
			}
			if _, err := NewExternal(c).Observe(context.Background(), cr); err == nil || !strings.Contains(err.Error(), "signs in with") {
				t.Fatalf("Observe() error = %v, want the provider's own service account refused", err)
			}
			if n := len(srv.RequestsTo("POST", "/v1/organizations/service_accounts")); n != 0 {
				t.Fatalf("Observe() of the provider's own service account wrote %d times", n)
			}
		})
	}
}

// TestObserveNeedsOwnRule fails when the provider cannot tell which service
// account is its own, instead of managing one that might be.
func TestObserveNeedsOwnRule(t *testing.T) {
	srv, c := controllertest.Client(t)
	a := srv.AddServiceAccount("ci")
	srv.Fail("GET", "/v1/organizations/federation_rules/"+anthropictest.FederationRuleID, 500, "api_error")
	cr := newCR("ci")
	meta.SetExternalName(cr, a.ID)
	if obs, err := NewExternal(c).Observe(context.Background(), cr); err == nil {
		t.Fatalf("Observe() = %+v, want an error while the provider's own rule cannot be read", obs)
	}
}

// TestMembershipChangesImplicitRole accepts the implicit membership in the
// default workspace only when it has the role the spec asks for.
func TestMembershipChangesImplicitRole(t *testing.T) {
	observed := []anthropic.Membership{{WorkspaceID: "wrkspc_default", WorkspaceRole: workspaceUser, Implicit: true}}
	for role, want := range map[string][]string{
		workspaceUser:         nil,
		"workspace_developer": {"wrkspc_default"},
	} {
		t.Run(role, func(t *testing.T) {
			p := v1alpha1.ServiceAccountParameters{WorkspaceIDs: []string{"wrkspc_default"}, WorkspaceRole: ptr.To(role)}
			add, remove := membershipChanges(p, observed)
			if !slices.Equal(add, want) || len(remove) != 0 {
				t.Fatalf("membershipChanges() = %v, %v; want %v and nothing removed", add, remove, want)
			}
		})
	}
}
