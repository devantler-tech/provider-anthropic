// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package anthropic

import (
	"context"
	"strings"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/shared/constant"
)

// Unrestricted is the allowed inference geos value that allows every geo.
const Unrestricted = "unrestricted"

// A Workspace is a workspace of an Anthropic organization.
type Workspace struct {
	ID           string
	Name         string
	DisplayColor string
	// AllowedInferenceGeos is [Unrestricted] when every geo is allowed.
	AllowedInferenceGeos []string
	DefaultInferenceGeo  string
	WorkspaceGeo         string
	CreatedAt            time.Time
	ArchivedAt           time.Time
}

// Archived reports whether the workspace is archived.
func (w *Workspace) Archived() bool { return !w.ArchivedAt.IsZero() }

// WorkspaceParams are the fields to set on a workspace. A nil field is left
// as it is, or to Anthropic's default on creation.
type WorkspaceParams struct {
	Name                 *string
	DisplayColor         *string
	AllowedInferenceGeos []string
	DefaultInferenceGeo  *string
	// WorkspaceGeo is only sent on creation: Anthropic cannot change it.
	WorkspaceGeo *string
}

func workspaceFrom(w *sdk.Workspace) *Workspace {
	out := &Workspace{
		ID:                  w.ID,
		Name:                w.Name,
		DisplayColor:        w.DisplayColor,
		DefaultInferenceGeo: string(w.DataResidency.DefaultInferenceGeo),
		WorkspaceGeo:        string(w.DataResidency.WorkspaceGeo),
		CreatedAt:           w.CreatedAt,
		ArchivedAt:          w.ArchivedAt,
	}
	geos := w.DataResidency.AllowedInferenceGeos
	switch raw := strings.TrimSpace(geos.RawJSON()); {
	case strings.HasPrefix(raw, "["):
		out.AllowedInferenceGeos = make([]string, 0, len(geos.OfGeos))
		for _, g := range geos.OfGeos {
			out.AllowedInferenceGeos = append(out.AllowedInferenceGeos, string(g))
		}
	case raw != "" && raw != "null":
		out.AllowedInferenceGeos = []string{Unrestricted}
	}
	return out
}

// allowedGeos converts allowed inference geos to the SDK's union.
func allowedGeos(geos []string) (list []sdk.AllowedInferenceGeo, unrestricted bool) {
	for _, g := range geos {
		if g == Unrestricted {
			return nil, true
		}
		list = append(list, sdk.AllowedInferenceGeo(g))
	}
	return list, false
}

// GetWorkspace returns the workspace with the given ID, archived or not.
func (c *Client) GetWorkspace(ctx context.Context, id string) (*Workspace, error) {
	w, err := c.api.Organization.Workspaces.Get(ctx, id)
	if err != nil {
		return nil, wrap(err)
	}
	return workspaceFrom(w), nil
}

// ListWorkspaces returns every live workspace of the organization except the
// default workspace, which Anthropic does not list.
func (c *Client) ListWorkspaces(ctx context.Context) ([]Workspace, error) {
	var out []Workspace
	pager := c.api.Organization.Workspaces.ListAutoPaging(ctx, sdk.OrganizationWorkspaceListParams{Limit: sdk.Int(100)})
	for pager.Next() {
		current := pager.Current()
		if w := workspaceFrom(&current); !w.Archived() {
			out = append(out, *w)
		}
	}
	if err := pager.Err(); err != nil {
		return nil, wrap(err)
	}
	return out, nil
}

// CreateWorkspace creates a workspace. p.Name is required.
func (c *Client) CreateWorkspace(ctx context.Context, p WorkspaceParams) (*Workspace, error) {
	body := sdk.OrganizationWorkspaceNewParams{}
	if p.Name != nil {
		body.Name = *p.Name
	}
	if p.DisplayColor != nil {
		body.DisplayColor = sdk.String(*p.DisplayColor)
	}
	if p.AllowedInferenceGeos != nil {
		list, unrestricted := allowedGeos(p.AllowedInferenceGeos)
		if unrestricted {
			body.DataResidency.AllowedInferenceGeos.OfUnrestricted = constant.ValueOf[constant.Unrestricted]()
		} else {
			body.DataResidency.AllowedInferenceGeos.OfGeos = list
		}
	}
	if p.DefaultInferenceGeo != nil {
		body.DataResidency.DefaultInferenceGeo = sdk.DataResidencyCreateConfigDefaultInferenceGeo(*p.DefaultInferenceGeo)
	}
	if p.WorkspaceGeo != nil {
		body.DataResidency.WorkspaceGeo = sdk.DataResidencyCreateConfigWorkspaceGeo(*p.WorkspaceGeo)
	}
	w, err := c.api.Organization.Workspaces.New(ctx, body)
	if err != nil {
		return nil, wrap(err)
	}
	return workspaceFrom(w), nil
}

// UpdateWorkspace changes the set fields of a workspace. p.WorkspaceGeo is
// ignored.
func (c *Client) UpdateWorkspace(ctx context.Context, id string, p WorkspaceParams) (*Workspace, error) {
	body := sdk.OrganizationWorkspaceUpdateParams{}
	if p.Name != nil {
		body.Name = sdk.String(*p.Name)
	}
	if p.DisplayColor != nil {
		body.DisplayColor = sdk.String(*p.DisplayColor)
	}
	if p.AllowedInferenceGeos != nil {
		list, unrestricted := allowedGeos(p.AllowedInferenceGeos)
		if unrestricted {
			body.DataResidency.AllowedInferenceGeos.OfUnrestricted = constant.ValueOf[constant.Unrestricted]()
		} else {
			body.DataResidency.AllowedInferenceGeos.OfGeos = list
		}
	}
	if p.DefaultInferenceGeo != nil {
		body.DataResidency.DefaultInferenceGeo = sdk.DataResidencyUpdateConfigDefaultInferenceGeo(*p.DefaultInferenceGeo)
	}
	w, err := c.api.Organization.Workspaces.Update(ctx, id, body)
	if err != nil {
		return nil, wrap(err)
	}
	return workspaceFrom(w), nil
}

// ArchiveWorkspace archives a workspace.
func (c *Client) ArchiveWorkspace(ctx context.Context, id string) error {
	_, err := c.api.Organization.Workspaces.Archive(ctx, id)
	return wrap(err)
}
