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
	_ resource.ModernManaged = &Check{}
	_ resource.ManagedList   = &CheckList{}
)

// CheckParameters are the configurable fields of a Check. Every field is
// optional: a field left unset is not managed, and the provider fills it in
// from the check in Healthchecks (late initialization) when the management
// policies include LateInitialize, except timeout, schedule, timezone and
// channels. A list set to [] is managed as empty.
// +kubebuilder:validation:XValidation:rule="!(has(self.timeout) && has(self.schedule))",message="spec.forProvider.timeout and spec.forProvider.schedule are mutually exclusive: a check has a timeout or a schedule"
// +kubebuilder:validation:XValidation:rule="!has(self.timezone) || has(self.schedule)",message="spec.forProvider.timezone is only allowed with spec.forProvider.schedule"
type CheckParameters struct {
	// Name of the check as shown in Healthchecks.
	// +kubebuilder:validation:MaxLength=100
	// +optional
	Name *string `json:"name,omitempty"`

	// Slug of the check, used in slug-based ping URLs. Lowercase letters,
	// digits, underscores and hyphens only. Healthchecks does not require
	// slugs to be unique within a project.
	// +kubebuilder:validation:MaxLength=100
	// +kubebuilder:validation:Pattern=`^[a-z0-9_-]*$`
	// +optional
	Slug *string `json:"slug,omitempty"`

	// Tags of the check. Healthchecks stores them as one space-separated
	// string, so a tag cannot contain whitespace. Order does not matter.
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:Pattern=`^\S+$`
	// +optional
	Tags *[]string `json:"tags,omitempty"`

	// Description of the check.
	// +kubebuilder:validation:MaxLength=10000
	// +optional
	Description *string `json:"description,omitempty"`

	// Timeout is the expected period between pings, in seconds, of a simple
	// check. Mutually exclusive with schedule. Setting it on a check that has
	// a schedule turns it into a simple check.
	// +kubebuilder:validation:Minimum=60
	// +kubebuilder:validation:Maximum=31536000
	// +optional
	Timeout *int64 `json:"timeout,omitempty"`

	// Schedule is a cron or systemd OnCalendar expression. Setting it makes
	// the check a cron check. Mutually exclusive with timeout.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=100
	// +optional
	Schedule *string `json:"schedule,omitempty"`

	// Timezone of the schedule, for example Europe/Copenhagen. Healthchecks
	// uses UTC when none is set. Only allowed together with schedule. A
	// legacy name such as Europe/Kiev is stored, and compared, as its
	// current name.
	// +kubebuilder:validation:MinLength=1
	// +optional
	Timezone *string `json:"timezone,omitempty"`

	// Grace is how long, in seconds, Healthchecks waits after a ping is due
	// before it reports the check down.
	// +kubebuilder:validation:Minimum=60
	// +kubebuilder:validation:Maximum=31536000
	// +optional
	Grace *int64 `json:"grace,omitempty"`

	// ManualResume keeps a check that went down paused, ignoring further
	// pings, until it is resumed by hand.
	// +optional
	ManualResume *bool `json:"manualResume,omitempty"`

	// Methods are the HTTP methods the ping endpoints accept: "" for HEAD,
	// GET and POST, or "POST" for POST only.
	// +kubebuilder:validation:Enum="";POST
	// +optional
	Methods *string `json:"methods,omitempty"`

	// Channels are the integrations that notify about the check, each by its
	// id (a UUID) or by its exact name. A name must match exactly one of the
	// project's integrations. Set [] to notify none. Integrations themselves
	// are not managed by this provider.
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:Pattern=`^[^,]+$`
	// +optional
	Channels *[]string `json:"channels,omitempty"`

	// StartKeywords mark an email ping whose subject or body contains one of
	// them as a start signal.
	// +kubebuilder:validation:items:Pattern=`^[^,\s]([^,]*[^,\s])?$`
	// +optional
	StartKeywords *[]string `json:"startKeywords,omitempty"`

	// SuccessKeywords mark an email ping whose subject or body contains one
	// of them as a success signal.
	// +kubebuilder:validation:items:Pattern=`^[^,\s]([^,]*[^,\s])?$`
	// +optional
	SuccessKeywords *[]string `json:"successKeywords,omitempty"`

	// FailureKeywords mark an email ping whose subject or body contains one
	// of them as a failure signal.
	// +kubebuilder:validation:items:Pattern=`^[^,\s]([^,]*[^,\s])?$`
	// +optional
	FailureKeywords *[]string `json:"failureKeywords,omitempty"`

	// FilterSubject looks for the keywords in the subject of email pings.
	// +optional
	FilterSubject *bool `json:"filterSubject,omitempty"`

	// FilterBody looks for the keywords in the body of email pings.
	// +optional
	FilterBody *bool `json:"filterBody,omitempty"`

	// FilterHTTPBody looks for the keywords in the body of HTTP POST pings.
	// +optional
	FilterHTTPBody *bool `json:"filterHTTPBody,omitempty"`

	// FilterDefaultFail treats a filtered ping that matches no keyword as a
	// failure instead of ignoring it.
	// +optional
	FilterDefaultFail *bool `json:"filterDefaultFail,omitempty"`
}

