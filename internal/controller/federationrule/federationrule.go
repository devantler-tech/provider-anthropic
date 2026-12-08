// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package federationrule reconciles FederationRule managed resources with
// Anthropic Workload Identity Federation rules.
package federationrule

import (
	"context"
	"maps"
	"slices"
	"strings"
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

const (
	errOrganization = "cannot read the Anthropic organization ID for the connection details"
	errCreate       = "cannot create Anthropic federation rule"
	errUpdate       = "cannot update Anthropic federation rule"
	errDisable      = "cannot disable the Anthropic federation rule in workspace %s"
	errArchive      = "cannot archive Anthropic federation rule"
	errUnresolved   = "spec.forProvider.%s is not resolved yet"
	errIssuer       = "spec.forProvider.issuerId is %s but the rule uses issuer %s, and Anthropic cannot move a rule to another issuer; delete the rule and create a new one"

	// The only scopes Anthropic lets a federated caller manage.
	scopeDeveloper = "workspace:developer"
	scopeInference = "workspace:inference"
)

// SetupGated adds a controller that reconciles FederationRules once their CRD exists.
func SetupGated(mgr ctrl.Manager, o controller.Options, pool *anthropic.Pool) error {
	return reconciler.SetupGated(mgr, o, reconciler.Kind{
		GroupKind: v1alpha1.FederationRuleGroupKind,
		GVK:       v1alpha1.FederationRuleGroupVersionKind,
		Object:    &v1alpha1.FederationRule{},
		List:      &v1alpha1.FederationRuleList{},
		Options: []managed.ReconcilerOption{
			managed.WithTypedExternalConnector[*v1alpha1.FederationRule](&reconciler.Connector[*v1alpha1.FederationRule]{
				Kube:     mgr.GetClient(),
				Usage:    reconciler.NewUsageTracker(mgr.GetClient()),
				Pool:     pool,
				External: NewExternal,
			}),
		},
	})
}

// NewExternal returns the external client of FederationRules.
func NewExternal(c *anthropic.Client) managed.TypedExternalClient[*v1alpha1.FederationRule] {
	return &external{client: c}
}

// external is connected once per reconcile. It keeps the spec as it was
// before Observe late-initialized it, and the rule Observe saw.
type external struct {
	client   *anthropic.Client
	managed  *v1alpha1.FederationRuleParameters
	observed *anthropic.FederationRule
}

func (e *external) lookup() reconciler.Lookup[anthropic.FederationRule] {
	return reconciler.Lookup[anthropic.FederationRule]{
		Kind:     "federation rule",
		Prefix:   anthropic.FederationRuleIDPrefix,
		Get:      e.client.GetFederationRule,
		List:     e.client.ListFederationRules,
		ID:       func(r *anthropic.FederationRule) string { return r.ID },
		Name:     func(r *anthropic.FederationRule) string { return r.Name },
		Archived: (*anthropic.FederationRule).Archived,
	}
}

func (e *external) Observe(ctx context.Context, cr *v1alpha1.FederationRule) (managed.ExternalObservation, error) {
	r, adopted, err := reconciler.Find(ctx, cr, cr.Spec.ForProvider.Name, e.lookup())
	if err != nil || r == nil {
		return managed.ExternalObservation{}, err
	}
	if err := manageable(r, e.client.FederationRuleID()); err != nil {
		return managed.ExternalObservation{}, err
	}
	e.observed = r
	cr.Status.AtProvider = observation(r)
	cr.SetConditions(xpv2.Available())
	obs := managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: true, ResourceLateInitialized: adopted}
	if meta.WasDeleted(cr) {
		return obs, nil
	}
	if obs.ConnectionDetails, err = e.connectionDetails(ctx, r); err != nil {
		return managed.ExternalObservation{}, err
	}
	p := &cr.Spec.ForProvider
	drifted := drift(*p, r)
	obs.ResourceUpToDate = len(drifted) == 0
	obs.Diff = strings.Join(drifted, ", ")
	e.managed = p.DeepCopy()
	filled := false
	if reconciler.LateInitializes(cr) {
		filled = reconciler.Fill(&p.Description, r.Description)
		if r.TokenLifetimeSeconds > 0 {
			filled = reconciler.Fill(&p.TokenLifetimeSeconds, r.TokenLifetimeSeconds) || filled
		}
	}
	obs.ResourceLateInitialized = filled || adopted
	return obs, nil
}

