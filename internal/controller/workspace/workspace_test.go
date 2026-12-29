// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package workspace

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpfake "github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/devantler-tech/provider-anthropic/apis/v1alpha1"
	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic"
	"github.com/devantler-tech/provider-anthropic/internal/controller/controllertest"
)

// name is the name of the workspace the tests manage.
const name = "apps"

// global is the inference geo that is not "us".
const global = "global"

func newCR(workspaceName string) *v1alpha1.Workspace {
	return &v1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Namespace: "anthropic-admin", Name: "example"},
		Spec:       v1alpha1.WorkspaceSpec{ForProvider: v1alpha1.WorkspaceParameters{Name: workspaceName}},
	}
}

func TestObserveNotFound(t *testing.T) {
	_, c := controllertest.Client(t)
	cr := newCR(name)
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	if obs.ResourceExists {
		t.Fatal("Observe() found a workspace that does not exist")
	}
	if meta.GetExternalName(cr) != "" {
		t.Fatalf("Observe() set external name %q", meta.GetExternalName(cr))
	}
}

// A failed lookup tells us nothing about availability. A confirmed absence
// must clear Ready even when Create will never run to set Creating.
func TestObserveOnlyReadiness(t *testing.T) {
	srv, c := controllertest.Client(t)
	w := srv.AddWorkspace(name)
	cr := newCR(name)
	meta.SetExternalName(cr, w.ID)
	cr.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionObserve})
	cr.SetFinalizers([]string{managed.FinalizerName})

	scheme := runtime.NewScheme()
	if err := v1alpha1.SchemeBuilder.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).WithStatusSubresource(cr).Build()
	connect := managed.TypedExternalConnectorFn[*v1alpha1.Workspace](func(context.Context, *v1alpha1.Workspace) (managed.TypedExternalClient[*v1alpha1.Workspace], error) {
		return NewExternal(c), nil
	})
	r := managed.NewReconciler(&xpfake.Manager{Client: kube, Scheme: scheme},
		resource.ManagedKind(v1alpha1.WorkspaceGroupVersionKind),
		managed.WithInitializers(), managed.WithManagementPolicies(), managed.WithTypedExternalConnector(connect))
	req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(cr)}
	check := func(ready, synced corev1.ConditionStatus) {
		t.Helper()
		_, err := r.Reconcile(t.Context(), req)
		got := &v1alpha1.Workspace{}
		if err = errors.Join(err, kube.Get(t.Context(), req.NamespacedName, got)); err != nil {
			t.Fatal(err)
		}
		if cond := got.GetCondition(xpv2.TypeReady); cond.Status != ready {
			t.Fatalf("Ready = %+v, want %s", cond, ready)
		}
		if cond := got.GetCondition(xpv2.TypeSynced); cond.Status != synced {
			t.Fatalf("Synced = %+v, want %s", cond, synced)
		}
	}
	path := "/v1/organizations/workspaces/" + w.ID
	check(corev1.ConditionTrue, corev1.ConditionTrue)
	srv.FailFromProxy("GET", path, 404, "404 page not found")
	check(corev1.ConditionTrue, corev1.ConditionFalse)
	srv.Fail("GET", path, 404, "not_found_error")
	check(corev1.ConditionFalse, corev1.ConditionFalse)
	check(corev1.ConditionTrue, corev1.ConditionTrue)
}

func TestObserveAdoptsByName(t *testing.T) {
	srv, c := controllertest.Client(t)
	w := srv.AddWorkspace(name)
	cr := newCR(name)
	obs := controllertest.ObserveAdopted(t, NewExternal(c), cr, w.ID)
	if !obs.ResourceExists || !obs.ResourceUpToDate {
		t.Fatalf("Observe() = %+v, want an existing and up-to-date workspace", obs)
	}
	if cr.Status.AtProvider.ID != w.ID || cr.Status.AtProvider.CreatedAt == nil {
		t.Fatalf("status.atProvider = %+v", cr.Status.AtProvider)
	}
	p := cr.Spec.ForProvider
	if ptr.Deref(p.DisplayColor, "") != "#6C5BB9" || p.DataResidency == nil ||
		ptr.Deref(p.DataResidency.WorkspaceGeo, "") != "us" || ptr.Deref(p.DataResidency.DefaultInferenceGeo, "") != global ||
		len(p.DataResidency.AllowedInferenceGeos) != 1 || p.DataResidency.AllowedInferenceGeos[0] != anthropic.Unrestricted {
		t.Fatalf("late-initialized spec = %+v, %+v", p, p.DataResidency)
	}
}