// CheckObservation are the observable fields of a Check. The check's ping,
// update, pause and resume URLs are not among them; the ping URL is in the
// connection secret. The UUID, which is also the external name, is enough to
// ping the check, so limit who may read Check resources.
type CheckObservation struct {
	// UUID of the check in Healthchecks. It is also the external name.
	UUID string `json:"uuid,omitempty"`

	// Status of the check: new, up, grace, down or paused.
	Status string `json:"status,omitempty"`

	// Started reports whether the check received a start signal and is
	// waiting for its success or failure signal.
	Started *bool `json:"started,omitempty"`

	// LastPing is when the check was last pinged, if ever.
	LastPing string `json:"lastPing,omitempty"`

	// NextPing is when the next ping is due, if the check is running.
	NextPing string `json:"nextPing,omitempty"`

	// NPings is how many pings the check has received.
	NPings *int64 `json:"nPings,omitempty"`

	// Name of the check in Healthchecks.
	Name string `json:"name,omitempty"`

	// Slug of the check in Healthchecks.
	Slug string `json:"slug,omitempty"`

	// Tags of the check in Healthchecks.
	Tags []string `json:"tags,omitempty"`

	// Description of the check in Healthchecks.
	Description string `json:"description,omitempty"`

	// Timeout of a simple check, in seconds. Unset for a cron check.
	Timeout *int64 `json:"timeout,omitempty"`

	// Schedule of a cron check. Unset for a simple check.
	Schedule string `json:"schedule,omitempty"`

	// Timezone of a cron check's schedule. Unset for a simple check.
	Timezone string `json:"timezone,omitempty"`

	// Grace period of the check, in seconds.
	Grace *int64 `json:"grace,omitempty"`

	// ManualResume of the check in Healthchecks.
	ManualResume *bool `json:"manualResume,omitempty"`

	// Methods the check's ping endpoints accept.
	Methods string `json:"methods,omitempty"`

	// Channels are the ids of the integrations that notify about the check.
	Channels []string `json:"channels,omitempty"`

	// StartKeywords of the check in Healthchecks.
	StartKeywords []string `json:"startKeywords,omitempty"`

	// SuccessKeywords of the check in Healthchecks.
	SuccessKeywords []string `json:"successKeywords,omitempty"`

	// FailureKeywords of the check in Healthchecks.
	FailureKeywords []string `json:"failureKeywords,omitempty"`

	// FilterSubject of the check in Healthchecks.
	FilterSubject *bool `json:"filterSubject,omitempty"`

	// FilterBody of the check in Healthchecks.
	FilterBody *bool `json:"filterBody,omitempty"`

	// FilterHTTPBody of the check in Healthchecks.
	FilterHTTPBody *bool `json:"filterHTTPBody,omitempty"`

	// FilterDefaultFail of the check in Healthchecks.
	FilterDefaultFail *bool `json:"filterDefaultFail,omitempty"`
}

// A CheckSpec defines the desired state of a Check.
type CheckSpec struct {
	xpv2.ManagedResourceSpec `json:",inline"`
	ForProvider              CheckParameters `json:"forProvider"`
}

// A CheckStatus represents the observed state of a Check.
type CheckStatus struct {
	xpv2.ManagedResourceStatus `json:",inline"`
	AtProvider                 CheckObservation `json:"atProvider,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:printcolumn:name="READY",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="SYNCED",type="string",JSONPath=".status.conditions[?(@.type=='Synced')].status"
// +kubebuilder:printcolumn:name="STATUS",type="string",JSONPath=".status.atProvider.status"
// +kubebuilder:printcolumn:name="SLUG",type="string",JSONPath=".status.atProvider.slug"
// +kubebuilder:printcolumn:name="EXTERNAL-NAME",type="string",JSONPath=".metadata.annotations.crossplane\\.io/external-name"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories={crossplane,managed,healthchecks}

// A Check is a Healthchecks check: a cron job or heartbeat that pings
// Healthchecks, which notifies its integrations when the pings stop. Its
// external name is the check's UUID, which Healthchecks assigns on creation;
// set the crossplane.io/external-name annotation to an existing check's UUID
// to adopt that check instead of creating one. A Check with a slug also
// adopts the project's check with that slug. The check's ping URL is
// published to the connection secret under the key pingURL.
type Check struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   CheckSpec   `json:"spec"`
	Status CheckStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// CheckList contains a list of Check.
type CheckList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Check `json:"items"`
}
