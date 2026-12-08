// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package controller registers every controller of provider-anthropic.
package controller

import (
	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic"
	"github.com/devantler-tech/provider-anthropic/internal/controller/config"
	"github.com/devantler-tech/provider-anthropic/internal/controller/federationissuer"
	"github.com/devantler-tech/provider-anthropic/internal/controller/federationrule"
	"github.com/devantler-tech/provider-anthropic/internal/controller/serviceaccount"
	"github.com/devantler-tech/provider-anthropic/internal/controller/workspace"
)

// SetupGated adds every Anthropic controller to the manager. Managed
// resource controllers start once their CRD is established (safe-start).
// They share pool, so each ClusterProviderConfig keeps one access token.
func SetupGated(mgr ctrl.Manager, o controller.Options, pool *anthropic.Pool) error {
	if err := config.Setup(mgr, o); err != nil {
		return err
	}
	for _, setup := range []func(ctrl.Manager, controller.Options, *anthropic.Pool) error{
		workspace.SetupGated,
		serviceaccount.SetupGated,
		federationissuer.SetupGated,
		federationrule.SetupGated,
	} {
		if err := setup(mgr, o, pool); err != nil {
			return err
		}
	}
	return nil
}