// manageable refuses the rules the provider must leave alone: a rule whose
// scope only the Console can change, such as an org:admin rule, because
// every update would fail and a delete could lock the provider out, and the
// rule the provider itself signs in with, whatever its scope.
func manageable(r *anthropic.FederationRule, own string) error {
	if r.ID == own {
		return errors.Errorf("federation rule %s is the one the provider signs in with, so it is managed in the Console", r.ID)
	}
	if r.OAuthScope != scopeDeveloper && r.OAuthScope != scopeInference {
		return errors.Errorf("federation rule %s has the scope %q, which only the Console can manage", r.ID, r.OAuthScope)
	}
	return nil
}

func (e *external) Create(ctx context.Context, cr *v1alpha1.FederationRule) (managed.ExternalCreation, error) {
	p := cr.Spec.ForProvider
	for field, v := range map[string]*string{"issuerId": p.IssuerID, "target.serviceAccountId": p.Target.ServiceAccountID} {
		if ptr.Deref(v, "") == "" {
			return managed.ExternalCreation{}, errors.Errorf(errUnresolved, field)
		}
	}
	in := anthropic.FederationRuleParams{
		Name:                 &p.Name,
		Description:          p.Description,
		IssuerID:             p.IssuerID,
		Match:                match(p.Match),
		ServiceAccountID:     p.Target.ServiceAccountID,
		OAuthScope:           &p.OAuthScope,
		TokenLifetimeSeconds: p.TokenLifetimeSeconds,
	}
	if ptr.Deref(p.AppliesToAllWorkspaces, false) {
		in.AppliesToAllWorkspaces = ptr.To(true)
	} else {
		if ptr.Deref(p.WorkspaceID, "") == "" {
			return managed.ExternalCreation{}, errors.Errorf(errUnresolved, "workspaceId")
		}
		in.WorkspaceID = p.WorkspaceID
	}
	cr.SetConditions(xpv2.Creating())
	r, err := e.client.CreateFederationRule(ctx, in)
	if err != nil {
		return managed.ExternalCreation{}, errors.Wrap(err, errCreate)
	}
	meta.SetExternalName(cr, r.ID)
	cd, err := e.connectionDetails(ctx, r)
	return managed.ExternalCreation{ConnectionDetails: cd}, err
}

// Update sends only the fields that differ from the rule, out of those the
// user set. A rule that should be enabled in one workspace is first
// disabled in every other one, because Anthropic replaces a single workspace
// enablement but refuses to when there are several.
func (e *external) Update(ctx context.Context, cr *v1alpha1.FederationRule) (managed.ExternalUpdate, error) {
	p := cr.Spec.ForProvider
	if e.managed != nil {
		p = *e.managed
	}
	id := meta.GetExternalName(cr)
	o := e.observed
	if o == nil {
		var err error
		if o, err = e.client.GetFederationRule(ctx, id); err != nil {
			return managed.ExternalUpdate{}, errors.Wrap(err, errUpdate)
		}
	}
	if p.IssuerID != nil && *p.IssuerID != o.IssuerID {
		return managed.ExternalUpdate{}, errors.Errorf(errIssuer, *p.IssuerID, o.IssuerID)
	}
	change := fieldChanges(p, o)
	if err := e.workspaceChange(ctx, id, p, o, &change); err != nil {
		return managed.ExternalUpdate{}, err
	}
	r := o
	if change != (anthropic.FederationRuleParams{}) {
		var err error
		if r, err = e.client.UpdateFederationRule(ctx, id, change); err != nil {
			return managed.ExternalUpdate{}, errors.Wrap(err, errUpdate)
		}
	}
	cd, err := e.connectionDetails(ctx, r)
	return managed.ExternalUpdate{ConnectionDetails: cd}, err
}

