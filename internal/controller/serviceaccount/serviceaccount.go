// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package serviceaccount reconciles ServiceAccount managed resources with
// Anthropic service accounts and their workspace memberships.
package serviceaccount

import (
	"context"
	"slices"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/devantler-tech/provider-anthropic/apis/v1alpha1"
	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic"
	"github.com/devantler-tech/provider-anthropic/internal/controller/reconciler"
)

// defaultWorkspaceRole is the CRD default of spec.forProvider.workspaceRole.
const defaultWorkspaceRole = "workspace_developer"

const (
	errOwnRule     = "cannot read the federation rule the provider signs in with, which tells which service account is its own"
	errOwn         = "service account %s is the one the provider signs in with, so it is managed in the Console"
	errMemberships = "cannot list the workspace memberships of the Anthropic service account"
	errCreate      = "cannot create Anthropic service account"
	errUpdate      = "cannot update Anthropic service account"
	errAdd         = "cannot add the Anthropic service account to workspace %s"
	errRemove      = "cannot remove the Anthropic service account from workspace %s"
	errArchive     = "cannot archive Anthropic service account"
	errName        = "spec.forProvider.name is %q but the service account is named %q, and Anthropic cannot rename a service account"
)

// SetupGated adds a controller that reconciles ServiceAccounts once their CRD exists.
func SetupGated(mgr ctrl.Manager, o controller.Options, pool *anthropic.Pool) error {
	return reconciler.SetupGated(mgr, o, reconciler.Kind{
		GroupKind: v1alpha1.ServiceAccountGroupKind,
		GVK:       v1alpha1.ServiceAccountGroupVersionKind,
		Object:    &v1alpha1.ServiceAccount{},
		List:      &v1alpha1.ServiceAccountList{},
		Options: []managed.ReconcilerOption{
			managed.WithTypedExternalConnector[*v1alpha1.ServiceAccount](&reconciler.Connector[*v1alpha1.ServiceAccount]{
				Kube:     mgr.GetClient(),
				Usage:    reconciler.NewUsageTracker(mgr.GetClient()),
				Pool:     pool,
				External: NewExternal,
			}),
		},
	})
}

// NewExternal returns the external client of ServiceAccounts.
func NewExternal(c *anthropic.Client) managed.TypedExternalClient[*v1alpha1.ServiceAccount] {
	return &external{client: c}
}

// external is connected once per reconcile. It keeps the spec as it was
// before Observe late-initialized it, and what Observe saw.
type external struct {
	client      *anthropic.Client
	managed     *v1alpha1.ServiceAccountParameters
	observed    *anthropic.ServiceAccount
	memberships []anthropic.Membership
}

func (e *external) lookup() reconciler.Lookup[anthropic.ServiceAccount] {
	return reconciler.Lookup[anthropic.ServiceAccount]{
		Kind:     "service account",
		Prefix:   anthropic.ServiceAccountIDPrefix,
		Get:      e.client.GetServiceAccount,
		List:     e.client.ListServiceAccounts,
		ID:       func(s *anthropic.ServiceAccount) string { return s.ID },
		Name:     func(s *anthropic.ServiceAccount) string { return s.Name },
		Archived: (*anthropic.ServiceAccount).Archived,
	}
}

func (e *external) Observe(ctx context.Context, cr *v1alpha1.ServiceAccount) (managed.ExternalObservation, error) {
	s, adopted, err := e.find(ctx, cr)
	if err != nil || s == nil {
		return managed.ExternalObservation{}, err
	}
	e.observed = s
	obs := reconciler.ObserveExisting(cr, adopted)
	if meta.WasDeleted(cr) {
		cr.Status.AtProvider = observation(s, nil)
		return obs, nil
	}
	memberships, err := e.client.ListMemberships(ctx, s.ID)
	if err != nil {
		return managed.ExternalObservation{}, errors.Wrap(err, errMemberships)
	}
	e.memberships = memberships
	cr.Status.AtProvider = observation(s, memberships)

	p := &cr.Spec.ForProvider
	add, remove := membershipChanges(*p, memberships)
	fields := map[string]bool{
		"name":             p.Name == s.Name,
		"description":      reconciler.Same(p.Description, s.Description),
		"organizationRole": reconciler.Same(p.OrganizationRole, s.OrganizationRole),
		"workspaceIds":     len(add) == 0 && len(remove) == 0,
	}
	drifted := reconciler.Drift(fields)
	reconciler.RecordDrift(&obs, drifted)
	e.managed = p.DeepCopy()
	filled := false
	if reconciler.LateInitializes(cr) {
		filled = reconciler.Fill(&p.Description, s.Description)
		if s.OrganizationRole != "" {
			filled = reconciler.Fill(&p.OrganizationRole, s.OrganizationRole) || filled
		}
	}
	obs.ResourceLateInitialized = filled || adopted
	return obs, nil
}

// find returns the service account of cr, and whether it was adopted by name. It
// refuses the one the provider signs in with: changing its role or its
// workspaces, or archiving it, would lock the provider out of the organization.
// The provider's own rule is read every time, because the Console can point it at
// another service account.
func (e *external) find(ctx context.Context, cr *v1alpha1.ServiceAccount) (*anthropic.ServiceAccount, bool, error) {
	s, adopted, err := reconciler.Find(ctx, cr, cr.Spec.ForProvider.Name, e.lookup())
	if err != nil || s == nil {
		return nil, false, err
	}
	own, err := e.client.GetFederationRule(ctx, e.client.FederationRuleID())
	if err != nil {
		return nil, false, errors.Wrap(err, errOwnRule)
	}
	if own.ServiceAccountID == s.ID {
		return nil, false, errors.Errorf(errOwn, s.ID)
	}
	return s, adopted, nil
}

