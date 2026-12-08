// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	resource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// interface checks to ensure our types conform to the crossplane-runtime interfaces
var (
	_ resource.ProviderConfig           = &ClusterProviderConfig{}
	_ resource.TypedProviderConfigUsage = &ProviderConfigUsage{}
	_ resource.ProviderConfigUsageList  = &ProviderConfigUsageList{}
)

// A ProviderConfigStatus defines the status of a ClusterProviderConfig.
type ProviderConfigStatus struct {
	xpv2.ProviderConfigStatus `json:",inline"`
}

// A CredentialsSecretRef names the Secret that holds the federation settings
// of a ClusterProviderConfig.
type CredentialsSecretRef struct {
	// Name of the Secret.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Namespace of the Secret.
	// +kubebuilder:validation:MinLength=1
	Namespace string `json:"namespace"`

	// Key of the Secret that holds the settings as one JSON object. Leave it
	// out to read each setting from its own key of the Secret instead.
	// +kubebuilder:validation:MinLength=1
	// +optional
	Key *string `json:"key,omitempty"`
}

// ProviderCredentials locate the Workload Identity Federation settings of a
// ClusterProviderConfig. They are not a secret: the provider never holds an
// Anthropic credential at rest. It exchanges its own pod's projected service
// account token for a short-lived org:admin OAuth token.
type ProviderCredentials struct {
	// Source of the federation settings. Only Secret is supported. The Secret
	// holds organizationId, federationRuleId and the optional
	// serviceAccountId and workspaceId, either as one JSON object under
	// secretRef.key or each under its own key. The identity token path and
	// the API base URL are not settings: they are fixed by the provider's
	// command-line flags.
	// +kubebuilder:validation:Enum=Secret
	Source xpv2.CredentialsSource `json:"source"`

	// SecretRef names the Secret that holds the federation settings.
	SecretRef CredentialsSecretRef `json:"secretRef"`
}

// A ClusterProviderConfigSpec defines the desired state of a ClusterProviderConfig.
type ClusterProviderConfigSpec struct {
	// AllowedNamespaces lists the namespaces whose managed resources may use
	// this ClusterProviderConfig. The provider refuses a managed resource in
	// any other namespace before it calls Anthropic. Whoever can create these
	// managed resources acts as an Anthropic organization admin, so list only
	// namespaces whose writers you trust with that.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=63
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +listType=set
	AllowedNamespaces []string `json:"allowedNamespaces"`

	// Credentials locate the Workload Identity Federation settings.
	Credentials ProviderCredentials `json:"credentials"`
}

// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:printcolumn:name="CONFIG-NAME",type="string",JSONPath=".providerConfigRef.name"
// +kubebuilder:printcolumn:name="RESOURCE-KIND",type="string",JSONPath=".resourceRef.kind"
// +kubebuilder:printcolumn:name="RESOURCE-NAME",type="string",JSONPath=".resourceRef.name"
// +kubebuilder:resource:scope=Namespaced,categories={crossplane,provider,anthropic}

// A ProviderConfigUsage indicates that a resource is using a
// ClusterProviderConfig. There is deliberately no cluster scoped usage type:
// usages always live in the namespace of the managed resource that created
// them, and record which kind of config they refer to.
type ProviderConfigUsage struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	xpv2.TypedProviderConfigUsage `json:",inline"`
}

// +kubebuilder:object:root=true

// ProviderConfigUsageList contains a list of ProviderConfigUsage
type ProviderConfigUsageList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ProviderConfigUsage `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:printcolumn:name="SECRET-NAME",type="string",JSONPath=".spec.credentials.secretRef.name",priority=1
// +kubebuilder:resource:scope=Cluster,categories={crossplane,provider,anthropic}

// A ClusterProviderConfig configures how the Anthropic provider reaches one
// Anthropic organization through Workload Identity Federation. It is the only
// provider config kind: there is no namespaced ProviderConfig, because the
// identity the provider federates with is its own pod's, and a namespace
// owner must not be able to borrow it. Managed resources may use it only from
// the namespaces in spec.allowedNamespaces.
type ClusterProviderConfig struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ClusterProviderConfigSpec `json:"spec"`
	Status ProviderConfigStatus      `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ClusterProviderConfigList contains a list of ClusterProviderConfig.
type ClusterProviderConfigList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ClusterProviderConfig `json:"items"`
}
