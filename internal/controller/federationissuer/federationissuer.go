// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package federationissuer reconciles FederationIssuer managed resources with
// Anthropic Workload Identity Federation issuers.
package federationissuer

import (
	"context"
	"encoding/json"
	"reflect"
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
	errCreate  = "cannot create Anthropic federation issuer"
	errUpdate  = "cannot update Anthropic federation issuer"
	errArchive = "cannot archive Anthropic federation issuer"
	errKey     = "spec.forProvider.jwks.keys[%d] is not a JSON object"
)

// SetupGated adds a controller that reconciles FederationIssuers once their CRD exists.
func SetupGated(mgr ctrl.Manager, o controller.Options, pool *anthropic.Pool) error {
	return reconciler.SetupGated(mgr, o, reconciler.Kind{
		GroupKind: v1alpha1.FederationIssuerGroupKind,
		GVK:       v1alpha1.FederationIssuerGroupVersionKind,
		Object:    &v1alpha1.FederationIssuer{},
		List:      &v1alpha1.FederationIssuerList{},
		Options: []managed.ReconcilerOption{
			managed.WithTypedExternalConnector[*v1alpha1.FederationIssuer](&reconciler.Connector[*v1alpha1.FederationIssuer]{
				Kube:     mgr.GetClient(),
				Usage:    reconciler.NewUsageTracker(mgr.GetClient()),
				Pool:     pool,
				External: NewExternal,
			}),
		},
	})
}

// NewExternal returns the external client of FederationIssuers.
func NewExternal(c *anthropic.Client) managed.TypedExternalClient[*v1alpha1.FederationIssuer] {
	return &external{client: c}
}

// external is connected once per reconcile. It keeps the spec as it was
// before Observe late-initialized it, and the issuer Observe saw.
type external struct {
	client   *anthropic.Client
	managed  *v1alpha1.FederationIssuerParameters
	observed *anthropic.FederationIssuer
}

func (e *external) lookup() reconciler.Lookup[anthropic.FederationIssuer] {
	return reconciler.Lookup[anthropic.FederationIssuer]{
		Kind:     "federation issuer",
		Prefix:   anthropic.FederationIssuerIDPrefix,
		Get:      e.client.GetFederationIssuer,
		List:     e.client.ListFederationIssuers,
		ID:       func(i *anthropic.FederationIssuer) string { return i.ID },
		Name:     func(i *anthropic.FederationIssuer) string { return i.Name },
		Archived: (*anthropic.FederationIssuer).Archived,
	}
}

func (e *external) Observe(ctx context.Context, cr *v1alpha1.FederationIssuer) (managed.ExternalObservation, error) {
	i, adopted, err := reconciler.Find(ctx, cr, cr.Spec.ForProvider.Name, e.lookup())
	if err != nil || i == nil {
		return managed.ExternalObservation{}, err
	}
	e.observed = i
	cr.Status.AtProvider = observation(i)
	cr.SetConditions(xpv2.Available())
	obs := managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: true, ResourceLateInitialized: adopted}
	if meta.WasDeleted(cr) {
		return obs, nil
	}
	p := &cr.Spec.ForProvider
	jwksSame, err := sameJWKS(p.JWKS, i.JWKS)
	if err != nil {
		return managed.ExternalObservation{}, err
	}
	drifted := reconciler.Drift(map[string]bool{
		"name":                  p.Name == i.Name,
		"issuerUrl":             p.IssuerURL == i.IssuerURL,
		"jwks":                  jwksSame,
		"checkJti":              reconciler.Same(p.CheckJTI, i.CheckJTI),
		"maxJwtLifetimeSeconds": reconciler.Same(p.MaxJWTLifetimeSeconds, i.MaxJWTLifetimeSeconds),
	})
	obs.ResourceUpToDate = len(drifted) == 0
	obs.Diff = strings.Join(drifted, ", ")
	e.managed = p.DeepCopy()
	filled := false
	if reconciler.LateInitializes(cr) {
		filled = reconciler.Fill(&p.CheckJTI, i.CheckJTI)
		if i.MaxJWTLifetimeSeconds > 0 {
			filled = reconciler.Fill(&p.MaxJWTLifetimeSeconds, i.MaxJWTLifetimeSeconds) || filled
		}
	}
	obs.ResourceLateInitialized = filled || adopted
	return obs, nil
}

func (e *external) Create(ctx context.Context, cr *v1alpha1.FederationIssuer) (managed.ExternalCreation, error) {
	p := cr.Spec.ForProvider
	jwks, err := toJWKS(p.JWKS)
	if err != nil {
		return managed.ExternalCreation{}, err
	}
	cr.SetConditions(xpv2.Creating())
	i, err := e.client.CreateFederationIssuer(ctx, anthropic.FederationIssuerParams{
		Name: &p.Name, IssuerURL: &p.IssuerURL, JWKS: jwks, CheckJTI: p.CheckJTI, MaxJWTLifetimeSeconds: p.MaxJWTLifetimeSeconds,
	})
	if err != nil {
		return managed.ExternalCreation{}, errors.Wrap(err, errCreate)
	}
	meta.SetExternalName(cr, i.ID)
	return managed.ExternalCreation{}, nil
}