// Create creates the service account. Its workspace memberships follow in
// the Update of the next reconcile, which Crossplane starts right away.
func (e *external) Create(ctx context.Context, cr *v1alpha1.ServiceAccount) (managed.ExternalCreation, error) {
	p := cr.Spec.ForProvider
	cr.SetConditions(xpv2.Creating())
	s, err := e.client.CreateServiceAccount(ctx, anthropic.ServiceAccountParams{
		Name:             &p.Name,
		Description:      p.Description,
		OrganizationRole: p.OrganizationRole,
	})
	if err != nil {
		return managed.ExternalCreation{}, errors.Wrap(err, errCreate)
	}
	meta.SetExternalName(cr, s.ID)
	return managed.ExternalCreation{}, nil
}

// Update sends only the fields that differ, so that an admin service account
// made in the Console stays manageable: Anthropic refuses the admin role from
// the provider even when it is unchanged. Then it makes the explicit
// workspace memberships match the spec.
func (e *external) Update(ctx context.Context, cr *v1alpha1.ServiceAccount) (managed.ExternalUpdate, error) {
	p := cr.Spec.ForProvider
	if e.managed != nil {
		p = *e.managed
	}
	id := meta.GetExternalName(cr)
	if err := e.updateFields(ctx, id, p); err != nil {
		return managed.ExternalUpdate{}, err
	}
	return managed.ExternalUpdate{}, e.updateMemberships(ctx, id, p)
}

// updateFields sends the fields of p that differ from the service account
// Observe saw.
func (e *external) updateFields(ctx context.Context, id string, p v1alpha1.ServiceAccountParameters) error {
	o := e.observed
	if o == nil {
		return nil
	}
	if p.Name != o.Name {
		return errors.Errorf(errName, p.Name, o.Name)
	}
	var change anthropic.ServiceAccountParams
	if !reconciler.Same(p.Description, o.Description) {
		change.Description = p.Description
	}
	if !reconciler.Same(p.OrganizationRole, o.OrganizationRole) {
		change.OrganizationRole = p.OrganizationRole
	}
	if change.Description == nil && change.OrganizationRole == nil {
		return nil
	}
	_, err := e.client.UpdateServiceAccount(ctx, id, change)
	return errors.Wrap(err, errUpdate)
}

// updateMemberships makes the explicit workspace memberships match p.
func (e *external) updateMemberships(ctx context.Context, id string, p v1alpha1.ServiceAccountParameters) error {
	add, remove := membershipChanges(p, e.memberships)
	role := ptr.Deref(p.WorkspaceRole, defaultWorkspaceRole)
	for _, ws := range add {
		if err := e.client.SetMembership(ctx, id, ws, role); err != nil {
			return errors.Wrapf(err, errAdd, ws)
		}
	}
	for _, ws := range remove {
		if err := e.client.RemoveMembership(ctx, id, ws); err != nil && !anthropic.IsNotFound(err) {
			return errors.Wrapf(err, errRemove, ws)
		}
	}
	return nil
}

// Delete archives the service account. Anthropic refuses while a live
// federation rule targets it; the error says so and the deletion is retried.
func (e *external) Delete(ctx context.Context, cr *v1alpha1.ServiceAccount) (managed.ExternalDelete, error) {
	return reconciler.Archive(ctx, cr, e.client.ArchiveServiceAccount, errArchive)
}

func (e *external) Disconnect(context.Context) error { return nil }

// membershipChanges returns the workspaces to add the service account to, or
// to change its role in, and the explicit memberships to remove, so that its
// explicit memberships are exactly spec.forProvider.workspaceIds. Without
// workspaceIds the memberships are not managed. An implicit membership is
// never removed, and satisfies a workspace that the spec lists only when it has
// the role the spec asks for.
func membershipChanges(p v1alpha1.ServiceAccountParameters, observed []anthropic.Membership) (add, remove []string) {
	if len(p.WorkspaceIDs) == 0 {
		return nil, nil
	}
	role := ptr.Deref(p.WorkspaceRole, defaultWorkspaceRole)
	for _, ws := range p.WorkspaceIDs {
		i := slices.IndexFunc(observed, func(m anthropic.Membership) bool { return m.WorkspaceID == ws })
		if i < 0 || observed[i].WorkspaceRole != role {
			add = append(add, ws)
		}
	}
	for _, m := range observed {
		if !m.Implicit && !slices.Contains(p.WorkspaceIDs, m.WorkspaceID) {
			remove = append(remove, m.WorkspaceID)
		}
	}
	slices.Sort(add)
	slices.Sort(remove)
	return slices.Compact(add), remove
}

func observation(s *anthropic.ServiceAccount, memberships []anthropic.Membership) v1alpha1.ServiceAccountObservation {
	out := v1alpha1.ServiceAccountObservation{
		ID:               s.ID,
		Name:             s.Name,
		Description:      s.Description,
		OrganizationRole: s.OrganizationRole,
		CreatedAt:        timeOf(s.CreatedAt),
		ArchivedAt:       timeOf(s.ArchivedAt),
	}
	for _, m := range memberships {
		out.Workspaces = append(out.Workspaces, v1alpha1.ServiceAccountWorkspaceObservation{
			WorkspaceID: m.WorkspaceID, WorkspaceRole: m.WorkspaceRole, Implicit: m.Implicit,
		})
	}
	return out
}

func timeOf(t time.Time) *metav1.Time {
	if t.IsZero() {
		return nil
	}
	return &metav1.Time{Time: t}
}
