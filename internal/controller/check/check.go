// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package check reconciles Check managed resources with Healthchecks checks.
package check

import (
	"context"
	"slices"
	"strings"

	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/devantler-tech/provider-healthchecks/apis/v1alpha1"
	"github.com/devantler-tech/provider-healthchecks/internal/clients/healthchecks"
	"github.com/devantler-tech/provider-healthchecks/internal/controller/reconciler"
)

// ConnectionKeyPingURL is the connection secret key of the check's ping URL.
const ConnectionKeyPingURL = "pingURL"

// Healthchecks field names, as the API and the drift report name them.
const (
	fieldSlug     = "slug"
	fieldChannels = "channels"
)

const (
	errNotUUID  = "external name %q is not a Healthchecks check UUID"
	errGet      = "cannot get Healthchecks check"
	errChannels = "cannot list the integrations of the Healthchecks project"
	errResolve  = "cannot resolve spec.forProvider.channels"
	errCreate   = "cannot create Healthchecks check"
	errUpdate   = "cannot update Healthchecks check"
	errDelete   = "cannot delete Healthchecks check"
)

// SetupGated adds a controller that reconciles Checks once their CRD exists.
func SetupGated(mgr ctrl.Manager, o controller.Options) error {
	return reconciler.SetupGated(mgr, o, reconciler.Kind{
		GroupKind: v1alpha1.CheckGroupKind,
		GVK:       v1alpha1.CheckGroupVersionKind,
		Object:    &v1alpha1.Check{},
		List:      &v1alpha1.CheckList{},
		Options: []managed.ReconcilerOption{
			managed.WithTypedExternalConnector[*v1alpha1.Check](&reconciler.Connector[*v1alpha1.Check]{
				Kube:     mgr.GetClient(),
				Usage:    reconciler.NewUsageTracker(mgr.GetClient()),
				External: NewExternal,
			}),
		},
	})
}

// NewExternal returns the external client of Checks.
func NewExternal(c *healthchecks.Client, _ client.Client) managed.TypedExternalClient[*v1alpha1.Check] {
	return &external{client: c}
}

// external is connected once per reconcile, so it caches the project's
// integrations for the Observe and Update of that one reconcile, and the spec
// as it was before Observe late-initialized it.
type external struct {
	client   *healthchecks.Client
	channels []healthchecks.Channel
	loaded   bool
	// managed is the spec before late initialization: the fields the user
	// set. Update sends only those, never a value Observe copied from the
	// check, which a concurrent change could have made stale.
	managed *v1alpha1.CheckParameters
}

// resolveChannels returns the integration ids that refs name. An empty list
// needs no request.
func (e *external) resolveChannels(ctx context.Context, refs []string) ([]string, error) {
	if len(refs) == 0 {
		return []string{}, nil
	}
	if !e.loaded {
		channels, err := e.client.ListChannels(ctx)
		if err != nil {
			return nil, errors.Wrap(err, errChannels)
		}
		e.channels, e.loaded = channels, true
	}
	ids, err := healthchecks.ResolveChannels(e.channels, refs)
	return ids, errors.Wrap(err, errResolve)
}

func (e *external) Observe(ctx context.Context, cr *v1alpha1.Check) (managed.ExternalObservation, error) {
	id := meta.GetExternalName(cr)
	if id == "" {
		return managed.ExternalObservation{}, nil
	}
	if !healthchecks.IsUUID(id) {
		// No check can have this external name, so a deletion has nothing
		// to delete and must not be held up by it.
		if meta.WasDeleted(cr) {
			return managed.ExternalObservation{}, nil
		}
		return managed.ExternalObservation{}, errors.Errorf(errNotUUID, id)
	}

	c, err := e.client.GetCheck(ctx, id)
	if healthchecks.IsNotFound(err) {
		return managed.ExternalObservation{}, nil
	}
	if err != nil {
		return managed.ExternalObservation{}, errors.Wrap(err, errGet)
	}

	cr.Status.AtProvider = observation(c)
	cr.SetConditions(xpv2.Available())
	obs := managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: true, ConnectionDetails: connectionDetails(c)}

	// Whether the spec matches does not matter to a deletion, and a channel
	// reference that no longer resolves must not stop one.
	if meta.WasDeleted(cr) {
		return obs, nil
	}

	p := &cr.Spec.ForProvider
	var channels []string
	if p.Channels != nil {
		if channels, err = e.resolveChannels(ctx, *p.Channels); err != nil {
			return managed.ExternalObservation{}, err
		}
	}
	drifted := drift(*p, cr.Status.AtProvider, channels)
	obs.ResourceUpToDate = len(drifted) == 0
	obs.Diff = strings.Join(drifted, ", ")
	e.managed = p.DeepCopy()
	obs.ResourceLateInitialized = lateInitialize(p, cr.Status.AtProvider)
	return obs, nil
}

