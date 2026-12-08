// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/devantler-tech/provider-anthropic/apis/v1alpha1"
	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic"
	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic/anthropictest"
)

const (
	mrNamespace = "anthropic-admin"
	cpcName     = "default"
)

type managedExternal = managed.TypedExternalClient[*v1alpha1.Workspace]

type tracker struct{ tracked int }

func (t *tracker) Track(context.Context, resource.ModernManaged) error {
	t.tracked++
	return nil
}

func federationSecret(key string, data string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "crossplane-system", Name: "anthropic"},
		Data:       map[string][]byte{key: []byte(data)},
	}
}

func cpc(allowed ...string) *v1alpha1.ClusterProviderConfig {
	return &v1alpha1.ClusterProviderConfig{
		ObjectMeta: metav1.ObjectMeta{Name: cpcName},
		Spec: v1alpha1.ClusterProviderConfigSpec{
			AllowedNamespaces: allowed,
			Credentials: v1alpha1.ProviderCredentials{
				Source:    xpv2.CredentialsSourceSecret,
				SecretRef: v1alpha1.CredentialsSecretRef{Namespace: "crossplane-system", Name: "anthropic", Key: ptr.To("federation")},
			},
		},
	}
}

func workspace(ns, kind string) *v1alpha1.Workspace {
	cr := &v1alpha1.Workspace{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "example"}}
	cr.SetProviderConfigReference(&xpv2.ProviderConfigReference{Kind: kind, Name: cpcName})
	return cr
}

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.SchemeBuilder.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func newPool(t *testing.T, srv *anthropictest.Server) *anthropic.Pool {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("identity-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool, err := anthropic.NewPool(anthropic.Settings{BaseURL: srv.URL, IdentityTokenFile: path})
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

const validSettings = `{"organizationId":"` + anthropictest.OrganizationID + `","federationRuleId":"` + anthropictest.FederationRuleID + `"}`

func TestNewClient(t *testing.T) {
	cases := map[string]struct {
		objs      []client.Object
		mg        *v1alpha1.Workspace
		wantErr   string
		wantTrack int
	}{
		"Allowed": {
			objs:      []client.Object{federationSecret("federation", validSettings), cpc("other", mrNamespace)},
			mg:        workspace(mrNamespace, v1alpha1.ClusterProviderConfigKind),
			wantTrack: 1,
		},
		"NamespaceNotAllowed": {
			objs:    []client.Object{federationSecret("federation", validSettings), cpc("other")},
			mg:      workspace(mrNamespace, v1alpha1.ClusterProviderConfigKind),
			wantErr: `namespace "anthropic-admin" is not in spec.allowedNamespaces of ClusterProviderConfig "default"`,
		},
		"NoNamespaceAllowed": {
			objs:    []client.Object{federationSecret("federation", validSettings), cpc()},
			mg:      workspace(mrNamespace, v1alpha1.ClusterProviderConfigKind),
			wantErr: "is not in spec.allowedNamespaces",
		},
		"NamespacedProviderConfigRefused": {
			objs:    []client.Object{federationSecret("federation", validSettings), cpc(mrNamespace)},
			mg:      workspace(mrNamespace, "ProviderConfig"),
			wantErr: "providerConfigRef.kind must be ClusterProviderConfig",
		},
		"MissingClusterProviderConfig": {
			mg:      workspace(mrNamespace, v1alpha1.ClusterProviderConfigKind),
			wantErr: "cannot get ClusterProviderConfig",
		},
		"MissingSecret": {
			objs:      []client.Object{cpc(mrNamespace)},
			mg:        workspace(mrNamespace, v1alpha1.ClusterProviderConfigKind),
			wantErr:   "cannot get the federation settings Secret",
			wantTrack: 1,
		},
		"SecretCannotSetTokenPath": {
			objs:      []client.Object{federationSecret("federation", `{"organizationId":"o","federationRuleId":"fdrl_1","identityTokenFile":"/etc/passwd"}`), cpc(mrNamespace)},
			mg:        workspace(mrNamespace, v1alpha1.ClusterProviderConfigKind),
			wantErr:   "cannot parse the federation settings",
			wantTrack: 1,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := anthropictest.New(t)
			kube := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(tc.objs...).Build()
			usage := &tracker{}
			c, err := NewClient(context.Background(), kube, usage, newPool(t, srv), tc.mg)
			if usage.tracked != tc.wantTrack {
				t.Errorf("usage tracked %d times, want %d", usage.tracked, tc.wantTrack)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("NewClient() error = %v, want one containing %q", err, tc.wantErr)
				}
				// A refused managed resource never reaches Anthropic, not
				// even for a token.
				if n := len(srv.ExchangesSoFar()) + len(srv.RequestsTo("GET", "/")) + len(srv.RequestsTo("POST", "/")); n != 0 {
					t.Fatalf("a refused managed resource sent %d requests to Anthropic", n)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewClient() error = %v", err)
			}
			if id, err := c.OrganizationID(context.Background()); err != nil || id != anthropictest.OrganizationID {
				t.Fatalf("client of the allowed namespace: OrganizationID() = %q, %v", id, err)
			}
		})
	}
}

// TestConnectRefusesBeforeAnyCall drives the connector the managed reconciler
// uses, so the refusal is proven where it matters.
func TestConnectRefusesBeforeAnyCall(t *testing.T) {
	srv := anthropictest.New(t)
	kube := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(federationSecret("federation", validSettings), cpc("trusted")).Build()
	usage := &tracker{}
	called := false
	conn := &Connector[*v1alpha1.Workspace]{Kube: kube, Usage: usage, Pool: newPool(t, srv), External: func(*anthropic.Client) managedExternal {
		called = true
		return nil
	}}
	if _, err := conn.Connect(context.Background(), workspace("untrusted", v1alpha1.ClusterProviderConfigKind)); err == nil {
		t.Fatal("Connect() accepted a managed resource from a namespace that is not allowed")
	}
	if called || usage.tracked != 0 || len(srv.ExchangesSoFar()) != 0 {
		t.Fatalf("a refused Connect built a client (%v), tracked usage (%d) or exchanged a token (%d)", called, usage.tracked, len(srv.ExchangesSoFar()))
	}
}

func TestFind(t *testing.T) {
	srv := anthropictest.New(t)
	kube := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(federationSecret("federation", validSettings), cpc(mrNamespace)).Build()
	c, err := NewClient(context.Background(), kube, &tracker{}, newPool(t, srv), workspace(mrNamespace, v1alpha1.ClusterProviderConfigKind))
	if err != nil {
		t.Fatal(err)
	}
	lookup := Lookup[anthropic.Workspace]{
		Kind: "workspace", Prefix: anthropic.WorkspaceIDPrefix, Get: c.GetWorkspace, List: c.ListWorkspaces,
		ID: func(w *anthropic.Workspace) string { return w.ID }, Name: func(w *anthropic.Workspace) string { return w.Name },
		Archived: (*anthropic.Workspace).Archived,
	}
	apps := srv.AddWorkspace("apps")
	srv.AddWorkspace("twin")
	srv.AddWorkspace("twin")
	archived := srv.AddWorkspace("gone")
	srv.Lock()
	archived.ArchivedAt = ptr.To(archived.CreatedAt)
	srv.Unlock()

	cases := map[string]struct {
		externalName string
		name         string
		wantID       string
		wantAdopted  bool
		wantErr      string
	}{
		"ByID":             {externalName: apps.ID, name: "whatever", wantID: apps.ID},
		"UnknownID":        {externalName: "wrkspc_missing", name: "apps"},
		"ArchivedID":       {externalName: archived.ID, name: "gone"},
		"AdoptByName":      {name: "apps", wantID: apps.ID, wantAdopted: true},
		"AdoptOverNonID":   {externalName: "example", name: "apps", wantID: apps.ID, wantAdopted: true},
		"NoneByName":       {name: "nothing"},
		"ArchivedNotFound": {name: "gone"},
		"Ambiguous":        {name: "twin", wantErr: `2 live workspaces are named "twin"`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			mg := workspace(mrNamespace, v1alpha1.ClusterProviderConfigKind)
			if tc.externalName != "" {
				meta.SetExternalName(mg, tc.externalName)
			}
			got, adopted, err := Find(context.Background(), mg, tc.name, lookup)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Find() error = %v, want one containing %q", err, tc.wantErr)
				}
				if meta.GetExternalName(mg) != tc.externalName {
					t.Fatal("an ambiguous Find() set the external name")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			gotID := ""
			if got != nil {
				gotID = got.ID
			}
			if gotID != tc.wantID || adopted != tc.wantAdopted {
				t.Fatalf("Find() = %q, adopted %v; want %q, adopted %v", gotID, adopted, tc.wantID, tc.wantAdopted)
			}
			if tc.wantAdopted && meta.GetExternalName(mg) != tc.wantID {
				t.Fatalf("adoption set the external name to %q, want %q", meta.GetExternalName(mg), tc.wantID)
			}
		})
	}
}

