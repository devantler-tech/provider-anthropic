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
	_ resource.ModernManaged = &Workspace{}
	_ resource.ManagedList   = &WorkspaceList{}
)

// DataResidency is where a workspace stores its data and where its inference
// may run.
type DataResidency struct {
	// AllowedInferenceGeos are the inference geos the workspace permits:
	// either ["unrestricted"] alone, or a list of specific geos.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=3
	// +kubebuilder:validation:items:Enum=global;us;unrestricted
	// +kubebuilder:validation:XValidation:rule="!('unrestricted' in self) || size(self) == 1",message="unrestricted cannot be combined with specific geos"
	// +listType=set
	// +optional
	AllowedInferenceGeos []string `json:"allowedInferenceGeos,omitempty"`

	// DefaultInferenceGeo applies to requests that do not name a geo. It must
	// be one of allowedInferenceGeos unless those are unrestricted.
	// +kubebuilder:validation:Enum=global;us
	// +optional
	DefaultInferenceGeo *string `json:"defaultInferenceGeo,omitempty"`

	// WorkspaceGeo is where the workspace stores its data. Anthropic cannot
	// change it after creation.
	// +kubebuilder:validation:Enum=us
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="workspaceGeo is immutable"
	// +optional
	WorkspaceGeo *string `json:"workspaceGeo,omitempty"`
}

// WorkspaceParameters are the configurable fields of a Workspace. An optional
// field left unset is not managed: the provider fills it in from Anthropic
// (late initialization) when the management policies include LateInitialize.
// +kubebuilder:validation:XValidation:rule="!has(self.dataResidency) || !has(self.dataResidency.defaultInferenceGeo) || !has(self.dataResidency.allowedInferenceGeos) || 'unrestricted' in self.dataResidency.allowedInferenceGeos || self.dataResidency.defaultInferenceGeo in self.dataResidency.allowedInferenceGeos",message="spec.forProvider.dataResidency.defaultInferenceGeo must be one of allowedInferenceGeos unless they are unrestricted"
type WorkspaceParameters struct {
	// Name of the workspace. Anthropic does not require workspace names to
	// be unique; adopting by name fails if several live workspaces share it.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	Name string `json:"name"`

	// DisplayColor is the hex color of the workspace in the Claude Console.
	// +kubebuilder:validation:Pattern=`^#[0-9A-Fa-f]{6}$`
	// +optional
	DisplayColor *string `json:"displayColor,omitempty"`

	// DataResidency of the workspace.
	// +optional
	DataResidency *DataResidency `json:"dataResidency,omitempty"`
}

// DataResidencyObservation is the observed data residency of a workspace.
type DataResidencyObservation struct {
	// AllowedInferenceGeos of the workspace; ["unrestricted"] when all are allowed.
	AllowedInferenceGeos []string `json:"allowedInferenceGeos,omitempty"`

	// DefaultInferenceGeo of the workspace.
	DefaultInferenceGeo string `json:"defaultInferenceGeo,omitempty"`

	// WorkspaceGeo of the workspace.
	WorkspaceGeo string `json:"workspaceGeo,omitempty"`
}

// WorkspaceObservation is the observed state of a Workspace.
type WorkspaceObservation struct {
	// ID of the workspace (wrkspc_...).
	ID string `json:"id,omitempty"`

	// Name of the workspace.
	Name string `json:"name,omitempty"`

	// DisplayColor of the workspace.
	DisplayColor string `json:"displayColor,omitempty"`

	// DataResidency of the workspace.
	DataResidency *DataResidencyObservation `json:"dataResidency,omitempty"`

	// CreatedAt is when the workspace was created.
	CreatedAt *metav1.Time `json:"createdAt,omitempty"`

	// ArchivedAt is when the workspace was archived.
	ArchivedAt *metav1.Time `json:"archivedAt,omitempty"`
}

// A WorkspaceSpec defines the desired state of a Workspace.
type WorkspaceSpec struct {
	xpv2.ManagedResourceSpec `json:",inline"`
	ForProvider              WorkspaceParameters `json:"forProvider"`
}

// A WorkspaceStatus represents the observed state of a Workspace.
type WorkspaceStatus struct {
	xpv2.ManagedResourceStatus `json:",inline"`
	AtProvider                 WorkspaceObservation `json:"atProvider,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:printcolumn:name="READY",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="SYNCED",type="string",JSONPath=".status.conditions[?(@.type=='Synced')].status"
// +kubebuilder:printcolumn:name="NAME",type="string",JSONPath=".spec.forProvider.name"
// +kubebuilder:printcolumn:name="EXTERNAL-NAME",type="string",JSONPath=".metadata.annotations.crossplane\\.io/external-name"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories={crossplane,managed,anthropic}

// A Workspace is a workspace of an Anthropic organization. Its external name
// is the workspace ID (wrkspc_...), which Anthropic assigns on creation. A
// Workspace without one adopts the organization's only live workspace named
// spec.forProvider.name, if there is one. Deleting it archives the
// workspace.
type Workspace struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   WorkspaceSpec   `json:"spec"`
	Status WorkspaceStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// WorkspaceList contains a list of Workspace.
type WorkspaceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Workspace `json:"items"`
}
