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
	_ resource.ModernManaged = &FederationRule{}
	_ resource.ManagedList   = &FederationRuleList{}
)

// Connection details a FederationRule publishes: what a workload needs to
// exchange its identity token under the rule.
const (
	ConnectionKeyFederationRuleID = "FEDERATION_RULE_ID"
	ConnectionKeyOrganizationID   = "ORGANIZATION_ID"
	ConnectionKeyServiceAccountID = "SERVICE_ACCOUNT_ID"
	ConnectionKeyWorkspaceID      = "WORKSPACE_ID"
)

// FederationRuleMatch holds the conditions a verified identity token must
// meet for the rule to apply. Every populated matcher must pass, and at least
// one of subjectPrefix, claims and condition is required: audience alone
// would accept every token of the issuer.
// +kubebuilder:validation:XValidation:rule="has(self.subjectPrefix) || has(self.claims) || has(self.condition)",message="set at least one of subjectPrefix, claims and condition"
type FederationRuleMatch struct {
	// SubjectPrefix matches the token's sub claim exactly, or as a prefix
	// when it ends with *. A lone * is rejected.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	// +kubebuilder:validation:XValidation:rule="self != '*'",message="subjectPrefix cannot be a lone *"
	// +optional
	SubjectPrefix *string `json:"subjectPrefix,omitempty"`

	// Audience must be one of the token's aud values. Anthropic expects its
	// own audience for the issuer when it is unset.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Audience *string `json:"audience,omitempty"`

	// Claims are exact string values that top-level claims of the token must
	// have.
	// +kubebuilder:validation:MinProperties=1
	// +kubebuilder:validation:MaxProperties=64
	// +optional
	Claims map[string]string `json:"claims,omitempty"`

	// Condition is a CEL expression over the token's claims that must
	// evaluate to true.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=4096
	// +optional
	Condition *string `json:"condition,omitempty"`
}

// FederationRuleTarget is the service account that tokens minted under the
// rule act as.
// +kubebuilder:validation:XValidation:rule="has(self.serviceAccountId) || has(self.serviceAccountIdRef) || has(self.serviceAccountIdSelector)",message="set serviceAccountId, serviceAccountIdRef or serviceAccountIdSelector"
type FederationRuleTarget struct {
	// ServiceAccountID of the target service account (svac_...).
	// +crossplane:generate:reference:type=ServiceAccount
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^svac_`
	// +optional
	ServiceAccountID *string `json:"serviceAccountId,omitempty"`

	// ServiceAccountIDRef references a ServiceAccount to fill serviceAccountId with.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!has(self.__namespace__)",message="references and selectors stay in the resource's own namespace: leave namespace unset"
	ServiceAccountIDRef *xpv2.NamespacedReference `json:"serviceAccountIdRef,omitempty"`

	// ServiceAccountIDSelector selects a ServiceAccount to fill serviceAccountId with.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!has(self.__namespace__)",message="references and selectors stay in the resource's own namespace: leave namespace unset"
	ServiceAccountIDSelector *xpv2.NamespacedSelector `json:"serviceAccountIdSelector,omitempty"`
}

// FederationRuleParameters are the configurable fields of a FederationRule.
// An optional field left unset is not managed: the provider fills in
// description and tokenLifetimeSeconds from Anthropic (late initialization)
// when the management policies include LateInitialize.
// +kubebuilder:validation:XValidation:rule="has(self.issuerId) || has(self.issuerIdRef) || has(self.issuerIdSelector)",message="set spec.forProvider.issuerId, issuerIdRef or issuerIdSelector"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.issuerId) || (has(self.issuerId) && self.issuerId == oldSelf.issuerId)",message="spec.forProvider.issuerId is immutable once set: Anthropic cannot move a rule to another issuer"
// +kubebuilder:validation:XValidation:rule="(has(self.appliesToAllWorkspaces) && self.appliesToAllWorkspaces) != (has(self.workspaceId) || has(self.workspaceIdRef) || has(self.workspaceIdSelector))",message="set exactly one of spec.forProvider.workspaceId (or workspaceIdRef or workspaceIdSelector) and spec.forProvider.appliesToAllWorkspaces: true"
type FederationRuleParameters struct {
	// Name of the rule: lowercase letters, digits and hyphens, unique within
	// the organization.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^[a-z0-9-]+$`
	Name string `json:"name"`

	// Description of the rule.
	// +kubebuilder:validation:MaxLength=2000
	// +optional
	Description *string `json:"description,omitempty"`

	// IssuerID of the federation issuer whose tokens the rule accepts
	// (fdis_...). Immutable once set.
	// +crossplane:generate:reference:type=FederationIssuer
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^fdis_`
	// +optional
	IssuerID *string `json:"issuerId,omitempty"`

	// IssuerIDRef references a FederationIssuer to fill issuerId with.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!has(self.__namespace__)",message="references and selectors stay in the resource's own namespace: leave namespace unset"
	IssuerIDRef *xpv2.NamespacedReference `json:"issuerIdRef,omitempty"`

	// IssuerIDSelector selects a FederationIssuer to fill issuerId with.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!has(self.__namespace__)",message="references and selectors stay in the resource's own namespace: leave namespace unset"
	IssuerIDSelector *xpv2.NamespacedSelector `json:"issuerIdSelector,omitempty"`

	// Match holds the conditions a token must meet for the rule to apply.
	Match FederationRuleMatch `json:"match"`

	// Target is the service account the minted tokens act as. It must be a
	// member of the rule's workspace.
	Target FederationRuleTarget `json:"target"`

	// WorkspaceID is the one workspace (wrkspc_...) the rule mints tokens
	// for. The provider makes it the rule's only enabled workspace. Exactly
	// one of this (or workspaceIdRef or workspaceIdSelector) and
	// appliesToAllWorkspaces: true is required.
	// +crossplane:generate:reference:type=Workspace
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^wrkspc_`
	// +optional
	WorkspaceID *string `json:"workspaceId,omitempty"`

	// WorkspaceIDRef references a Workspace to fill workspaceId with.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!has(self.__namespace__)",message="references and selectors stay in the resource's own namespace: leave namespace unset"
	WorkspaceIDRef *xpv2.NamespacedReference `json:"workspaceIdRef,omitempty"`

	// WorkspaceIDSelector selects a Workspace to fill workspaceId with.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!has(self.__namespace__)",message="references and selectors stay in the resource's own namespace: leave namespace unset"
	WorkspaceIDSelector *xpv2.NamespacedSelector `json:"workspaceIdSelector,omitempty"`

	// AppliesToAllWorkspaces enables the rule in every workspace of the
	// organization, including later ones. A workload then has to name the
	// workspace in its token exchange.
	// +optional
	AppliesToAllWorkspaces *bool `json:"appliesToAllWorkspaces,omitempty"`

	// OAuthScope of the minted tokens. Anthropic lets a federated caller
	// manage only rules with these two scopes; rules with other scopes,
	// such as the org:admin rule this provider itself uses, are made in the
	// Claude Console.
	// +kubebuilder:validation:Enum="workspace:developer";"workspace:inference"
	OAuthScope string `json:"oauthScope"`

	// TokenLifetimeSeconds of the minted tokens. Anthropic defaults it to 3600.
	// +kubebuilder:validation:Minimum=60
	// +kubebuilder:validation:Maximum=86400
	// +optional
	TokenLifetimeSeconds *int64 `json:"tokenLifetimeSeconds,omitempty"`
}