// fieldChanges returns the fields of p, other than the workspaces, that
// differ from the rule.
func fieldChanges(p v1alpha1.FederationRuleParameters, o *anthropic.FederationRule) anthropic.FederationRuleParams {
	var change anthropic.FederationRuleParams
	if p.Name != o.Name {
		change.Name = &p.Name
	}
	if !reconciler.Same(p.Description, o.Description) {
		change.Description = p.Description
	}
	if want := match(p.Match); !sameMatch(*want, o.Match) {
		change.Match = want
	}
	if sa := ptr.Deref(p.Target.ServiceAccountID, ""); sa != "" && sa != o.ServiceAccountID {
		change.ServiceAccountID = &sa
	}
	if p.OAuthScope != o.OAuthScope {
		change.OAuthScope = &p.OAuthScope
	}
	if !reconciler.Same(p.TokenLifetimeSeconds, o.TokenLifetimeSeconds) {
		change.TokenLifetimeSeconds = p.TokenLifetimeSeconds
	}
	return change
}

// workspaceChange adds to change what makes the rule apply where p says. A
// rule that should be enabled in one workspace is first disabled in every
// other one.
func (e *external) workspaceChange(ctx context.Context, id string, p v1alpha1.FederationRuleParameters, o *anthropic.FederationRule, change *anthropic.FederationRuleParams) error {
	if ptr.Deref(p.AppliesToAllWorkspaces, false) {
		if !o.AppliesToAllWorkspaces {
			change.AppliesToAllWorkspaces = ptr.To(true)
		}
		return nil
	}
	ws := ptr.Deref(p.WorkspaceID, "")
	if ws == "" || sameWorkspaces(ws, o) {
		return nil
	}
	if err := e.narrowWorkspaces(ctx, id, ws, o.EnabledWorkspaces()); err != nil {
		return err
	}
	change.WorkspaceID = &ws
	if o.AppliesToAllWorkspaces {
		change.AppliesToAllWorkspaces = ptr.To(false)
	}
	return nil
}

// narrowWorkspaces disables the rule in every enabled workspace but one,
// keeping want if it is enabled, so that a workspace_id update can replace
// the remaining one.
func (e *external) narrowWorkspaces(ctx context.Context, id, want string, enabled []string) error {
	keep := ""
	switch {
	case slices.Contains(enabled, want):
		keep = want
	case len(enabled) > 0:
		keep = enabled[0]
	}
	for _, ws := range enabled {
		if ws == keep {
			continue
		}
		if err := e.client.DisableFederationRuleWorkspace(ctx, id, ws); err != nil && !anthropic.IsNotFound(err) {
			return errors.Wrapf(err, errDisable, ws)
		}
	}
	return nil
}

// Delete archives the rule, which also stops it minting tokens anywhere.
func (e *external) Delete(ctx context.Context, cr *v1alpha1.FederationRule) (managed.ExternalDelete, error) {
	cr.SetConditions(xpv2.Deleting())
	err := e.client.ArchiveFederationRule(ctx, meta.GetExternalName(cr))
	if anthropic.IsNotFound(err) {
		return managed.ExternalDelete{}, nil
	}
	return managed.ExternalDelete{}, errors.Wrap(err, errArchive)
}

func (e *external) Disconnect(context.Context) error { return nil }

// connectionDetails returns what a workload needs to exchange its identity
// token under the rule. WORKSPACE_ID is empty when the rule applies to every
// workspace, or is enabled in several, because the workload must then pick
// one itself.
func (e *external) connectionDetails(ctx context.Context, r *anthropic.FederationRule) (managed.ConnectionDetails, error) {
	org, err := e.client.OrganizationID(ctx)
	if err != nil {
		return nil, errors.Wrap(err, errOrganization)
	}
	workspace := ""
	if enabled := r.EnabledWorkspaces(); !r.AppliesToAllWorkspaces && len(enabled) == 1 {
		workspace = enabled[0]
	}
	return managed.ConnectionDetails{
		v1alpha1.ConnectionKeyFederationRuleID: []byte(r.ID),
		v1alpha1.ConnectionKeyOrganizationID:   []byte(org),
		v1alpha1.ConnectionKeyServiceAccountID: []byte(r.ServiceAccountID),
		v1alpha1.ConnectionKeyWorkspaceID:      []byte(workspace),
	}, nil
}

