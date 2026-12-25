// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package reconciler holds what every Anthropic managed resource controller
// shares: resolving the ClusterProviderConfig to an Anthropic client behind
// its namespace allow-list, adopting objects by name, and wiring a
// crossplane-runtime managed reconciler with safe-start support.
package reconciler

import (
	"context"
	"slices"

	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/ratelimiter"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apisv1alpha1 "github.com/devantler-tech/provider-anthropic/apis/v1alpha1"
	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic"
)

const (
	errCopy             = "cannot copy the managed resource"
	errNoProviderConfig = "no providerConfigRef is set"
	errNotCluster       = "providerConfigRef.kind must be ClusterProviderConfig: this provider has no namespaced ProviderConfig, because its Anthropic identity is the provider pod's own and must not be usable by every namespace"
	errGetCPC           = "cannot get ClusterProviderConfig"
	errNotAllowed       = "namespace %q is not in spec.allowedNamespaces of ClusterProviderConfig %q: managed resources here would act as an Anthropic organization admin"
	errTrackPCUsage     = "cannot track ClusterProviderConfig usage"
	errNotSecret        = "the ClusterProviderConfig's spec.credentials.source must be Secret"
	errGetSecret        = "cannot get the federation settings Secret of the ClusterProviderConfig"
	errParseFederation  = "cannot parse the federation settings of the ClusterProviderConfig"
)

// A Tracker records that a managed resource uses its ClusterProviderConfig.
type Tracker interface {
	Track(ctx context.Context, mg resource.ModernManaged) error
}

// NewClient returns the Anthropic client of the ClusterProviderConfig that mg
// references. Whoever can create these managed resources acts as an
// Anthropic organization admin, so it refuses, before any call to Anthropic
// and before recording any usage, a managed resource whose namespace the
// ClusterProviderConfig does not allow.
func NewClient(ctx context.Context, kube client.Client, usage Tracker, pool *anthropic.Pool, mg resource.ModernManaged) (*anthropic.Client, error) {
	ref := mg.GetProviderConfigReference()
	if ref == nil {
		return nil, errors.New(errNoProviderConfig)
	}
	if ref.Kind != apisv1alpha1.ClusterProviderConfigKind {
		return nil, errors.New(errNotCluster)
	}
	cpc := &apisv1alpha1.ClusterProviderConfig{}
	if err := kube.Get(ctx, types.NamespacedName{Name: ref.Name}, cpc); err != nil {
		return nil, errors.Wrap(err, errGetCPC)
	}
	if !slices.Contains(cpc.Spec.AllowedNamespaces, mg.GetNamespace()) {
		return nil, errors.Errorf(errNotAllowed, mg.GetNamespace(), cpc.GetName())
	}
	if err := usage.Track(ctx, mg); err != nil {
		return nil, errors.Wrap(err, errTrackPCUsage)
	}
	cd := cpc.Spec.Credentials
	if cd.Source != xpv2.CredentialsSourceSecret {
		return nil, errors.New(errNotSecret)
	}
	s := &corev1.Secret{}
	if err := kube.Get(ctx, types.NamespacedName{Namespace: cd.SecretRef.Namespace, Name: cd.SecretRef.Name}, s); err != nil {
		return nil, errors.Wrap(err, errGetSecret)
	}
	fed, err := anthropic.ParseFederation(s.Data, ptr.Deref(cd.SecretRef.Key, ""))
	if err != nil {
		return nil, errors.Wrap(err, errParseFederation)
	}
	return pool.Client(cpc.GetName(), fed), nil
}

// A Connector produces the external client of one managed resource kind.
type Connector[T resource.ModernManaged] struct {
	Kube  client.Client
	Usage Tracker
	Pool  *anthropic.Pool
	// External builds the kind's external client from an Anthropic client.
	External func(c *anthropic.Client) managed.TypedExternalClient[T]
}

// Connect resolves the managed resource's ClusterProviderConfig to an
// Anthropic client.
func (c *Connector[T]) Connect(ctx context.Context, mg T) (managed.TypedExternalClient[T], error) {
	ac, err := NewClient(ctx, c.Kube, c.Usage, c.Pool, mg)
	if err != nil {
		return nil, err
	}
	return c.External(ac), nil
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
	if o.MetricOptions != nil && o.MetricOptions.MRStateMetrics != nil {
		stateMetricsRecorder := statemetrics.NewMRStateRecorder(
			mgr.GetClient(), o.Logger, o.MetricOptions.MRStateMetrics, k.List, o.MetricOptions.PollStateMetricInterval,
		)
		if err := mgr.Add(stateMetricsRecorder); err != nil {
			return errors.Wrapf(err, "cannot register MR state metrics recorder for %s", k.GroupKind)
		}
	}

	name := managed.ControllerName(k.GroupKind)
	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		WithOptions(o.ForControllerRuntime()).
		WithEventFilter(resource.DesiredStateChanged()).
		For(k.Object).
		Complete(ratelimiter.NewReconciler(name, newReconciler(mgr, o, k), o.GlobalRateLimiter))
}

// newReconciler returns the managed reconciler that Setup uses for the kind.
func newReconciler(mgr ctrl.Manager, o controller.Options, k Kind) *managed.Reconciler {
	name := managed.ControllerName(k.GroupKind)

	opts := []managed.ReconcilerOption{
		managed.WithLogger(o.Logger.WithValues("controller", name)),
		managed.WithPollInterval(o.PollInterval),
		// An Anthropic ID is assigned by Anthropic, or found by name
		// (adoption), never derived from the resource name, so the
		// default name-as-external-name initializer is replaced with none.
		managed.WithInitializers(),
		managed.WithFinalizer(newFinalizer(mgr.GetClient())),
		// A create whose answer was lost is safe to retry: Observe then
		// adopts the object by its name instead of creating another.
		managed.WithDeterministicExternalName(true),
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

	return managed.NewReconciler(mgr, resource.ManagedKind(k.GVK), opts...)
}

// newFinalizer returns the finalizer of managed resources. Unlike the default
// one, it keeps the status that Observe set.
func newFinalizer(kube client.Client) resource.Finalizer {
	return finalizer{resource.NewAPIFinalizer(kube, managed.FinalizerName)}
}

// finalizer adds the finalizer to a copy of the managed resource. The API
// server's answer to an update holds the stored status, which would replace the
// one that Observe just set and that is not stored yet. An existing resource could
// then show no Ready condition until the next poll.
type finalizer struct{ resource.Finalizer }

func (f finalizer) AddFinalizer(ctx context.Context, obj resource.Object) error {
	updated, ok := obj.DeepCopyObject().(resource.Object)
	if !ok {
		return errors.New(errCopy)
	}
	if err := f.Finalizer.AddFinalizer(ctx, updated); err != nil {
		return err
	}
	obj.SetFinalizers(updated.GetFinalizers())
	obj.SetResourceVersion(updated.GetResourceVersion())
	return nil
}

// NewUsageTracker returns the ProviderConfigUsage tracker of this provider.
func NewUsageTracker(kube client.Client) *resource.ProviderConfigUsageTracker {
	return resource.NewProviderConfigUsageTracker(kube, &apisv1alpha1.ProviderConfigUsage{})
}
