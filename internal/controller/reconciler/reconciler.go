// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package reconciler holds what every Healthchecks managed resource
// controller shares: resolving the ProviderConfig to a Healthchecks client,
// and wiring a crossplane-runtime managed reconciler with safe-start support.
package reconciler

import (
	"context"

	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/ratelimiter"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apisv1alpha1 "github.com/devantler-tech/provider-healthchecks/apis/v1alpha1"
	"github.com/devantler-tech/provider-healthchecks/internal/clients/healthchecks"
)

const (
	errTrackPCUsage     = "cannot track ProviderConfig usage"
	errGetPC            = "cannot get ProviderConfig"
	errGetCPC           = "cannot get ClusterProviderConfig"
	errGetCreds         = "cannot get credentials"
	errParseCreds       = "cannot parse credentials"
	errNewClient        = "cannot create Healthchecks client"
	errNamespacedSource = "a ProviderConfig must read its credentials from a Secret (spec.credentials.source: Secret with a secretRef); use a ClusterProviderConfig for other sources"
	// errNamespacedBaseURL does not repeat the base URL, which is part of
	// the credentials.
	errNamespacedBaseURL = "a ProviderConfig may only use the hosted Healthchecks: leave baseURL out of its credentials, and use a ClusterProviderConfig for a self-hosted Healthchecks"
)

// A Tracker records that a managed resource uses its ProviderConfig.
type Tracker interface {
	Track(ctx context.Context, mg resource.ModernManaged) error
}

// NewClient returns a Healthchecks client for the ProviderConfig or
// ClusterProviderConfig that mg references, after recording the usage.
func NewClient(ctx context.Context, kube client.Client, usage Tracker, mg resource.ModernManaged, opts ...healthchecks.Option) (*healthchecks.Client, error) {
	if err := usage.Track(ctx, mg); err != nil {
		return nil, errors.Wrap(err, errTrackPCUsage)
	}
	cd, err := credentialsOf(ctx, kube, mg)
	if err != nil {
		return nil, err
	}
	data, err := resource.CommonCredentialExtractor(ctx, cd.Source, kube, cd.CommonCredentialSelectors)
	if err != nil {
		return nil, errors.Wrap(err, errGetCreds)
	}
	creds, err := healthchecks.ParseCredentials(data)
	if err != nil {
		return nil, errors.Wrap(err, errParseCreds)
	}
	// A namespaced ProviderConfig talks only to the hosted service. Another
	// base URL would let whoever can write a Secret in that namespace make
	// the provider send requests to any address it can reach and report part
	// of the answer back.
	if mg.GetProviderConfigReference().Kind == apisv1alpha1.ProviderConfigKind && creds.BaseURL != healthchecks.DefaultBaseURL {
		return nil, errors.New(errNamespacedBaseURL)
	}
	c, err := healthchecks.New(creds, opts...)
	return c, errors.Wrap(err, errNewClient)
}

// credentialsOf returns the credentials source of the ProviderConfig or
// ClusterProviderConfig that mg references.
func credentialsOf(ctx context.Context, kube client.Client, mg resource.ModernManaged) (apisv1alpha1.ProviderCredentials, error) {
	ref := mg.GetProviderConfigReference()
	if ref == nil {
		return apisv1alpha1.ProviderCredentials{}, errors.New("no providerConfigRef is set")
	}
	switch ref.Kind {
	case apisv1alpha1.ProviderConfigKind:
		pc := &apisv1alpha1.ProviderConfig{}
		if err := kube.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: mg.GetNamespace()}, pc); err != nil {
			return apisv1alpha1.ProviderCredentials{}, errors.Wrap(err, errGetPC)
		}
		// A namespaced ProviderConfig may only read a Secret in its own
		// namespace, so that it cannot reach credentials of another
		// namespace or the provider pod's environment and filesystem.
		cd := pc.Spec.Credentials
		if cd.Source != xpv2.CredentialsSourceSecret || cd.SecretRef == nil {
			return apisv1alpha1.ProviderCredentials{}, errors.New(errNamespacedSource)
		}
		secretRef := *cd.SecretRef
		secretRef.Namespace = pc.GetNamespace()
		cd.SecretRef = &secretRef
		return cd, nil
	case apisv1alpha1.ClusterProviderConfigKind:
		cpc := &apisv1alpha1.ClusterProviderConfig{}
		if err := kube.Get(ctx, types.NamespacedName{Name: ref.Name}, cpc); err != nil {
			return apisv1alpha1.ProviderCredentials{}, errors.Wrap(err, errGetCPC)
		}
		return cpc.Spec.Credentials, nil
	default:
		return apisv1alpha1.ProviderCredentials{}, errors.Errorf("unsupported provider config kind: %s", ref.Kind)
	}
}

