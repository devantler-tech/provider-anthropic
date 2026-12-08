// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package controllertest connects the controllers' tests to a fake Anthropic
// organization.
package controllertest

import (
	"os"
	"path/filepath"
	"testing"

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
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("identity-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool, err := anthropic.NewPool(anthropic.Settings{BaseURL: srv.URL, IdentityTokenFile: path})
	if err != nil {
		t.Fatal(err)
	}
	return srv, pool.Client("default", anthropic.Federation{
		OrganizationID:   anthropictest.OrganizationID,
		FederationRuleID: anthropictest.FederationRuleID,
	})
}

// WithoutLateInitialize gives mg every management policy but LateInitialize.
func WithoutLateInitialize(mg resource.Managed) {
	mg.SetManagementPolicies(xpv2.ManagementPolicies{
		xpv2.ManagementActionObserve, xpv2.ManagementActionCreate,
		xpv2.ManagementActionUpdate, xpv2.ManagementActionDelete,
	})
}