func TestObserveAmbiguousName(t *testing.T) {
	srv, c := controllertest.Client(t)
	srv.AddWorkspace(name)
	srv.AddWorkspace(name)
	cr := newCR(name)
	_, err := NewExternal(c).Observe(context.Background(), cr)
	if err == nil || !strings.Contains(err.Error(), `2 live workspaces are named "apps"`) {
		t.Fatalf("Observe() error = %v, want the ambiguity", err)
	}
	if meta.GetExternalName(cr) != "" {
		t.Fatal("an ambiguous Observe() set the external name")
	}
}

func TestObserveArchived(t *testing.T) {
	srv, c := controllertest.Client(t)
	w := srv.AddWorkspace(name)
	srv.Lock()
	w.ArchivedAt = ptr.To(time.Now())
	srv.Unlock()
	for tc, externalName := range map[string]string{"ByID": w.ID, "ByName": ""} {
		t.Run(tc, func(t *testing.T) {
			cr := newCR(name)
			meta.SetExternalName(cr, externalName)
			obs, err := NewExternal(c).Observe(context.Background(), cr)
			if err != nil || obs.ResourceExists {
				t.Fatalf("Observe() = %+v, %v; an archived workspace does not exist", obs, err)
			}
		})
	}
}

// TestObserveProxyNotFound proves that a proxy's 404 neither makes the
// provider forget a workspace and create a second one, nor release it.
func TestObserveProxyNotFound(t *testing.T) {
	srv, c := controllertest.Client(t)
	w := srv.AddWorkspace("old-name")
	path := "/v1/organizations/workspaces/" + w.ID
	cr := newCR(name)
	meta.SetExternalName(cr, w.ID)
	srv.FailFromProxy("GET", path, 404, "404 page not found")
	if obs, err := NewExternal(c).Observe(context.Background(), cr); err == nil || meta.GetExternalName(cr) != w.ID {
		t.Errorf("Observe() = %+v, %v, external name %q; want an error and the ID kept", obs, err, meta.GetExternalName(cr))
	}
	srv.FailFromProxy("POST", path+"/archive", 404, "404 page not found")
	if _, err := NewExternal(c).Delete(context.Background(), cr); err == nil {
		t.Error("Delete() after a proxy's 404 succeeded")
	}
}

func TestObserveDrift(t *testing.T) {
	srv, c := controllertest.Client(t)
	w := srv.AddWorkspace(name)
	cr := newCR(name)
	meta.SetExternalName(cr, w.ID)
	cr.Spec.ForProvider.DisplayColor = ptr.To("#6c5bb9")
	cr.Spec.ForProvider.DataResidency = &v1alpha1.DataResidency{AllowedInferenceGeos: []string{"us"}}
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	// A colour in other case is the same colour.
	if obs.ResourceUpToDate || obs.Diff != "dataResidency.allowedInferenceGeos" {
		t.Fatalf("Observe() up to date %v, diff %q; want only the allowed geos to differ", obs.ResourceUpToDate, obs.Diff)
	}
}

func TestObserveWhileDeleting(t *testing.T) {
	srv, c := controllertest.Client(t)
	w := srv.AddWorkspace("old-name")
	cr := newCR(name)
	meta.SetExternalName(cr, w.ID)
	cr.SetDeletionTimestamp(ptr.To(metav1.Now()))
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil || !obs.ResourceExists || !obs.ResourceUpToDate || obs.ResourceLateInitialized {
		t.Fatalf("Observe() = %+v, %v; a deleting workspace only needs to exist", obs, err)
	}
	if cr.Spec.ForProvider.DisplayColor != nil {
		t.Fatal("Observe() late-initialized a deleting workspace")
	}
}