// A Connector produces the external client of one managed resource kind.
type Connector[T resource.ModernManaged] struct {
	Kube  client.Client
	Usage Tracker
	// External builds the kind's external client from a Healthchecks client.
	External func(c *healthchecks.Client, kube client.Client) managed.TypedExternalClient[T]
}

// Connect resolves the managed resource's ProviderConfig to a Healthchecks client.
func (c *Connector[T]) Connect(ctx context.Context, mg T) (managed.TypedExternalClient[T], error) {
	uc, err := NewClient(ctx, c.Kube, c.Usage, mg)
	if err != nil {
		return nil, err
	}
	return c.External(uc, c.Kube), nil
}

// A Kind describes one managed resource kind to reconcile.
type Kind struct {
	GroupKind string
	GVK       schema.GroupVersionKind
	Object    client.Object
	List      resource.ManagedList
	// Options are added to the managed reconciler's defaults; they must
	// include the kind's external connector.
	Options []managed.ReconcilerOption
}

// SetupGated adds a controller for the kind once its CRD is established.
func SetupGated(mgr ctrl.Manager, o controller.Options, k Kind) error {
	o.Gate.Register(func() {
		if err := Setup(mgr, o, k); err != nil {
			panic(errors.Wrapf(err, "cannot setup %s controller", k.GroupKind))
		}
	}, k.GVK)
	return nil
}

// Setup adds a controller that reconciles the kind's managed resources.
func Setup(mgr ctrl.Manager, o controller.Options, k Kind) error {
	name := managed.ControllerName(k.GroupKind)

	opts := []managed.ReconcilerOption{
		managed.WithLogger(o.Logger.WithValues("controller", name)),
		managed.WithPollInterval(o.PollInterval),
		// A check UUID is assigned by Healthchecks or chosen by the user to
		// adopt a check, never derived from the resource name, so the default
		// name-as-external-name initializer is replaced with none.
		managed.WithInitializers(),
		managed.WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name))), //nolint:staticcheck // Crossplane still uses the old events API, see https://github.com/crossplane/crossplane/issues/7152
	}
	opts = append(opts, k.Options...)

	if o.Features.Enabled(feature.EnableBetaManagementPolicies) {
		opts = append(opts, managed.WithManagementPolicies())
	}
	if o.Features.Enabled(feature.EnableAlphaChangeLogs) {
		opts = append(opts, managed.WithChangeLogger(o.ChangeLogOptions.ChangeLogger))
	}
	if o.MetricOptions != nil {
		opts = append(opts, managed.WithMetricRecorder(o.MetricOptions.MRMetrics))
	}
	if o.MetricOptions != nil && o.MetricOptions.MRStateMetrics != nil {
		stateMetricsRecorder := statemetrics.NewMRStateRecorder(
			mgr.GetClient(), o.Logger, o.MetricOptions.MRStateMetrics, k.List, o.MetricOptions.PollStateMetricInterval,
		)
		if err := mgr.Add(stateMetricsRecorder); err != nil {
			return errors.Wrapf(err, "cannot register MR state metrics recorder for %s", k.GroupKind)
		}
	}

	r := managed.NewReconciler(mgr, resource.ManagedKind(k.GVK), opts...)

	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		WithOptions(o.ForControllerRuntime()).
		WithEventFilter(resource.DesiredStateChanged()).
		For(k.Object).
		Complete(ratelimiter.NewReconciler(name, r, o.GlobalRateLimiter))
}

// NewUsageTracker returns the ProviderConfigUsage tracker of this provider.
func NewUsageTracker(kube client.Client) *resource.ProviderConfigUsageTracker {
	return resource.NewProviderConfigUsageTracker(kube, &apisv1alpha1.ProviderConfigUsage{})
}
