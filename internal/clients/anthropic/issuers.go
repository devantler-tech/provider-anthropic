// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package anthropic

import (
	"context"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
)

// JWKS types.
const (
	JWKSDiscovery   = "discovery"
	JWKSExplicitURL = "explicit_url"
	JWKSInline      = "inline"
)

// JWKS says how Anthropic obtains an issuer's signing keys.
type JWKS struct {
	Type          string
	DiscoveryBase string
	URL           string
	CACertPEM     string
	Keys          []map[string]any
}

// A FederationIssuer is an OIDC issuer an Anthropic organization trusts.
type FederationIssuer struct {
	ID                    string
	Name                  string
	IssuerURL             string
	JWKS                  JWKS
	CheckJTI              bool
	MaxJWTLifetimeSeconds int64
	CreatedAt             time.Time
	ArchivedAt            time.Time
}

// Archived reports whether the issuer is archived.
func (i *FederationIssuer) Archived() bool { return !i.ArchivedAt.IsZero() }

// FederationIssuerParams are the fields to set on an issuer. A nil field is
// left as it is, or to Anthropic's default on creation.
type FederationIssuerParams struct {
	Name                  *string
	IssuerURL             *string
	JWKS                  *JWKS
	CheckJTI              *bool
	MaxJWTLifetimeSeconds *int64
}

func issuerFrom(i *sdk.FederationIssuer) *FederationIssuer {
	return &FederationIssuer{
		ID:        i.ID,
		Name:      i.Name,
		IssuerURL: i.IssuerURL,
		JWKS: JWKS{
			Type:          i.JWKS.Type,
			DiscoveryBase: i.JWKS.DiscoveryBase,
			URL:           i.JWKS.URL,
			CACertPEM:     i.JWKS.CACertPEM,
			Keys:          i.JWKS.Keys,
		},
		CheckJTI:              i.CheckJTI,
		MaxJWTLifetimeSeconds: i.MaxJWTLifetimeSeconds,
		CreatedAt:             i.CreatedAt,
		ArchivedAt:            i.ArchivedAt,
	}
}

// jwksParams converts a JWKS to the SDK's union. Unknown types send nothing.
func jwksParams(j *JWKS) (discovery *sdk.JWKSDiscoveryParam, explicit *sdk.JWKSExplicitURLParam, inline *sdk.JWKSInlineParam) {
	switch j.Type {
	case JWKSDiscovery:
		discovery = &sdk.JWKSDiscoveryParam{}
		if j.DiscoveryBase != "" {
			discovery.DiscoveryBase = sdk.String(j.DiscoveryBase)
		}
		if j.CACertPEM != "" {
			discovery.CACertPEM = sdk.String(j.CACertPEM)
		}
	case JWKSExplicitURL:
		explicit = &sdk.JWKSExplicitURLParam{URL: j.URL}
		if j.CACertPEM != "" {
			explicit.CACertPEM = sdk.String(j.CACertPEM)
		}
	case JWKSInline:
		inline = &sdk.JWKSInlineParam{Keys: j.Keys}
	}
	return discovery, explicit, inline
}

// GetFederationIssuer returns the issuer with the given ID, archived or not.
func (c *Client) GetFederationIssuer(ctx context.Context, id string) (*FederationIssuer, error) {
	i, err := c.api.Organization.Federation.Issuers.Get(ctx, id)
	if err != nil {
		return nil, wrap(err)
	}
	return issuerFrom(i), nil
}

// ListFederationIssuers returns every live issuer of the organization.
func (c *Client) ListFederationIssuers(ctx context.Context) ([]FederationIssuer, error) {
	var out []FederationIssuer
	pager := c.api.Organization.Federation.Issuers.ListAutoPaging(ctx, sdk.OrganizationFederationIssuerListParams{Limit: sdk.Int(100)})
	for pager.Next() {
		current := pager.Current()
		if i := issuerFrom(&current); !i.Archived() {
			out = append(out, *i)
		}
	}
	if err := pager.Err(); err != nil {
		return nil, wrap(err)
	}
	return out, nil
}

// CreateFederationIssuer creates an issuer. p.Name and p.IssuerURL are
// required.
func (c *Client) CreateFederationIssuer(ctx context.Context, p FederationIssuerParams) (*FederationIssuer, error) {
	body := sdk.OrganizationFederationIssuerNewParams{}
	if p.Name != nil {
		body.Name = *p.Name
	}
	if p.IssuerURL != nil {
		body.IssuerURL = *p.IssuerURL
	}
	if p.JWKS != nil {
		body.JWKS.OfDiscovery, body.JWKS.OfExplicitURL, body.JWKS.OfInline = jwksParams(p.JWKS)
	}
	if p.CheckJTI != nil {
		body.CheckJTI = sdk.Bool(*p.CheckJTI)
	}
	if p.MaxJWTLifetimeSeconds != nil {
		body.MaxJWTLifetimeSeconds = sdk.Int(*p.MaxJWTLifetimeSeconds)
	}
	i, err := c.api.Organization.Federation.Issuers.New(ctx, body)
	if err != nil {
		return nil, wrap(err)
	}
	return issuerFrom(i), nil
}

// UpdateFederationIssuer changes the set fields of an issuer.
func (c *Client) UpdateFederationIssuer(ctx context.Context, id string, p FederationIssuerParams) (*FederationIssuer, error) {
	body := sdk.OrganizationFederationIssuerUpdateParams{}
	if p.Name != nil {
		body.Name = sdk.String(*p.Name)
	}
	if p.IssuerURL != nil {
		body.IssuerURL = sdk.String(*p.IssuerURL)
	}
	if p.JWKS != nil {
		body.JWKS.OfDiscovery, body.JWKS.OfExplicitURL, body.JWKS.OfInline = jwksParams(p.JWKS)
	}
	if p.CheckJTI != nil {
		body.CheckJTI = sdk.Bool(*p.CheckJTI)
	}
	if p.MaxJWTLifetimeSeconds != nil {
		body.MaxJWTLifetimeSeconds = sdk.Int(*p.MaxJWTLifetimeSeconds)
	}
	i, err := c.api.Organization.Federation.Issuers.Update(ctx, id, body)
	if err != nil {
		return nil, wrap(err)
	}
	return issuerFrom(i), nil
}

// ArchiveFederationIssuer archives an issuer.
func (c *Client) ArchiveFederationIssuer(ctx context.Context, id string) error {
	_, err := c.api.Organization.Federation.Issuers.Archive(ctx, id)
	return wrap(err)
}
