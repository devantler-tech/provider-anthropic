// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package anthropic

import (
	"context"
	"errors"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
)

// RoleAdmin is the organization role that only an interactive credential can
// give a service account.
const RoleAdmin = "admin"

// ErrAdminRole reports a service account change that needs the admin
// organization role, which Anthropic accepts only from an interactive
// credential.
var ErrAdminRole = errors.New("only an interactive credential (a user OAuth token or the Claude Console) can give a service account organizationRole admin, never the provider's federated token; set the role in the Console or use developer")

// A ServiceAccount is a service account of an Anthropic organization.
type ServiceAccount struct {
	ID               string
	Name             string
	Description      string
	OrganizationRole string
	CreatedAt        time.Time
	ArchivedAt       time.Time
}

// Archived reports whether the service account is archived.
func (s *ServiceAccount) Archived() bool { return !s.ArchivedAt.IsZero() }

// ServiceAccountParams are the fields to set on a service account. A nil
// field is left as it is, or to Anthropic's default on creation.
type ServiceAccountParams struct {
	// Name is only sent on creation: Anthropic cannot rename a service
	// account.
	Name             *string
	Description      *string
	OrganizationRole *string
}

// A Membership is a service account's membership in a workspace.
type Membership struct {
	WorkspaceID   string
	WorkspaceRole string
	// Implicit marks the membership in the default workspace, which every
	// service account has and which cannot be removed.
	Implicit bool
}

func serviceAccountFrom(s *sdk.ServiceAccount) *ServiceAccount {
	return &ServiceAccount{
		ID:               s.ID,
		Name:             s.Name,
		Description:      s.Description,
		OrganizationRole: string(s.OrganizationRole),
		CreatedAt:        s.CreatedAt,
		ArchivedAt:       s.ArchivedAt,
	}
}

// GetServiceAccount returns the service account with the given ID, archived
// or not.
func (c *Client) GetServiceAccount(ctx context.Context, id string) (*ServiceAccount, error) {
	s, err := c.api.Organization.ServiceAccounts.Get(ctx, id)
	if err != nil {
		return nil, wrap(err)
	}
	return serviceAccountFrom(s), nil
}

// ListServiceAccounts returns every live service account of the organization.
func (c *Client) ListServiceAccounts(ctx context.Context) ([]ServiceAccount, error) {
	var out []ServiceAccount
	pager := c.api.Organization.ServiceAccounts.ListAutoPaging(ctx, sdk.OrganizationServiceAccountListParams{Limit: sdk.Int(100)})
	for pager.Next() {
		current := pager.Current()
		if s := serviceAccountFrom(&current); !s.Archived() {
			out = append(out, *s)
		}
	}
	if err := pager.Err(); err != nil {
		return nil, wrap(err)
	}
	return out, nil
}

// CreateServiceAccount creates a service account. p.Name is required.
func (c *Client) CreateServiceAccount(ctx context.Context, p ServiceAccountParams) (*ServiceAccount, error) {
	if p.OrganizationRole != nil && *p.OrganizationRole == RoleAdmin {
		return nil, ErrAdminRole
	}
	body := sdk.OrganizationServiceAccountNewParams{}
	if p.Name != nil {
		body.Name = *p.Name
	}
	if p.Description != nil {
		body.Description = sdk.String(*p.Description)
	}
	if p.OrganizationRole != nil {
		body.OrganizationRole = sdk.OrganizationServiceAccountNewParamsOrganizationRole(*p.OrganizationRole)
	}
	s, err := c.api.Organization.ServiceAccounts.New(ctx, body)
	if err != nil {
		return nil, wrap(err)
	}
	return serviceAccountFrom(s), nil
}

// UpdateServiceAccount changes the set fields of a service account. p.Name
// is ignored.
func (c *Client) UpdateServiceAccount(ctx context.Context, id string, p ServiceAccountParams) (*ServiceAccount, error) {
	if p.OrganizationRole != nil && *p.OrganizationRole == RoleAdmin {
		return nil, ErrAdminRole
	}
	body := sdk.OrganizationServiceAccountUpdateParams{}
	if p.Description != nil {
		body.Description = sdk.String(*p.Description)
	}
	if p.OrganizationRole != nil {
		body.OrganizationRole = sdk.OrganizationServiceAccountUpdateParamsOrganizationRole(*p.OrganizationRole)
	}
	s, err := c.api.Organization.ServiceAccounts.Update(ctx, id, body)
	if err != nil {
		return nil, wrap(err)
	}
	return serviceAccountFrom(s), nil
}

// ArchiveServiceAccount archives a service account.
func (c *Client) ArchiveServiceAccount(ctx context.Context, id string) error {
	_, err := c.api.Organization.ServiceAccounts.Archive(ctx, id)
	return wrap(err)
}

// ListMemberships returns the workspace memberships of a service account,
// the implicit one in the default workspace included.
func (c *Client) ListMemberships(ctx context.Context, serviceAccountID string) ([]Membership, error) {
	var out []Membership
	pager := c.api.Organization.ServiceAccounts.Workspaces.ListAutoPaging(ctx, serviceAccountID, sdk.OrganizationServiceAccountWorkspaceListParams{Limit: sdk.Int(100)})
	for pager.Next() {
		m := pager.Current()
		out = append(out, Membership{WorkspaceID: m.WorkspaceID, WorkspaceRole: string(m.WorkspaceRole), Implicit: m.Implicit})
	}
	if err := pager.Err(); err != nil {
		return nil, wrap(err)
	}
	return out, nil
}

// SetMembership makes a service account an explicit member of a workspace
// with the given role, replacing the role of an existing membership.
func (c *Client) SetMembership(ctx context.Context, serviceAccountID, workspaceID, role string) error {
	_, err := c.api.Organization.ServiceAccounts.Workspaces.Add(ctx, serviceAccountID, sdk.OrganizationServiceAccountWorkspaceAddParams{
		WorkspaceID:   workspaceID,
		WorkspaceRole: sdk.NoBillingWorkspaceRole(role),
	})
	return wrap(err)
}

// RemoveMembership removes a service account's explicit membership of a
// workspace.
func (c *Client) RemoveMembership(ctx context.Context, serviceAccountID, workspaceID string) error {
	_, err := c.api.Organization.ServiceAccounts.Workspaces.Remove(ctx, workspaceID, sdk.OrganizationServiceAccountWorkspaceRemoveParams{ServiceAccountID: serviceAccountID})
	return wrap(err)
}