func match(m v1alpha1.FederationRuleMatch) *anthropic.RuleMatch {
	return &anthropic.RuleMatch{
		SubjectPrefix: ptr.Deref(m.SubjectPrefix, ""),
		Audience:      ptr.Deref(m.Audience, ""),
		Claims:        m.Claims,
		Condition:     ptr.Deref(m.Condition, ""),
	}
}

// observedMatch returns the live match in the form of the spec, leaving out
// every matcher the rule does not use.
func observedMatch(m anthropic.RuleMatch) *v1alpha1.FederationRuleMatch {
	nonEmpty := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	var claims map[string]string
	if len(m.Claims) > 0 {
		claims = maps.Clone(m.Claims)
	}
	return &v1alpha1.FederationRuleMatch{
		SubjectPrefix: nonEmpty(m.SubjectPrefix),
		Audience:      nonEmpty(m.Audience),
		Claims:        claims,
		Condition:     nonEmpty(m.Condition),
	}
}

// sameMatch compares two match blocks. Anthropic replaces the match as a
// whole, so every matcher counts, set or not.
func sameMatch(a, b anthropic.RuleMatch) bool {
	return a.SubjectPrefix == b.SubjectPrefix && a.Audience == b.Audience && a.Condition == b.Condition &&
		maps.Equal(a.Claims, b.Claims)
}

// sameWorkspaces reports whether the rule is enabled in exactly the one
// workspace ws.
func sameWorkspaces(ws string, r *anthropic.FederationRule) bool {
	return !r.AppliesToAllWorkspaces && slices.Equal(r.EnabledWorkspaces(), []string{ws})
}

// drift returns the spec fields that differ from the rule.
func drift(p v1alpha1.FederationRuleParameters, r *anthropic.FederationRule) []string {
	workspaces := true
	if ptr.Deref(p.AppliesToAllWorkspaces, false) {
		workspaces = r.AppliesToAllWorkspaces
	} else if ws := ptr.Deref(p.WorkspaceID, ""); ws != "" {
		workspaces = sameWorkspaces(ws, r)
	}
	return reconciler.Drift(map[string]bool{
		"name":                    p.Name == r.Name,
		"description":             reconciler.Same(p.Description, r.Description),
		"issuerId":                reconciler.Same(p.IssuerID, r.IssuerID),
		"match":                   sameMatch(*match(p.Match), r.Match),
		"target.serviceAccountId": reconciler.Same(p.Target.ServiceAccountID, r.ServiceAccountID),
		"oauthScope":              p.OAuthScope == r.OAuthScope,
		"tokenLifetimeSeconds":    reconciler.Same(p.TokenLifetimeSeconds, r.TokenLifetimeSeconds),
		"workspaces":              workspaces,
	})
}

func observation(r *anthropic.FederationRule) v1alpha1.FederationRuleObservation {
	return v1alpha1.FederationRuleObservation{
		ID:                     r.ID,
		Name:                   r.Name,
		Description:            r.Description,
		IssuerID:               r.IssuerID,
		ServiceAccountID:       r.ServiceAccountID,
		Match:                  observedMatch(r.Match),
		OAuthScope:             r.OAuthScope,
		TokenLifetimeSeconds:   r.TokenLifetimeSeconds,
		AppliesToAllWorkspaces: r.AppliesToAllWorkspaces,
		WorkspaceIDs:           r.EnabledWorkspaces(),
		CreatedAt:              timeOf(r.CreatedAt),
		ArchivedAt:             timeOf(r.ArchivedAt),
	}
}

func timeOf(t time.Time) *metav1.Time {
	if t.IsZero() {
		return nil
	}
	return &metav1.Time{Time: t}
}