// Update sends only the fields that differ from the issuer, out of those the
// user set.
func (e *external) Update(ctx context.Context, cr *v1alpha1.FederationIssuer) (managed.ExternalUpdate, error) {
	p := cr.Spec.ForProvider
	if e.managed != nil {
		p = *e.managed
	}
	change := anthropic.FederationIssuerParams{Name: &p.Name, IssuerURL: &p.IssuerURL, CheckJTI: p.CheckJTI, MaxJWTLifetimeSeconds: p.MaxJWTLifetimeSeconds}
	jwks, err := toJWKS(p.JWKS)
	if err != nil {
		return managed.ExternalUpdate{}, err
	}
	change.JWKS = jwks
	if o := e.observed; o != nil {
		if p.Name == o.Name {
			change.Name = nil
		}
		if p.IssuerURL == o.IssuerURL {
			change.IssuerURL = nil
		}
		if reconciler.Same(p.CheckJTI, o.CheckJTI) {
			change.CheckJTI = nil
		}
		if reconciler.Same(p.MaxJWTLifetimeSeconds, o.MaxJWTLifetimeSeconds) {
			change.MaxJWTLifetimeSeconds = nil
		}
		if same, _ := sameJWKS(p.JWKS, o.JWKS); same {
			change.JWKS = nil
		}
	}
	_, err = e.client.UpdateFederationIssuer(ctx, meta.GetExternalName(cr), change)
	return managed.ExternalUpdate{}, errors.Wrap(err, errUpdate)
}

// Delete archives the issuer. Anthropic refuses while a live federation rule
// uses it; the error says so and the deletion is retried.
func (e *external) Delete(ctx context.Context, cr *v1alpha1.FederationIssuer) (managed.ExternalDelete, error) {
	cr.SetConditions(xpv2.Deleting())
	err := e.client.ArchiveFederationIssuer(ctx, meta.GetExternalName(cr))
	if anthropic.IsNotFound(err) {
		return managed.ExternalDelete{}, nil
	}
	return managed.ExternalDelete{}, errors.Wrap(err, errArchive)
}

func (e *external) Disconnect(context.Context) error { return nil }

// toJWKS converts the spec's JWKS to the client's.
func toJWKS(j *v1alpha1.JWKS) (*anthropic.JWKS, error) {
	if j == nil {
		return nil, nil
	}
	out := &anthropic.JWKS{
		Type:          j.Type,
		DiscoveryBase: ptr.Deref(j.DiscoveryBase, ""),
		URL:           ptr.Deref(j.URL, ""),
		CACertPEM:     ptr.Deref(j.CACertPEM, ""),
	}
	for n, k := range j.Keys {
		var key map[string]any
		if err := json.Unmarshal(k.Raw, &key); err != nil || key == nil {
			return nil, errors.Errorf(errKey, n)
		}
		out.Keys = append(out.Keys, key)
	}
	return out, nil
}

// sameJWKS reports whether the issuer's JWKS matches the spec. An unset JWKS
// is not managed. A CA bundle or key set that Anthropic does not report back
// cannot be compared, so it is only compared when Anthropic reports one.
func sameJWKS(want *v1alpha1.JWKS, got anthropic.JWKS) (bool, error) {
	if want == nil {
		return true, nil
	}
	w, err := toJWKS(want)
	if err != nil {
		return false, err
	}
	switch {
	case w.Type != got.Type, w.DiscoveryBase != got.DiscoveryBase, w.URL != got.URL:
		return false, nil
	case got.CACertPEM != "" && w.CACertPEM != got.CACertPEM:
		return false, nil
	case len(got.Keys) > 0 && !sameJSON(w.Keys, got.Keys):
		return false, nil
	}
	return true, nil
}

// sameJSON compares two values by their JSON form, so that numbers decoded
// differently still compare equal.
func sameJSON(a, b any) bool {
	var na, nb any
	ra, errA := json.Marshal(a)
	rb, errB := json.Marshal(b)
	if errA != nil || errB != nil || json.Unmarshal(ra, &na) != nil || json.Unmarshal(rb, &nb) != nil {
		return false
	}
	return reflect.DeepEqual(na, nb)
}

func observation(i *anthropic.FederationIssuer) v1alpha1.FederationIssuerObservation {
	return v1alpha1.FederationIssuerObservation{
		ID:                    i.ID,
		Name:                  i.Name,
		IssuerURL:             i.IssuerURL,
		JWKSType:              i.JWKS.Type,
		CheckJTI:              ptr.To(i.CheckJTI),
		MaxJWTLifetimeSeconds: ptr.To(i.MaxJWTLifetimeSeconds),
		CreatedAt:             timeOf(i.CreatedAt),
		ArchivedAt:            timeOf(i.ArchivedAt),
	}
}

func timeOf(t time.Time) *metav1.Time {
	if t.IsZero() {
		return nil
	}
	return &metav1.Time{Time: t}
}
