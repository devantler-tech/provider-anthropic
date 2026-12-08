// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package workspace reconciles Workspace managed resources with Anthropic
// workspaces.
package workspace

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/devantler-tech/provider-anthropic/apis/v1alpha1"
	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic"
	"github.com/devantler-tech/provider-anthropic/internal/controller/reconciler"
)

const (
	errCreate       = "cannot create Anthropic workspace"
	errUpdate       = "cannot update Anthropic workspace"
	errArchive      = "cannot archive Anthropic workspace"
	errWorkspaceGeo = "spec.forProvider.dataResidency.workspaceGeo is %q but the workspace stores its data in %q, which Anthropic cannot change"
)

// SetupGated adds a controller that reconciles Workspaces once their CRD exists.
func SetupGated(mgr ctrl.Manager, o controller.Options, pool *anthropic.Pool) error {
	return reconciler.SetupGated(mgr, o, reconciler.Kind{
		GroupKind: v1alpha1.WorkspaceGroupKind,
		GVK:       v1alpha1.WorkspaceGroupVersionKind,
		Object:    &v1alpha1.Workspace{},
		List:      &v1alpha1.WorkspaceList{},
		Options: []managed.ReconcilerOption{
			managed.WithTypedExternalConnector[*v1alpha1.Workspace](&reconciler.Connector[*v1alpha1.Workspace]{
				Kube:     mgr.GetClient(),
				Usage:    reconciler.NewUsageTracker(mgr.GetClient()),
				Pool:     pool,
				External: NewExternal,
			}),
		},
	})
}

// NewExternal returns the external client of Workspaces.
func NewExternal(c *anthropic.Client) managed.TypedExternalClient[*v1alpha1.Workspace] {
	return &external{client: c}
}

// external is connected once per reconcile. It keeps the spec as it was
// before Observe late-initialized it, and the workspace Observe saw.
type external struct {
	client   *anthropic.Client
	managed  *v1alpha1.WorkspaceParameters
	observed *anthropic.Workspace
}

func (e *external) lookup() reconciler.Lookup[anthropic.Workspace] {
	return reconciler.Lookup[anthropic.Workspace]{
		Kind:     "workspace",
		Prefix:   anthropic.WorkspaceIDPrefix,
		Get:      e.client.GetWorkspace,
		List:     e.client.ListWorkspaces,
		ID:       func(w *anthropic.Workspace) string { return w.ID },
		Name:     func(w *anthropic.Workspace) string { return w.Name },
		Archived: (*anthropic.Workspace).Archived,
	}
}

func (e *external) Observe(ctx context.Context, cr *v1alpha1.Workspace) (managed.ExternalObservation, error) {
	w, adopted, err := reconciler.Find(ctx, cr, cr.Spec.ForProvider.Name, e.lookup())
	if err != nil || w == nil {
		return managed.ExternalObservation{}, err
	}
	e.observed = w
	cr.Status.AtProvider = observation(w)
	cr.SetConditions(xpv2.Available())
	obs := managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: true, ResourceLateInitialized: adopted}
	if meta.WasDeleted(cr) {
		return obs, nil
	}
	p := &cr.Spec.ForProvider
	drifted := drift(*p, w)
	obs.ResourceUpToDate = len(drifted) == 0
	obs.Diff = strings.Join(drifted, ", ")
	e.managed = p.DeepCopy()
	obs.ResourceLateInitialized = (reconciler.LateInitializes(cr) && lateInitialize(p, w)) || adopted
	return obs, nil
}

func (e *external) Create(ctx context.Context, cr *v1alpha1.Workspace) (managed.ExternalCreation, error) {
	cr.SetConditions(xpv2.Creating())
	w, err := e.client.CreateWorkspace(ctx, params(cr.Spec.ForProvider, true))
	if err != nil {
		return managed.ExternalCreation{}, errors.Wrap(err, errCreate)
	}
	meta.SetExternalName(cr, w.ID)
	return managed.ExternalCreation{}, nil
}

// Update sends the fields the user set, never one that Observe copied from
// the workspace earlier in the same reconcile.
func (e *external) Update(ctx context.Context, cr *v1alpha1.Workspace) (managed.ExternalUpdate, error) {
	p := cr.Spec.ForProvider
	if e.managed != nil {
		p = *e.managed
	}
	if e.observed != nil && p.DataResidency != nil && !reconciler.Same(p.DataResidency.WorkspaceGeo, e.observed.WorkspaceGeo) {
		return managed.ExternalUpdate{}, errors.Errorf(errWorkspaceGeo, *p.DataResidency.WorkspaceGeo, e.observed.WorkspaceGeo)
	}
	_, err := e.client.UpdateWorkspace(ctx, meta.GetExternalName(cr), params(p, false))
	return managed.ExternalUpdate{}, errors.Wrap(err, errUpdate)
}

// Delete archives the workspace: Anthropic does not delete workspaces.
func (e *external) Delete(ctx context.Context, cr *v1alpha1.Workspace) (managed.ExternalDelete, error) {
	cr.SetConditions(xpv2.Deleting())
	err := e.client.ArchiveWorkspace(ctx, meta.GetExternalName(cr))
	if anthropic.IsNotFound(err) {
		return managed.ExternalDelete{}, nil
	}
	return managed.ExternalDelete{}, errors.Wrap(err, errArchive)
}

