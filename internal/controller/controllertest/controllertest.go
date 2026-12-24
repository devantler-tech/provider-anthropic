// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package controllertest connects the controllers' tests to a fake Anthropic
// organization.
package controllertest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic"
	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic/anthropictest"
)

// Client starts a fake Anthropic organization and returns it with a client
// that exchanges a test identity token for its access tokens.
func Client(t *testing.T) (*anthropictest.Server, *anthropic.Client) {
	t.Helper()
	srv := anthropictest.New(t)
	addOwnRule(srv)
	return srv, Pool(t, srv).Client("default", anthropic.Federation{
		OrganizationID:   anthropictest.OrganizationID,
		FederationRuleID: anthropictest.FederationRuleID,
	})
}

// addOwnRule adds the federation rule the test client signs in with, and the
// admin service account it targets, as every real organization has them.
func addOwnRule(srv *anthropictest.Server) {
	account := srv.AddServiceAccount("provider")
	issuer := srv.AddIssuer("provider", "https://provider.example.com")
	r := srv.AddRule("provider", issuer.ID, account.ID, anthropictest.DefaultWorkspaceID)
	srv.Lock()
	defer srv.Unlock()
	account.OrganizationRole = anthropic.RoleAdmin
	own := *srv.Rules[r.ID]
	own.ID, own.OAuthScope = anthropictest.FederationRuleID, "org:admin"
	delete(srv.Rules, r.ID)
	srv.Rules[own.ID] = &own
}

// Pool builds a client pool for a fake organization with a test identity.
func Pool(t *testing.T, srv *anthropictest.Server) *anthropic.Pool {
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

// LastPostBody decodes the most recent POST to the exact path.
func LastPostBody(t *testing.T, srv *anthropictest.Server, path string) map[string]any {
	t.Helper()
	var body string
	found := false
	for _, request := range srv.RequestsTo("POST", path) {
		if request.Path == path {
			body, found = request.Body, true
		}
	}
	if !found {
		t.Fatalf("no POST %s request", path)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(body), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

// ObserveAdopted asserts that observing the named resource adopts its live ID.
func ObserveAdopted[M resource.Managed](t *testing.T, external managed.TypedExternalClient[M], cr M, id string) managed.ExternalObservation {
	t.Helper()
	obs, err := external.Observe(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	if !obs.ResourceLateInitialized || meta.GetExternalName(cr) != id {
		t.Fatalf("Observe() = %+v, external name %q; want %s adopted", obs, meta.GetExternalName(cr), id)
	}
	return obs
}

// ObserveCurrent asserts that a created resource is present and up to date.
func ObserveCurrent[M resource.Managed](t *testing.T, external managed.TypedExternalClient[M], cr M) {
	t.Helper()
	obs, err := external.Observe(context.Background(), cr)
	if err != nil || !obs.ResourceExists || !obs.ResourceUpToDate {
		t.Fatalf("Observe() after Create() = %+v, %v", obs, err)
	}
}

// UpdateObserved runs the observe and update steps of one reconciliation.
func UpdateObserved[M resource.Managed](t *testing.T, external managed.TypedExternalClient[M], cr M) managed.ExternalUpdate {
	t.Helper()
	ctx := context.Background()
	if _, err := external.Observe(ctx, cr); err != nil {
		t.Fatal(err)
	}
	update, err := external.Update(ctx, cr)
	if err != nil {
		t.Fatal(err)
	}
	return update
}

// DeleteAndObserveGone archives a resource and verifies it is no longer observed.
func DeleteAndObserveGone[M resource.Managed](t *testing.T, external managed.TypedExternalClient[M], cr M) {
	t.Helper()
	if _, err := external.Delete(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	obs, err := external.Observe(context.Background(), cr)
	if err != nil || obs.ResourceExists {
		t.Fatalf("Observe() after Delete() = %+v, %v", obs, err)
	}
}

// WithoutLateInitialize gives mg every management policy but LateInitialize.
func WithoutLateInitialize(mg resource.Managed) {
	mg.SetManagementPolicies(xpv2.ManagementPolicies{
		xpv2.ManagementActionObserve, xpv2.ManagementActionCreate,
		xpv2.ManagementActionUpdate, xpv2.ManagementActionDelete,
	})
}
