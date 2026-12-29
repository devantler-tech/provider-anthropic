// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"slices"
	"strings"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic"
)

// A Lookup finds the Anthropic objects of one kind.
type Lookup[O any] struct {
	// Kind names the objects in messages, such as "workspace".
	Kind string
	// Prefix is the prefix of the kind's IDs, such as wrkspc_.
	Prefix string
	// Get returns the object with an ID, archived or not.
	Get func(ctx context.Context, id string) (*O, error)
	// List returns every live object.
	List func(ctx context.Context) ([]O, error)
	// ID, Name and Archived read an object.
	ID       func(*O) string
	Name     func(*O) string
	Archived func(*O) bool
}

// WorkspaceLookup supplies workspace operations to the reconciliation lookup.
func WorkspaceLookup(c *anthropic.Client) Lookup[anthropic.Workspace] {
	return Lookup[anthropic.Workspace]{
		Kind:     "workspace",
		Prefix:   anthropic.WorkspaceIDPrefix,
		Get:      c.GetWorkspace,
		List:     c.ListWorkspaces,
		ID:       func(w *anthropic.Workspace) string { return w.ID },
		Name:     func(w *anthropic.Workspace) string { return w.Name },
		Archived: (*anthropic.Workspace).Archived,
	}
}

// Find returns the live object that mg manages, or nil when there is none.
//
// An external name with the kind's ID prefix names the object; an object
// that Anthropic does not know, or that is archived, does not exist. When
// mg's management policies let the provider create, Find then drops that ID
// from mg's external name: the reconciler saves mg before it creates a
// replacement, so if the create's response is lost, the next Find adopts the
// replacement by name instead of creating another one. Without Create the ID
// stays: no replacement comes, and adopting another object of that name would
// let Update and Delete change an object the resource never named.
// Without such an external name, Find adopts the only live object named
// name: it sets mg's external name to the object's ID and reports adopted,
// so that the reconciler saves it. Several live objects with that name are
// an error, because adopting one of them would be a guess.
func Find[O any](ctx context.Context, mg resource.Managed, name string, l Lookup[O]) (obj *O, adopted bool, err error) {
	if id := meta.GetExternalName(mg); strings.HasPrefix(id, l.Prefix) {
		o, err := l.byID(ctx, id)
		if err == nil && o == nil {
			if Creates(mg) {
				meta.RemoveAnnotations(mg, meta.AnnotationKeyExternalName)
			} else {
				markMissing(mg)
			}
		}
		return o, false, err
	}
	found, err := l.byName(ctx, name)
	if err != nil {
		return nil, false, err
	}
	switch len(found) {
	case 0:
		if !Creates(mg) {
			markMissing(mg)
		}
		return nil, false, nil
	case 1:
		meta.SetExternalName(mg, l.ID(found[0]))
		return found[0], true, nil
	default:
		return nil, false, errors.Errorf("%d live %ss are named %q, so the provider cannot tell which one to manage; set the crossplane.io/external-name annotation to the ID of that one", len(found), l.Kind, name)
	}
}

// Without Create, the managed reconciler can report a failed observation
// without changing Ready. Clear it only after confirming the object is gone.
func markMissing(mg resource.Managed) {
	if !meta.WasDeleted(mg) {
		mg.SetConditions(xpv2.Unavailable().WithMessage("The Anthropic object is missing or archived."))
	}
}

// byID returns the live object with the ID, or nil when Anthropic does not
// know it or it is archived.
func (l Lookup[O]) byID(ctx context.Context, id string) (*O, error) {
	o, err := l.Get(ctx, id)
	if anthropic.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.Wrapf(err, "cannot get %s %s", l.Kind, id)
	}
	if l.Archived(o) {
		return nil, nil
	}
	return o, nil
}

// byName returns the live objects with the name.
func (l Lookup[O]) byName(ctx context.Context, name string) ([]*O, error) {
	all, err := l.List(ctx)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot list the %ss of the organization", l.Kind)
	}
	var found []*O
	for i := range all {
		if l.Name(&all[i]) == name && !l.Archived(&all[i]) {
			found = append(found, &all[i])
		}
	}
	return found, nil
}

// Same reports whether an optional spec field matches the observed value. An
// unset field is not managed, so it always matches.
func Same[T comparable](want *T, got T) bool {
	return want == nil || *want == got
}

// Fill sets an unset spec field to the observed value and reports whether it
// did.
func Fill[T any](dst **T, v T) bool {
	if *dst != nil {
		return false
	}
	*dst = &v
	return true
}

// Drift returns the names of the fields whose comparison failed.
func Drift(fields map[string]bool) []string {
	var out []string
	for name, same := range fields {
		if !same {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// ObserveExisting marks a resource available once its live object is found.
func ObserveExisting(mg resource.Managed, adopted bool) managed.ExternalObservation {
	mg.SetConditions(xpv2.Available())
	return managed.ExternalObservation{
		ResourceExists:          true,
		ResourceUpToDate:        true,
		ResourceLateInitialized: adopted,
	}
}

// RecordDrift updates the convergence verdict with the differing fields.
func RecordDrift(observation *managed.ExternalObservation, fields []string) {
	observation.ResourceUpToDate = len(fields) == 0
	observation.Diff = strings.Join(fields, ", ")
}

// Archive treats an already-absent object as successfully deleted.
func Archive(ctx context.Context, mg resource.Managed, archive func(context.Context, string) error, failure string) (managed.ExternalDelete, error) {
	mg.SetConditions(xpv2.Deleting())
	err := archive(ctx, meta.GetExternalName(mg))
	if anthropic.IsNotFound(err) {
		return managed.ExternalDelete{}, nil
	}
	return managed.ExternalDelete{}, errors.Wrap(err, failure)
}

// Creates reports whether mg's management policies let the provider create
// its object. Without policies every action is taken.
func Creates(mg resource.Managed) bool {
	p := mg.GetManagementPolicies()
	return len(p) == 0 || slices.Contains(p, xpv2.ManagementActionAll) || slices.Contains(p, xpv2.ManagementActionCreate)
}

// LateInitializes reports whether mg's management policies let the provider
// fill unset spec fields from Anthropic. Without policies every action is
// taken. The reconciler saves the whole object after the first Observe to
// add its finalizer, so the provider must check this itself: it cannot rely
// on the reconciler skipping the late-initialization update.
func LateInitializes(mg resource.Managed) bool {
	p := mg.GetManagementPolicies()
	return len(p) == 0 || slices.Contains(p, xpv2.ManagementActionAll) || slices.Contains(p, xpv2.ManagementActionLateInitialize)
}