func (e *external) Disconnect(context.Context) error { return nil }

// params returns the fields of p to send. The workspace geo is only sent on
// creation.
func params(p v1alpha1.WorkspaceParameters, create bool) anthropic.WorkspaceParams {
	out := anthropic.WorkspaceParams{Name: &p.Name, DisplayColor: p.DisplayColor}
	if dr := p.DataResidency; dr != nil {
		out.AllowedInferenceGeos = dr.AllowedInferenceGeos
		out.DefaultInferenceGeo = dr.DefaultInferenceGeo
		if create {
			out.WorkspaceGeo = dr.WorkspaceGeo
		}
	}
	return out
}

func observation(w *anthropic.Workspace) v1alpha1.WorkspaceObservation {
	return v1alpha1.WorkspaceObservation{
		ID:           w.ID,
		Name:         w.Name,
		DisplayColor: w.DisplayColor,
		DataResidency: &v1alpha1.DataResidencyObservation{
			AllowedInferenceGeos: w.AllowedInferenceGeos,
			DefaultInferenceGeo:  w.DefaultInferenceGeo,
			WorkspaceGeo:         w.WorkspaceGeo,
		},
		CreatedAt:  timeOf(w.CreatedAt),
		ArchivedAt: timeOf(w.ArchivedAt),
	}
}

func timeOf(t time.Time) *metav1.Time {
	if t.IsZero() {
		return nil
	}
	return &metav1.Time{Time: t}
}

// drift returns the spec fields that differ from the workspace. A field the
// spec leaves unset is never compared.
func drift(p v1alpha1.WorkspaceParameters, w *anthropic.Workspace) []string {
	fields := map[string]bool{
		"name":         p.Name == w.Name,
		"displayColor": p.DisplayColor == nil || strings.EqualFold(*p.DisplayColor, w.DisplayColor),
	}
	if dr := p.DataResidency; dr != nil {
		fields["dataResidency.allowedInferenceGeos"] = dr.AllowedInferenceGeos == nil || sameSet(dr.AllowedInferenceGeos, w.AllowedInferenceGeos)
		fields["dataResidency.defaultInferenceGeo"] = reconciler.Same(dr.DefaultInferenceGeo, w.DefaultInferenceGeo)
		fields["dataResidency.workspaceGeo"] = reconciler.Same(dr.WorkspaceGeo, w.WorkspaceGeo)
	}
	return reconciler.Drift(fields)
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}

// lateInitialize fills the optional fields the spec leaves unset from the
// workspace and reports whether it filled any. It copies only values the CRD
// accepts, so that a geo Anthropic adds later cannot make the spec invalid.
func lateInitialize(p *v1alpha1.WorkspaceParameters, w *anthropic.Workspace) bool {
	filled := false
	if w.DisplayColor != "" {
		filled = reconciler.Fill(&p.DisplayColor, w.DisplayColor)
	}
	dr := p.DataResidency
	if dr == nil {
		dr = &v1alpha1.DataResidency{}
	}
	if !lateInitializeResidency(dr, w) {
		return filled
	}
	p.DataResidency = dr
	return true
}

// lateInitializeResidency fills the unset data residency fields from the
// workspace and reports whether it filled any.
func lateInitializeResidency(dr *v1alpha1.DataResidency, w *anthropic.Workspace) bool {
	filled := false
	if dr.AllowedInferenceGeos == nil && allowedFillable(dr, w.AllowedInferenceGeos) {
		dr.AllowedInferenceGeos = slices.Clone(w.AllowedInferenceGeos)
		filled = true
	}
	if allIn([]string{w.DefaultInferenceGeo}, "global", "us") && defaultAllowed(dr, w.DefaultInferenceGeo) {
		filled = reconciler.Fill(&dr.DefaultInferenceGeo, w.DefaultInferenceGeo) || filled
	}
	if allIn([]string{w.WorkspaceGeo}, "us") {
		filled = reconciler.Fill(&dr.WorkspaceGeo, w.WorkspaceGeo) || filled
	}
	return filled
}

// allowedFillable reports whether the observed allowed geos may fill those of
// dr: the CRD accepts them, and, like the default in the other direction,
// they allow the default that dr already has.
func allowedFillable(dr *v1alpha1.DataResidency, geos []string) bool {
	if len(geos) == 0 || !allIn(geos, "global", "us", anthropic.Unrestricted) {
		return false
	}
	return dr.DefaultInferenceGeo == nil || defaultAllowed(&v1alpha1.DataResidency{AllowedInferenceGeos: geos}, *dr.DefaultInferenceGeo)
}

// defaultAllowed reports whether geo may be the default inference geo of dr:
// the CRD requires it to be one of the allowed geos unless they are
// unrestricted or unset.
func defaultAllowed(dr *v1alpha1.DataResidency, geo string) bool {
	return dr.AllowedInferenceGeos == nil || slices.Contains(dr.AllowedInferenceGeos, anthropic.Unrestricted) || slices.Contains(dr.AllowedInferenceGeos, geo)
}

// allIn reports whether every value is one of the allowed ones.
func allIn(values []string, allowed ...string) bool {
	for _, v := range values {
		if !slices.Contains(allowed, v) {
			return false
		}
	}
	return true
}
