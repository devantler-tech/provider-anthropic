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
	_ resource.ModernManaged = &ServiceAccount{}
	_ resource.ManagedList   = &ServiceAccountList{}
)

// ServiceAccountParameters are the configurable fields of a ServiceAccount.
// An optional field left unset is not managed: the provider fills it in from
// Anthropic (late initialization) when the management policies include
// LateInitialize, except the workspace memberships.
type ServiceAccountParameters struct {
	// Name of the service account: lowercase letters, digits and hyphens,
	// unique within the organization. Anthropic cannot rename a service
	// account, so the name is immutable.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^[a-z0-9-]+$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec.forProvider.name is immutable: Anthropic cannot rename a service account"
	Name string `json:"name"`

	// Description of the service account.
	// +kubebuilder:validation:MaxLength=2000
	// +optional
	Description *string `json:"description,omitempty"`

	// OrganizationRole of the service account. The provider can only set
	// developer: Anthropic accepts admin only from an interactive credential
	// (a user OAuth token or a Console session), never from the federated
	// token the provider uses. An admin service account made in the Console
	// can still be adopted and managed, as long as its role stays admin,
	// except the one the provider signs in with, which it refuses to manage.
	// +kubebuilder:validation:Enum=developer;admin
	// +optional
	OrganizationRole *string `json:"organizationRole,omitempty"`

	// WorkspaceIDs are the workspaces (wrkspc_...) the service account is an
	// explicit member of. When it lists at least one workspace, directly or
	// through workspaceIdRefs or workspaceIdSelector, the provider makes the
	// explicit memberships exactly this set: it adds the missing ones and
	// removes the others. Unset or empty, memberships are not managed: an
	// empty list removes none. The implicit membership in the organization's
	// default workspace is never removed. It has the role workspace_user: list
	// the default workspace and set workspaceRole to give the account another
	// role there. Emptying the list afterwards leaves that role in place.
	// +crossplane:generate:reference:type=Workspace
	// +crossplane:generate:reference:refFieldName=WorkspaceIDRefs
	// +crossplane:generate:reference:selectorFieldName=WorkspaceIDSelector
	// +kubebuilder:validation:MaxItems=100
	// +kubebuilder:validation:items:MaxLength=255
	// +kubebuilder:validation:items:Pattern=`^wrkspc_`
	// +listType=set
	// +optional
	WorkspaceIDs []string `json:"workspaceIds,omitempty"`

	// WorkspaceIDRefs reference Workspaces to fill workspaceIds with.
	// +optional
	// +kubebuilder:validation:XValidation:rule="self.all(r, !has(r.__namespace__))",message="references and selectors stay in the resource's own namespace: leave namespace unset"
	WorkspaceIDRefs []xpv2.NamespacedReference `json:"workspaceIdRefs,omitempty"`

	// WorkspaceIDSelector selects Workspaces to fill workspaceIds with.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!has(self.__namespace__)",message="references and selectors stay in the resource's own namespace: leave namespace unset"
	WorkspaceIDSelector *xpv2.NamespacedSelector `json:"workspaceIdSelector,omitempty"`

	// WorkspaceRole of the service account in each workspace of workspaceIds. When
	// unset, the account keeps the role it has in a workspace, and a new
	// membership gets workspace_developer.
	// +kubebuilder:validation:Enum=workspace_admin;workspace_developer;workspace_restricted_developer;workspace_user
	// +optional
	WorkspaceRole *string `json:"workspaceRole,omitempty"`
}

// ServiceAccountWorkspaceObservation is one observed workspace membership of
// a service account.
type ServiceAccountWorkspaceObservation struct {
	// WorkspaceID of the workspace.
	WorkspaceID string `json:"workspaceId"`

	// WorkspaceRole of the service account in the workspace.
	WorkspaceRole string `json:"workspaceRole,omitempty"`

	// Implicit is true for the membership in the organization's default
	// workspace, which every service account has and which cannot be removed.
	Implicit bool `json:"implicit,omitempty"`
}

// ServiceAccountObservation is the observed state of a ServiceAccount.
type ServiceAccountObservation struct {
	// ID of the service account (svac_...).
	ID string `json:"id,omitempty"`

	// Name of the service account.
	Name string `json:"name,omitempty"`

	// Description of the service account.
	Description string `json:"description,omitempty"`

	// OrganizationRole of the service account.
	OrganizationRole string `json:"organizationRole,omitempty"`

	// Workspaces the service account is a member of.
	Workspaces []ServiceAccountWorkspaceObservation `json:"workspaces,omitempty"`

	// CreatedAt is when the service account was created.
	CreatedAt *metav1.Time `json:"createdAt,omitempty"`

	// ArchivedAt is when the service account was archived.
	ArchivedAt *metav1.Time `json:"archivedAt,omitempty"`
}

// A ServiceAccountSpec defines the desired state of a ServiceAccount.
type ServiceAccountSpec struct {
	xpv2.ManagedResourceSpec `json:",inline"`
	ForProvider              ServiceAccountParameters `json:"forProvider"`
}

// A ServiceAccountStatus represents the observed state of a ServiceAccount.
type ServiceAccountStatus struct {
	xpv2.ManagedResourceStatus `json:",inline"`
	AtProvider                 ServiceAccountObservation `json:"atProvider,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:printcolumn:name="READY",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="SYNCED",type="string",JSONPath=".status.conditions[?(@.type=='Synced')].status"
// +kubebuilder:printcolumn:name="NAME",type="string",JSONPath=".spec.forProvider.name"
// +kubebuilder:printcolumn:name="EXTERNAL-NAME",type="string",JSONPath=".metadata.annotations.crossplane\\.io/external-name"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories={crossplane,managed,anthropic}

// A ServiceAccount is a non-human identity of an Anthropic organization that
// federation rules mint tokens for. Its external name is the service account
// ID (svac_...). A ServiceAccount without one adopts the organization's live
// service account named spec.forProvider.name, if there is one. Deleting it
// archives the service account, which Anthropic refuses while a live
// federation rule targets it.
type ServiceAccount struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ServiceAccountSpec   `json:"spec"`
	Status ServiceAccountStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ServiceAccountList contains a list of ServiceAccount.
type ServiceAccountList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ServiceAccount `json:"items"`
}
