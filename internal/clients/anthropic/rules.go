// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package anthropic

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"k8s.io/utils/ptr"
)

// RuleMatch holds the conditions an identity token must meet for a rule to
// apply. An empty field is not a condition.
type RuleMatch struct {
	SubjectPrefix string
	Audience      string
	Claims        map[string]string
	Condition     string
}

// A FederationRule lets identity tokens of an issuer mint access tokens that
// act as a service account.
type FederationRule struct {
	ID                     string
	Name                   string
	Description            string
	IssuerID               string
	ServiceAccountID       string
	Match                  RuleMatch
	OAuthScope             string
	TokenLifetimeSeconds   int64
	AppliesToAllWorkspaces bool
	// WorkspaceIDs are the workspaces the rule is enabled in.
	WorkspaceIDs []string
	// LegacyWorkspaceID is the single-workspace binding that Anthropic
	// still reports as workspace_id, and that a rule created with a
	// workspace_id may carry instead of WorkspaceIDs.
	LegacyWorkspaceID string
	CreatedAt         time.Time
	ArchivedAt        time.Time
}

// Archived reports whether the rule is archived.
func (r *FederationRule) Archived() bool { return !r.ArchivedAt.IsZero() }

// EnabledWorkspaces returns the workspaces the rule is enabled in, from
// both the list and the legacy binding, sorted and without duplicates.
func (r *FederationRule) EnabledWorkspaces() []string {
	out := slices.Clone(r.WorkspaceIDs)
	if r.LegacyWorkspaceID != "" {
		out = append(out, r.LegacyWorkspaceID)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// FederationRuleParams are the fields to set on a rule. A nil field is left
// as it is, or to Anthropic's default on creation.
type FederationRuleParams struct {
	Name        *string
	Description *string
	// IssuerID is only sent on creation: Anthropic cannot move a rule to
	// another issuer.
	IssuerID         *string
	Match            *RuleMatch
	ServiceAccountID *string
	// WorkspaceID replaces the rule's single workspace enablement.
	WorkspaceID            *string
	AppliesToAllWorkspaces *bool
	OAuthScope             *string
	TokenLifetimeSeconds   *int64
}

func ruleFrom(r *sdk.FederationRule) *FederationRule {
	out := &FederationRule{
		ID:               r.ID,
		Name:             r.Name,
		Description:      r.Description,
		IssuerID:         r.IssuerID,
		ServiceAccountID: r.Target.ServiceAccountID,
		Match: RuleMatch{
			SubjectPrefix: r.Match.SubjectPrefix,
			Audience:      r.Match.Audience,
			Claims:        r.Match.Claims,
			Condition:     r.Match.Condition,
		},
		OAuthScope:             r.OAuthScope,
		TokenLifetimeSeconds:   r.TokenLifetimeSeconds,
		AppliesToAllWorkspaces: r.AppliesToAllWorkspaces,
		WorkspaceIDs:           r.WorkspaceIDs,
		CreatedAt:              r.CreatedAt,
		ArchivedAt:             r.ArchivedAt,
	}
	// The SDK has no field for the legacy binding.
	if f, ok := r.JSON.ExtraFields["workspace_id"]; ok {
		var id *string
		if json.Unmarshal([]byte(f.Raw()), &id) == nil && id != nil {
			out.LegacyWorkspaceID = *id
		}
	}
	return out
}

func matchParam(m *RuleMatch) sdk.FederationRuleMatchParam {
	out := sdk.FederationRuleMatchParam{Claims: m.Claims}
	if m.SubjectPrefix != "" {
		out.SubjectPrefix = sdk.String(m.SubjectPrefix)
	}
	if m.Audience != "" {
		out.Audience = sdk.String(m.Audience)
	}
	if m.Condition != "" {
		out.Condition = sdk.String(m.Condition)
	}
	return out
}

// GetFederationRule returns the rule with the given ID, archived or not.
func (c *Client) GetFederationRule(ctx context.Context, id string) (*FederationRule, error) {
	r, err := c.api.Organization.Federation.Rules.Get(ctx, id)
	if err != nil {
		return nil, wrap(err)
	}
	return ruleFrom(r), nil
}

// ListFederationRules returns every live rule of the organization.
func (c *Client) ListFederationRules(ctx context.Context) ([]FederationRule, error) {
	var out []FederationRule
	pager := c.api.Organization.Federation.Rules.ListAutoPaging(ctx, sdk.OrganizationFederationRuleListParams{Limit: sdk.Int(100)})
	for pager.Next() {
		current := pager.Current()
		if r := ruleFrom(&current); !r.Archived() {
			out = append(out, *r)
		}
	}
	if err := pager.Err(); err != nil {
		return nil, wrap(err)
	}
	return out, nil
}

// CreateFederationRule creates a rule. p.Name, p.IssuerID, p.Match,
// p.ServiceAccountID and p.OAuthScope are required, and so is p.WorkspaceID
// unless p.AppliesToAllWorkspaces is true.
func (c *Client) CreateFederationRule(ctx context.Context, p FederationRuleParams) (*FederationRule, error) {
	body := sdk.OrganizationFederationRuleNewParams{
		Name:       ptr.Deref(p.Name, ""),
		IssuerID:   ptr.Deref(p.IssuerID, ""),
		Target:     sdk.ServiceAccountTargetParam{ServiceAccountID: ptr.Deref(p.ServiceAccountID, "")},
		OAuthScope: ptr.Deref(p.OAuthScope, ""),
	}
	if p.Match != nil {
		body.Match = matchParam(p.Match)
	}
	if p.Description != nil {
		body.Description = sdk.String(*p.Description)
	}
	if p.WorkspaceID != nil {
		body.WorkspaceID = sdk.String(*p.WorkspaceID)
	}
	if p.AppliesToAllWorkspaces != nil {
		body.AppliesToAllWorkspaces = sdk.Bool(*p.AppliesToAllWorkspaces)
	}
	if p.TokenLifetimeSeconds != nil {
		body.TokenLifetimeSeconds = sdk.Int(*p.TokenLifetimeSeconds)
	}
	r, err := c.api.Organization.Federation.Rules.New(ctx, body)
	if err != nil {
		return nil, wrap(err)
	}
	return ruleFrom(r), nil
}

// UpdateFederationRule changes the set fields of a rule. p.IssuerID is
// ignored. A set p.Match or p.ServiceAccountID replaces the whole match or
// target.
func (c *Client) UpdateFederationRule(ctx context.Context, id string, p FederationRuleParams) (*FederationRule, error) {
	body := sdk.OrganizationFederationRuleUpdateParams{}
	if p.Name != nil {
		body.Name = sdk.String(*p.Name)
	}
	if p.Description != nil {
		body.Description = sdk.String(*p.Description)
	}
	if p.Match != nil {
		body.Match = matchParam(p.Match)
	}
	if p.ServiceAccountID != nil {
		body.Target = sdk.ServiceAccountTargetParam{ServiceAccountID: *p.ServiceAccountID}
	}
	if p.OAuthScope != nil {
		body.OAuthScope = sdk.String(*p.OAuthScope)
	}
	if p.WorkspaceID != nil {
		body.WorkspaceID = sdk.String(*p.WorkspaceID)
	}
	if p.AppliesToAllWorkspaces != nil {
		body.AppliesToAllWorkspaces = sdk.Bool(*p.AppliesToAllWorkspaces)
	}
	if p.TokenLifetimeSeconds != nil {
		body.TokenLifetimeSeconds = sdk.Int(*p.TokenLifetimeSeconds)
	}
	r, err := c.api.Organization.Federation.Rules.Update(ctx, id, body)
	if err != nil {
		return nil, wrap(err)
	}
	return ruleFrom(r), nil
}

// ArchiveFederationRule archives a rule.
func (c *Client) ArchiveFederationRule(ctx context.Context, id string) error {
	_, err := c.api.Organization.Federation.Rules.Archive(ctx, id)
	return wrap(err)
}

// DisableFederationRuleWorkspace stops a rule from minting tokens for a
// workspace.
func (c *Client) DisableFederationRuleWorkspace(ctx context.Context, ruleID, workspaceID string) error {
	_, err := c.api.Organization.Federation.Rules.Workspaces.Remove(ctx, workspaceID, sdk.OrganizationFederationRuleWorkspaceRemoveParams{FederationRuleID: ruleID})
	return wrap(err)
}