// TestFindForgetsGoneID covers a replacement whose create response was lost:
// the gone ID is dropped from the external name, which the reconciler saves
// before it creates the replacement, so the next Find adopts the replacement
// by name instead of creating another one.
func TestFindForgetsGoneID(t *testing.T) {
	srv := anthropictest.New(t)
	kube := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(federationSecret("federation", validSettings), cpc(mrNamespace)).Build()
	c, err := NewClient(context.Background(), kube, &tracker{}, newPool(t, srv), workspace(mrNamespace, v1alpha1.ClusterProviderConfigKind))
	if err != nil {
		t.Fatal(err)
	}
	lookup := Lookup[anthropic.Workspace]{
		Kind: "workspace", Prefix: anthropic.WorkspaceIDPrefix, Get: c.GetWorkspace, List: c.ListWorkspaces,
		ID: func(w *anthropic.Workspace) string { return w.ID }, Name: func(w *anthropic.Workspace) string { return w.Name },
		Archived: (*anthropic.Workspace).Archived,
	}
	old := srv.AddWorkspace("apps")
	srv.Lock()
	old.ArchivedAt = ptr.To(old.CreatedAt)
	srv.Unlock()

	mg := workspace(mrNamespace, v1alpha1.ClusterProviderConfigKind)
	meta.SetExternalName(mg, old.ID)
	if got, adopted, err := Find(context.Background(), mg, "apps", lookup); err != nil || got != nil || adopted {
		t.Fatalf("Find() = %v, adopted %v, %v; want the archived workspace gone", got, adopted, err)
	}
	if id := meta.GetExternalName(mg); id != "" {
		t.Fatalf("external name = %q, want the gone ID dropped", id)
	}

	replacement := srv.AddWorkspace("apps")
	got, adopted, err := Find(context.Background(), mg, "apps", lookup)
	if err != nil || got == nil || got.ID != replacement.ID || !adopted {
		t.Fatalf("Find() = %+v, adopted %v, %v; want the replacement %s adopted", got, adopted, err, replacement.ID)
	}
}