// Create creates the check. Crossplane records the external name only after
// Create returns, so a create that Healthchecks saved but whose answer was
// lost is repeated. With a slug, Create asks Healthchecks to find the check
// with that slug first, so the repeat updates the check the first attempt
// made rather than adding another; without one, a repeat can add a second
// check. That is also how a spec adopts an existing check with its slug.
func (e *external) Create(ctx context.Context, cr *v1alpha1.Check) (managed.ExternalCreation, error) {
	in, err := e.input(ctx, cr.Spec.ForProvider)
	if err != nil {
		return managed.ExternalCreation{}, err
	}
	if s := cr.Spec.ForProvider.Slug; s != nil && *s != "" {
		in.Unique = []string{fieldSlug}
	}
	cr.SetConditions(xpv2.Creating())
	c, err := e.client.CreateCheck(ctx, in)
	if err != nil {
		return managed.ExternalCreation{}, errors.Wrap(err, errCreate)
	}
	meta.SetExternalName(cr, c.UUID)
	return managed.ExternalCreation{ConnectionDetails: connectionDetails(c)}, nil
}

// Update sends every field the spec sets, and only those: when Observe
// late-initialized the spec earlier in the same reconcile, the fields it
// filled in are left out.
func (e *external) Update(ctx context.Context, cr *v1alpha1.Check) (managed.ExternalUpdate, error) {
	p := cr.Spec.ForProvider
	if e.managed != nil {
		p = *e.managed
	}
	in, err := e.input(ctx, p)
	if err != nil {
		return managed.ExternalUpdate{}, err
	}
	c, err := e.client.UpdateCheck(ctx, meta.GetExternalName(cr), in)
	if err != nil {
		return managed.ExternalUpdate{}, errors.Wrap(err, errUpdate)
	}
	return managed.ExternalUpdate{ConnectionDetails: connectionDetails(c)}, nil
}

func (e *external) Delete(ctx context.Context, cr *v1alpha1.Check) (managed.ExternalDelete, error) {
	cr.SetConditions(xpv2.Deleting())
	err := e.client.DeleteCheck(ctx, meta.GetExternalName(cr))
	return managed.ExternalDelete{}, errors.Wrap(err, errDelete)
}

func (e *external) Disconnect(_ context.Context) error {
	return nil
}

// input returns the create or update request for the spec: every field the
// spec sets, in the API's form, with integration names resolved to ids
// before anything is sent. A schedule makes the check a cron check and a
// timeout a simple one; the CRD allows only one of them.
func (e *external) input(ctx context.Context, p v1alpha1.CheckParameters) (healthchecks.CheckInput, error) {
	var channels *string
	if p.Channels != nil {
		ids, err := e.resolveChannels(ctx, *p.Channels)
		if err != nil {
			return healthchecks.CheckInput{}, err
		}
		channels = ptr.To(healthchecks.JoinList(ids))
	}
	return healthchecks.CheckInput{
		Name:              p.Name,
		Slug:              p.Slug,
		Tags:              join(p.Tags, healthchecks.JoinTags),
		Desc:              p.Description,
		Timeout:           p.Timeout,
		Grace:             p.Grace,
		Schedule:          p.Schedule,
		TZ:                p.Timezone,
		ManualResume:      p.ManualResume,
		Methods:           p.Methods,
		Channels:          channels,
		StartKw:           join(p.StartKeywords, healthchecks.JoinList),
		SuccessKw:         join(p.SuccessKeywords, healthchecks.JoinList),
		FailureKw:         join(p.FailureKeywords, healthchecks.JoinList),
		FilterSubject:     p.FilterSubject,
		FilterBody:        p.FilterBody,
		FilterHTTPBody:    p.FilterHTTPBody,
		FilterDefaultFail: p.FilterDefaultFail,
	}, nil
}

func join(items *[]string, f func([]string) string) *string {
	if items == nil {
		return nil
	}
	return ptr.To(f(*items))
}

// observation returns the status of a check. The ping, update, pause and
// resume URLs are left out; the ping URL is in the connection secret. That
// does not keep the check from being pinged by readers of the resource: its
// UUID, which is also the external name, is enough to ping it.
func observation(c *healthchecks.Check) v1alpha1.CheckObservation {
	return v1alpha1.CheckObservation{
		UUID:              c.UUID,
		Status:            c.Status,
		Started:           ptr.To(c.Started),
		LastPing:          ptr.Deref(c.LastPing, ""),
		NextPing:          ptr.Deref(c.NextPing, ""),
		NPings:            ptr.To(c.NPings),
		Name:              c.Name,
		Slug:              c.Slug,
		Tags:              healthchecks.SplitTags(c.Tags),
		Description:       c.Desc,
		Timeout:           c.Timeout,
		Schedule:          ptr.Deref(c.Schedule, ""),
		Timezone:          ptr.Deref(c.TZ, ""),
		Grace:             ptr.To(c.Grace),
		ManualResume:      ptr.To(c.ManualResume),
		Methods:           c.Methods,
		Channels:          healthchecks.SplitList(c.Channels),
		StartKeywords:     healthchecks.SplitList(c.StartKw),
		SuccessKeywords:   healthchecks.SplitList(c.SuccessKw),
		FailureKeywords:   healthchecks.SplitList(c.FailureKw),
		FilterSubject:     ptr.To(c.FilterSubject),
		FilterBody:        ptr.To(c.FilterBody),
		FilterHTTPBody:    ptr.To(c.FilterHTTPBody),
		FilterDefaultFail: ptr.To(c.FilterDefaultFail),
	}
}