func TestCreate(t *testing.T) {
	srv, c := controllertest.Client(t)
	cr := newCR(name)
	cr.Spec.ForProvider.DisplayColor = ptr.To("#112233")
	cr.Spec.ForProvider.DataResidency = &v1alpha1.DataResidency{
		AllowedInferenceGeos: []string{"us", global}, DefaultInferenceGeo: ptr.To("us"), WorkspaceGeo: ptr.To("us"),
	}
	e := NewExternal(c)
	if _, err := e.Create(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	id := meta.GetExternalName(cr)
	if !strings.HasPrefix(id, anthropic.WorkspaceIDPrefix) {
		t.Fatalf("Create() set external name %q, want a workspace ID", id)
	}
	body := controllertest.LastPostBody(t, srv, "/v1/organizations/workspaces")
	dr, _ := body["data_residency"].(map[string]any)
	if body["name"] != name || body["display_color"] != "#112233" || dr["workspace_geo"] != "us" || dr["default_inference_geo"] != "us" {
		t.Fatalf("create body = %v", body)
	}
	controllertest.ObserveCurrent(t, NewExternal(c), cr)
}

func TestCreateRefused(t *testing.T) {
	srv, c := controllertest.Client(t)
	srv.Fail("POST", "/v1/organizations/workspaces", 409, "conflict_error")
	cr := newCR(name)
	_, err := NewExternal(c).Create(context.Background(), cr)
	if err == nil || !anthropic.IsConflict(err) || !strings.Contains(err.Error(), errCreate) {
		t.Fatalf("Create() error = %v, want a wrapped conflict", err)
	}
	if meta.GetExternalName(cr) != "" {
		t.Fatal("a refused Create() set the external name")
	}
}

// TestUpdateSendsOnlyManagedFields renames a workspace whose colour the spec
// leaves unset: the colour Observe late-initialized is not sent back.
func TestUpdateSendsOnlyManagedFields(t *testing.T) {
	srv, c := controllertest.Client(t)
	w := srv.AddWorkspace("old-name")
	cr := newCR(name)
	meta.SetExternalName(cr, w.ID)
	e := NewExternal(c)
	obs, err := e.Observe(context.Background(), cr)
	if err != nil || obs.ResourceUpToDate || obs.Diff != "name" {
		t.Fatalf("Observe() = %+v, %v; want the name to differ", obs, err)
	}
	if cr.Spec.ForProvider.DisplayColor == nil {
		t.Fatal("Observe() did not late-initialize the colour")
	}
	if _, err := e.Update(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	body := controllertest.LastPostBody(t, srv, "/v1/organizations/workspaces/"+w.ID)
	if _, ok := body["display_color"]; ok || body["name"] != name {
		t.Fatalf("update body = %v, want only the name", body)
	}
	if _, ok := body["data_residency"]; ok {
		t.Fatalf("update body = %v sent the late-initialized data residency", body)
	}
	srv.Lock()
	defer srv.Unlock()
	if w.Name != name {
		t.Fatalf("workspace name = %q after Update()", w.Name)
	}
}

func TestUpdateRefusesWorkspaceGeo(t *testing.T) {
	srv, c := controllertest.Client(t)
	w := srv.AddWorkspace(name)
	srv.Lock()
	w.DataResidency.WorkspaceGeo = "eu"
	srv.Unlock()
	cr := newCR(name)
	meta.SetExternalName(cr, w.ID)
	cr.Spec.ForProvider.DataResidency = &v1alpha1.DataResidency{WorkspaceGeo: ptr.To("us")}
	e := NewExternal(c)
	obs, err := e.Observe(context.Background(), cr)
	if err != nil || obs.Diff != "dataResidency.workspaceGeo" {
		t.Fatalf("Observe() = %+v, %v", obs, err)
	}
	srv.ResetRequests()
	if _, err := e.Update(context.Background(), cr); err == nil || !strings.Contains(err.Error(), "which Anthropic cannot change") {
		t.Fatalf("Update() error = %v, want the workspace geo refusal", err)
	}
	if n := len(srv.RequestsTo("POST", "/")); n != 0 {
		t.Fatalf("Update() sent %d requests for a change Anthropic cannot make", n)
	}
}

func TestDelete(t *testing.T) {
	srv, c := controllertest.Client(t)
	w := srv.AddWorkspace(name)
	cr := newCR(name)
	meta.SetExternalName(cr, w.ID)
	if _, err := NewExternal(c).Delete(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	srv.Lock()
	archived := w.ArchivedAt != nil
	srv.Unlock()
	if !archived {
		t.Fatal("Delete() did not archive the workspace")
	}
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil || obs.ResourceExists {
		t.Fatalf("Observe() after Delete() = %+v, %v", obs, err)
	}
}

func TestDeleteGone(t *testing.T) {
	_, c := controllertest.Client(t)
	cr := newCR(name)
	meta.SetExternalName(cr, "wrkspc_missing")
	if _, err := NewExternal(c).Delete(context.Background(), cr); err != nil {
		t.Fatalf("Delete() of a workspace that is gone = %v", err)
	}
}

func TestLateInitializeSkipsUnknownGeos(t *testing.T) {
	p := &v1alpha1.WorkspaceParameters{Name: name}
	w := &anthropic.Workspace{Name: name, AllowedInferenceGeos: []string{"eu"}, DefaultInferenceGeo: "eu", WorkspaceGeo: "eu"}
	if lateInitialize(p, w) || p.DataResidency != nil {
		t.Fatalf("lateInitialize() copied geos the CRD does not accept: %+v", p.DataResidency)
	}
}

func TestObserveWithoutLateInitializeKeepsSpec(t *testing.T) {
	srv, c := controllertest.Client(t)
	w := srv.AddWorkspace(name)
	cr := newCR(name)
	controllertest.WithoutLateInitialize(cr)
	// Adoption still records the ID, but no field is filled in, so a later
	// Console change to an unset field is not reverted.
	controllertest.ObserveAdopted(t, NewExternal(c), cr, w.ID)
	if p := cr.Spec.ForProvider; p.DisplayColor != nil || p.DataResidency != nil {
		t.Fatalf("spec = %+v, %+v; want it left unset without LateInitialize", p, p.DataResidency)
	}
}

func TestLateInitializeKeepsDefaultGeoAllowed(t *testing.T) {
	p := &v1alpha1.WorkspaceParameters{Name: name, DataResidency: &v1alpha1.DataResidency{AllowedInferenceGeos: []string{"us"}}}
	w := &anthropic.Workspace{Name: name, AllowedInferenceGeos: []string{anthropic.Unrestricted}, DefaultInferenceGeo: global, WorkspaceGeo: "us"}
	lateInitialize(p, w)
	// Filling in global would break the CRD's rule that the default is one
	// of the allowed geos.
	if dr := p.DataResidency; dr.DefaultInferenceGeo != nil || ptr.Deref(dr.WorkspaceGeo, "") != "us" {
		t.Fatalf("data residency = %+v, want workspaceGeo filled and no default outside the allowed geos", dr)
	}
}

func TestLateInitializeKeepsSpecDefaultAllowed(t *testing.T) {
	cases := map[string]struct {
		observed    []string
		wantAllowed []string
	}{
		// Filling in [global] would break the CRD's rule that the spec's
		// default is one of the allowed geos.
		"Excluded":     {observed: []string{global}},
		"Included":     {observed: []string{global, "us"}, wantAllowed: []string{global, "us"}},
		"Unrestricted": {observed: []string{anthropic.Unrestricted}, wantAllowed: []string{anthropic.Unrestricted}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := &v1alpha1.WorkspaceParameters{Name: name, DataResidency: &v1alpha1.DataResidency{DefaultInferenceGeo: ptr.To("us")}}
			w := &anthropic.Workspace{Name: name, AllowedInferenceGeos: tc.observed, DefaultInferenceGeo: global, WorkspaceGeo: "us"}
			lateInitialize(p, w)
			dr := p.DataResidency
			if !slices.Equal(dr.AllowedInferenceGeos, tc.wantAllowed) || ptr.Deref(dr.DefaultInferenceGeo, "") != "us" {
				t.Fatalf("data residency = %+v, want allowed geos %v and the spec's default kept", dr, tc.wantAllowed)
			}
		})
	}
}