// TestFindKeepsGoneIDWithoutCreate covers management policies that leave out
// Create: the provider never makes a replacement, so dropping the gone ID would
// only switch the resource to another object of the same name, which Update
// and Delete would then change. The ID stays, and the object stays gone.
func TestFindKeepsGoneIDWithoutCreate(t *testing.T) {
	srv := anthropictest.New(t)
	kube := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(federationSecret("federation", validSettings), cpc(mrNamespace)).Build()
	c, err := NewClient(context.Background(), kube, &tracker{}, newPool(t, srv), workspace(mrNamespace, v1alpha1.ClusterProviderConfigKind))
	if err != nil {
		t.Fatal(err)
	}
	lookup := Lookup[anthropic.Workspace]{
		Kind: "workspace", Prefix: anthropic.WorkspaceIDPrefix, Get: c.GetWorkspace, List: c.ListWorkspaces,
		ID: func(w *anthropic.Workspace) string { return w.ID }, Name: func(w *anthropic.Workspace) string { return w.Name },
		Archived: (*anthropic.Workspace).Archived,
	}
	old := srv.AddWorkspace("apps")
	srv.Lock()
	old.ArchivedAt = ptr.To(old.CreatedAt)
	srv.Unlock()
	srv.AddWorkspace("apps")

	policies := map[string]xpv2.ManagementPolicies{
		"ObserveOnly":           {xpv2.ManagementActionObserve},
		"ObserveLateInitialize": {xpv2.ManagementActionObserve, xpv2.ManagementActionLateInitialize},
		"NoCreate":              {xpv2.ManagementActionObserve, xpv2.ManagementActionUpdate, xpv2.ManagementActionDelete, xpv2.ManagementActionLateInitialize},
	}
	for name, p := range policies {
		t.Run(name, func(t *testing.T) {
			mg := workspace(mrNamespace, v1alpha1.ClusterProviderConfigKind)
			mg.SetManagementPolicies(p)
			meta.SetExternalName(mg, old.ID)
			for range 2 {
				if got, adopted, err := Find(context.Background(), mg, "apps", lookup); err != nil || got != nil || adopted {
					t.Fatalf("Find() = %v, adopted %v, %v; want the pinned workspace gone and nothing adopted", got, adopted, err)
				}
			}
			if id := meta.GetExternalName(mg); id != old.ID {
				t.Fatalf("external name = %q, want the pinned ID %s kept", id, old.ID)
			}
		})
	}
}