// FederationRuleObservation is the observed state of a FederationRule.
type FederationRuleObservation struct {
	// ID of the rule (fdrl_...).
	ID string `json:"id,omitempty"`

	// Name of the rule.
	Name string `json:"name,omitempty"`

	// Description of the rule.
	Description string `json:"description,omitempty"`

	// IssuerID of the rule.
	IssuerID string `json:"issuerId,omitempty"`

	// ServiceAccountID the rule's tokens act as.
	ServiceAccountID string `json:"serviceAccountId,omitempty"`

	// Match is what the rule matches, in the form of spec.forProvider.match.
	// Copy it into the spec to manage an adopted rule without changing it.
	Match *FederationRuleMatch `json:"match,omitempty"`

	// OAuthScope of the rule.
	OAuthScope string `json:"oauthScope,omitempty"`

	// TokenLifetimeSeconds of the rule.
	TokenLifetimeSeconds int64 `json:"tokenLifetimeSeconds,omitempty"`

	// AppliesToAllWorkspaces is true when the rule is enabled in every workspace.
	AppliesToAllWorkspaces bool `json:"appliesToAllWorkspaces,omitempty"`

	// WorkspaceIDs the rule is enabled in, including a legacy single
	// workspace binding.
	WorkspaceIDs []string `json:"workspaceIds,omitempty"`

	// CreatedAt is when the rule was created.
	CreatedAt *metav1.Time `json:"createdAt,omitempty"`

	// ArchivedAt is when the rule was archived.
	ArchivedAt *metav1.Time `json:"archivedAt,omitempty"`
}

// A FederationRuleSpec defines the desired state of a FederationRule.
type FederationRuleSpec struct {
	xpv2.ManagedResourceSpec `json:",inline"`
	ForProvider              FederationRuleParameters `json:"forProvider"`
}

// A FederationRuleStatus represents the observed state of a FederationRule.
type FederationRuleStatus struct {
	xpv2.ManagedResourceStatus `json:",inline"`
	AtProvider                 FederationRuleObservation `json:"atProvider,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:printcolumn:name="READY",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="SYNCED",type="string",JSONPath=".status.conditions[?(@.type=='Synced')].status"
// +kubebuilder:printcolumn:name="NAME",type="string",JSONPath=".spec.forProvider.name"
// +kubebuilder:printcolumn:name="SCOPE",type="string",JSONPath=".spec.forProvider.oauthScope"
// +kubebuilder:printcolumn:name="EXTERNAL-NAME",type="string",JSONPath=".metadata.annotations.crossplane\\.io/external-name"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories={crossplane,managed,anthropic}

// A FederationRule lets identity tokens of a FederationIssuer that meet its
// match conditions mint Anthropic OAuth tokens that act as its target
// ServiceAccount. Its external name is the rule ID (fdrl_...). A
// FederationRule without one adopts the organization's live rule named
// spec.forProvider.name, if there is one. Its connection secret holds
// FEDERATION_RULE_ID, ORGANIZATION_ID, SERVICE_ACCOUNT_ID and WORKSPACE_ID
// (empty when the rule applies to all workspaces): what a workload needs for
// its own token exchange. Deleting it archives the rule.
type FederationRule struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   FederationRuleSpec   `json:"spec"`
	Status FederationRuleStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// FederationRuleList contains a list of FederationRule.
type FederationRuleList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []FederationRule `json:"items"`
}
