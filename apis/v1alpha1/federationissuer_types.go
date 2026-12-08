// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	resource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// interface checks to ensure our types conform to the crossplane-runtime interfaces
var (
	_ resource.ModernManaged = &FederationIssuer{}
	_ resource.ManagedList   = &FederationIssuerList{}
)

// JWKS says how Anthropic obtains the signing keys of an issuer.
// +kubebuilder:validation:XValidation:rule="self.type != 'discovery' || (!has(self.url) && !has(self.keys))",message="a discovery JWKS takes only discoveryBase and caCertPem"
// +kubebuilder:validation:XValidation:rule="self.type != 'explicit_url' || (has(self.url) && !has(self.discoveryBase) && !has(self.keys))",message="an explicit_url JWKS needs url, and takes only url and caCertPem"
// +kubebuilder:validation:XValidation:rule="self.type != 'inline' || (has(self.keys) && !has(self.url) && !has(self.discoveryBase) && !has(self.caCertPem))",message="an inline JWKS needs keys, and takes only keys"
type JWKS struct {
	// Type of the key source: discovery resolves the keys through the
	// issuer's OIDC discovery document, explicit_url fetches them from url,
	// and inline takes them from keys without any network fetch.
	// +kubebuilder:validation:Enum=discovery;explicit_url;inline
	Type string `json:"type"`

	// DiscoveryBase is the base URL of the discovery document when it
	// differs from the issuer URL. Only for discovery.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	DiscoveryBase *string `json:"discoveryBase,omitempty"`

	// URL of the JWKS endpoint. Only for explicit_url, which requires it.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	URL *string `json:"url,omitempty"`

	// CACertPEM is a custom CA bundle (PEM) to verify the TLS certificate of
	// the key fetch. Only for discovery and explicit_url.
	// +kubebuilder:validation:MaxLength=8192
	// +optional
	CACertPEM *string `json:"caCertPem,omitempty"`

	// Keys are the public JWK objects of an inline JWKS, which requires them.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=100
	// +optional
	Keys []runtime.RawExtension `json:"keys,omitempty"`
}

// FederationIssuerParameters are the configurable fields of a
// FederationIssuer. An optional field left unset is not managed: the provider
// fills in checkJti and maxJwtLifetimeSeconds from Anthropic (late
// initialization) when the management policies include LateInitialize.
type FederationIssuerParameters struct {
	// Name of the issuer: lowercase letters, digits and hyphens, unique
	// within the organization.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^[a-z0-9-]+$`
	Name string `json:"name"`

	// IssuerURL is the exact iss claim of the tokens this issuer signs.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	IssuerURL string `json:"issuerUrl"`

	// JWKS says how Anthropic obtains the issuer's signing keys. Anthropic
	// defaults to OIDC discovery from the issuer URL. Not late-initialized.
	// +optional
	JWKS *JWKS `json:"jwks,omitempty"`

	// CheckJTI makes the token exchange accept each assertion that carries a
	// jti claim only once. Anthropic defaults it to true.
	// +optional
	CheckJTI *bool `json:"checkJti,omitempty"`

	// MaxJWTLifetimeSeconds is the longest exp-iat spread of an assertion
	// that Anthropic accepts from this issuer. Anthropic defaults it to 3600.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=176400
	// +optional
	MaxJWTLifetimeSeconds *int64 `json:"maxJwtLifetimeSeconds,omitempty"`
}

// FederationIssuerObservation is the observed state of a FederationIssuer.
type FederationIssuerObservation struct {
	// ID of the issuer (fdis_...).
	ID string `json:"id,omitempty"`

	// Name of the issuer.
	Name string `json:"name,omitempty"`

	// IssuerURL of the issuer.
	IssuerURL string `json:"issuerUrl,omitempty"`

	// JWKSType is how Anthropic obtains the issuer's signing keys.
	JWKSType string `json:"jwksType,omitempty"`

	// CheckJTI of the issuer.
	CheckJTI *bool `json:"checkJti,omitempty"`

	// MaxJWTLifetimeSeconds of the issuer.
	MaxJWTLifetimeSeconds *int64 `json:"maxJwtLifetimeSeconds,omitempty"`

	// CreatedAt is when the issuer was created.
	CreatedAt *metav1.Time `json:"createdAt,omitempty"`

	// ArchivedAt is when the issuer was archived.
	ArchivedAt *metav1.Time `json:"archivedAt,omitempty"`
}

// A FederationIssuerSpec defines the desired state of a FederationIssuer.
type FederationIssuerSpec struct {
	xpv2.ManagedResourceSpec `json:",inline"`
	ForProvider              FederationIssuerParameters `json:"forProvider"`
}

// A FederationIssuerStatus represents the observed state of a FederationIssuer.
type FederationIssuerStatus struct {
	xpv2.ManagedResourceStatus `json:",inline"`
	AtProvider                 FederationIssuerObservation `json:"atProvider,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:printcolumn:name="READY",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="SYNCED",type="string",JSONPath=".status.conditions[?(@.type=='Synced')].status"
// +kubebuilder:printcolumn:name="NAME",type="string",JSONPath=".spec.forProvider.name"
// +kubebuilder:printcolumn:name="EXTERNAL-NAME",type="string",JSONPath=".metadata.annotations.crossplane\\.io/external-name"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories={crossplane,managed,anthropic}

// A FederationIssuer is an OIDC issuer that an Anthropic organization trusts
// for Workload Identity Federation. Its external name is the issuer ID
// (fdis_...). A FederationIssuer without one adopts the organization's live
// issuer named spec.forProvider.name, if there is one. Deleting it archives
// the issuer, which Anthropic refuses while a live federation rule uses it.
type FederationIssuer struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   FederationIssuerSpec   `json:"spec"`
	Status FederationIssuerStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// FederationIssuerList contains a list of FederationIssuer.
type FederationIssuerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []FederationIssuer `json:"items"`
}
