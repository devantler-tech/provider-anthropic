// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const ns = "anthropic-admin"

// named returns obj in ns, labelled, with the Anthropic ID as its external
// name unless id is empty.
func named[T client.Object](obj T, namespace, name, id string, labels map[string]string) T {
	obj.SetNamespace(namespace)
	obj.SetName(name)
	obj.SetLabels(labels)
	if id != "" {
		meta.SetExternalName(obj, id)
	}
	return obj
}

func kube(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := SchemeBuilder.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

// A saved ServiceAccount must still distinguish an explicit request to clear
// memberships from an omitted list after reference resolution.
func TestServiceAccountWorkspaceIDsRoundTrip(t *testing.T) {
	for name, ids := range map[string][]string{"Unset": nil, "Empty": {}, "Listed": {"wrkspc_apps"}} {
		t.Run(name, func(t *testing.T) {
			sa := named(&ServiceAccount{}, ns, "ci", "", nil)
			sa.Spec.ForProvider = ServiceAccountParameters{Name: "ci", WorkspaceIDs: ids}
			if err := sa.ResolveReferences(context.Background(), kube(t)); err != nil {
				t.Fatal(err)
			}
			if got := sa.Spec.ForProvider.WorkspaceIDs; !reflect.DeepEqual(got, ids) {
				t.Fatalf("workspaceIds after resolution = %#v, want %#v", got, ids)
			}
			data, err := json.Marshal(sa)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), `"workspaceIds"`) != (ids != nil) {
				t.Fatalf("unexpected workspaceIds presence for %#v in %s", ids, data)
			}
			var saved ServiceAccount
			if err := json.Unmarshal(data, &saved); err != nil {
				t.Fatal(err)
			}
			if got := saved.Spec.ForProvider.WorkspaceIDs; !reflect.DeepEqual(got, ids) {
				t.Fatalf("workspaceIds after round trip = %#v, want %#v", got, ids)
			}
		})
	}
}

func TestServiceAccountResolvesWorkspaceRefs(t *testing.T) {
	c := kube(t,
		named(&Workspace{}, ns, "apps", "wrkspc_apps", nil),
		named(&Workspace{}, ns, "data", "wrkspc_data", nil),
	)
	sa := named(&ServiceAccount{}, ns, "ci", "", nil)
	sa.Spec.ForProvider.WorkspaceIDRefs = []xpv2.NamespacedReference{{Name: "apps"}, {Name: "data"}}
	if err := sa.ResolveReferences(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if got := sa.Spec.ForProvider.WorkspaceIDs; !slices.Equal(got, []string{"wrkspc_apps", "wrkspc_data"}) {
		t.Fatalf("workspaceIds = %v", got)
	}
}

func TestServiceAccountResolvesWorkspaceSelector(t *testing.T) {
	team := map[string]string{"team": "apps"}
	c := kube(t,
		named(&Workspace{}, ns, "apps", "wrkspc_apps", team),
		named(&Workspace{}, ns, "other", "wrkspc_other", nil),
		named(&Workspace{}, "elsewhere", "apps", "wrkspc_elsewhere", team),
	)
	sa := named(&ServiceAccount{}, ns, "ci", "", nil)
	sa.Spec.ForProvider.WorkspaceIDSelector = &xpv2.NamespacedSelector{MatchLabels: team}
	if err := sa.ResolveReferences(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if got := sa.Spec.ForProvider.WorkspaceIDs; !slices.Equal(got, []string{"wrkspc_apps"}) {
		t.Fatalf("workspaceIds = %v, want only the labelled workspace of the namespace", got)
	}
}

func TestFederationRuleResolvesRefs(t *testing.T) {
	c := kube(t,
		named(&FederationIssuer{}, ns, "cluster", "fdis_cluster", nil),
		named(&ServiceAccount{}, ns, "ci", "svac_ci", nil),
		named(&Workspace{}, ns, "apps", "wrkspc_apps", nil),
	)
	r := named(&FederationRule{}, ns, "ci", "", nil)
	p := &r.Spec.ForProvider
	p.IssuerIDRef = &xpv2.NamespacedReference{Name: "cluster"}
	p.Target.ServiceAccountIDRef = &xpv2.NamespacedReference{Name: "ci"}
	p.WorkspaceIDRef = &xpv2.NamespacedReference{Name: "apps"}
	if err := r.ResolveReferences(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if ptr.Deref(p.IssuerID, "") != "fdis_cluster" || ptr.Deref(p.Target.ServiceAccountID, "") != "svac_ci" || ptr.Deref(p.WorkspaceID, "") != "wrkspc_apps" {
		t.Fatalf("resolved issuerId %v, serviceAccountId %v, workspaceId %v", p.IssuerID, p.Target.ServiceAccountID, p.WorkspaceID)
	}
}

// TestReferenceToObjectWithoutID waits for the referenced object: a
// workspace that is neither created nor adopted has no ID to resolve to.
func TestReferenceToObjectWithoutID(t *testing.T) {
	c := kube(t,
		named(&FederationIssuer{}, ns, "cluster", "fdis_cluster", nil),
		named(&ServiceAccount{}, ns, "ci", "svac_ci", nil),
		named(&Workspace{}, ns, "apps", "", nil),
	)
	r := named(&FederationRule{}, ns, "ci", "", nil)
	r.Spec.ForProvider.IssuerIDRef = &xpv2.NamespacedReference{Name: "cluster"}
	r.Spec.ForProvider.Target.ServiceAccountIDRef = &xpv2.NamespacedReference{Name: "ci"}
	r.Spec.ForProvider.WorkspaceIDRef = &xpv2.NamespacedReference{Name: "apps"}
	err := r.ResolveReferences(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "WorkspaceID") {
		t.Fatalf("ResolveReferences() error = %v, want the workspace reference unresolved", err)
	}
	if r.Spec.ForProvider.WorkspaceID != nil {
		t.Fatalf("workspaceId = %q, want it unset", *r.Spec.ForProvider.WorkspaceID)
	}
}

func TestReferenceMissing(t *testing.T) {
	sa := named(&ServiceAccount{}, ns, "ci", "", nil)
	sa.Spec.ForProvider.WorkspaceIDRefs = []xpv2.NamespacedReference{{Name: "missing"}}
	if err := sa.ResolveReferences(context.Background(), kube(t)); err == nil {
		t.Fatal("ResolveReferences() resolved a reference to a workspace that does not exist")
	}
}

// TestServiceAccountReferenceToObjectWithoutID is TestReferenceToObjectWithoutID
// for the list of workspaces, which resolves through another code path.
func TestServiceAccountReferenceToObjectWithoutID(t *testing.T) {
	c := kube(t, named(&Workspace{}, ns, "pending", "", nil))
	sa := named(&ServiceAccount{}, ns, "ci", "", nil)
	sa.Spec.ForProvider.WorkspaceIDRefs = []xpv2.NamespacedReference{{Name: "pending"}}
	if err := sa.ResolveReferences(context.Background(), c); err == nil {
		t.Fatal("ResolveReferences() resolved a reference to a workspace without an ID")
	}
	if got := sa.Spec.ForProvider.WorkspaceIDs; got != nil {
		t.Fatalf("workspaceIds = %v, want them unset", got)
	}
}