func connectionDetails(c *healthchecks.Check) managed.ConnectionDetails {
	return managed.ConnectionDetails{ConnectionKeyPingURL: []byte(c.PingURL)}
}

// A comparison is whether one spec field matches the check.
type comparison struct {
	field string
	same  bool
}

// drift returns the spec fields that differ from the check. A field the spec
// leaves unset is never compared. Tags, integrations and keywords compare as
// sets; channels are the ids the spec's integrations resolved to; a legacy
// time zone name compares as the canonical name Healthchecks stores for it.
func drift(p v1alpha1.CheckParameters, o v1alpha1.CheckObservation, channels []string) []string {
	var out []string
	for _, c := range []comparison{
		{"name", same(p.Name, o.Name)},
		{fieldSlug, same(p.Slug, o.Slug)},
		{"tags", sameSet(p.Tags, o.Tags)},
		{"description", same(p.Description, o.Description)},
		{"timeout", samePtr(p.Timeout, o.Timeout)},
		{"schedule", same(p.Schedule, o.Schedule)},
		{"timezone", p.Timezone == nil || healthchecks.CanonicalTimezone(*p.Timezone) == o.Timezone},
		{"grace", samePtr(p.Grace, o.Grace)},
		{"manualResume", samePtr(p.ManualResume, o.ManualResume)},
		{"methods", same(p.Methods, o.Methods)},
		{fieldChannels, p.Channels == nil || healthchecks.SameSet(channels, o.Channels)},
		{"startKeywords", sameSet(p.StartKeywords, o.StartKeywords)},
		{"successKeywords", sameSet(p.SuccessKeywords, o.SuccessKeywords)},
		{"failureKeywords", sameSet(p.FailureKeywords, o.FailureKeywords)},
		{"filterSubject", samePtr(p.FilterSubject, o.FilterSubject)},
		{"filterBody", samePtr(p.FilterBody, o.FilterBody)},
		{"filterHTTPBody", samePtr(p.FilterHTTPBody, o.FilterHTTPBody)},
		{"filterDefaultFail", samePtr(p.FilterDefaultFail, o.FilterDefaultFail)},
	} {
		if !c.same {
			out = append(out, c.field)
		}
	}
	return out
}

func same[T comparable](want *T, got T) bool {
	return want == nil || *want == got
}

func samePtr[T comparable](want, got *T) bool {
	return want == nil || (got != nil && *want == *got)
}

func sameSet(want *[]string, got []string) bool {
	return want == nil || healthchecks.SameSet(*want, got)
}

// lateInitialize fills the fields the spec leaves unset from the check and
// reports whether it filled any. The reconciler saves the spec only when the
// management policies include LateInitialize. It leaves out two kinds of
// field. The timeout, schedule and timezone: a spec given the timeout could
// not add a schedule later, because the CRD refuses both. And the
// integrations: their ids would stay in the spec after someone deletes the
// integration in Healthchecks, and fail every later reconcile.
func lateInitialize(p *v1alpha1.CheckParameters, o v1alpha1.CheckObservation) bool {
	filled := []bool{
		fill(&p.Name, o.Name),
		fill(&p.Slug, o.Slug),
		fill(&p.Tags, slices.Clone(nonNil(o.Tags))),
		fill(&p.Description, o.Description),
		fillPtr(&p.Grace, o.Grace),
		fillPtr(&p.ManualResume, o.ManualResume),
		fill(&p.Methods, o.Methods),
		fill(&p.StartKeywords, slices.Clone(nonNil(o.StartKeywords))),
		fill(&p.SuccessKeywords, slices.Clone(nonNil(o.SuccessKeywords))),
		fill(&p.FailureKeywords, slices.Clone(nonNil(o.FailureKeywords))),
		fillPtr(&p.FilterSubject, o.FilterSubject),
		fillPtr(&p.FilterBody, o.FilterBody),
		fillPtr(&p.FilterHTTPBody, o.FilterHTTPBody),
		fillPtr(&p.FilterDefaultFail, o.FilterDefaultFail),
	}
	return slices.Contains(filled, true)
}

func fill[T any](dst **T, v T) bool {
	if *dst != nil {
		return false
	}
	*dst = &v
	return true
}

func fillPtr[T any](dst **T, v *T) bool {
	if v == nil {
		return false
	}
	return fill(dst, *v)
}

// nonNil returns s, or an empty list for nil, so that a late-initialized
// empty list is saved as [] and stays managed.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
