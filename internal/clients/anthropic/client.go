// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package anthropic is the provider's client for the parts of the Anthropic
// Admin API it manages: workspaces, service accounts, and Workload Identity
// Federation issuers and rules. It wraps the official Go SDK and
// authenticates with an org:admin OAuth token that it obtains by exchanging
// the provider pod's own projected service account token.
package anthropic

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/config"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"

	"github.com/devantler-tech/provider-anthropic/internal/version"
)

const (
	// DefaultBaseURL is the Anthropic API.
	DefaultBaseURL = "https://api.anthropic.com"

	// DefaultIdentityTokenFile is where the provider pod's projected service
	// account token for Anthropic is mounted. Its audience must be
	// https://api.anthropic.com.
	DefaultIdentityTokenFile = "/var/run/secrets/anthropic.com/token" //nolint:gosec // A file path, not a credential.

	// DefaultTimeout bounds every HTTP request, including the token exchange.
	DefaultTimeout = 30 * time.Second
)

// userAgent identifies the provider in Anthropic's access logs.
func userAgent() string { return "provider-anthropic/" + version.Version }

// optionalParam omits absent fields and preserves explicitly supplied zero values.
func optionalParam[T comparable](value *T) param.Opt[T] {
	if value == nil {
		return param.Opt[T]{}
	}
	return sdk.Opt(*value)
}

// Settings are the provider-wide settings of every client. They come from
// the provider's command line, never from a Kubernetes object that a user
// can write, because they decide which identity the provider presents and
// where it sends its tokens.
type Settings struct {
	// BaseURL of the Anthropic API. Must be https, or http on a loopback
	// address for tests.
	BaseURL string

	// IdentityTokenFile is the projected service account token that the
	// provider exchanges for Anthropic access tokens.
	IdentityTokenFile string

	// HTTPClient sends every request. It must not follow redirects.
	HTTPClient *http.Client

	// Now returns the current time. Tests replace it.
	Now func() time.Time
}

// errRedirect refuses every redirect: following one would resend a bearer
// token or an identity token to wherever a response points.
var errRedirect = errors.New("refusing to follow a redirect from the Anthropic API")

// NewHTTPClient returns an HTTP client that times out after DefaultTimeout
// and never follows redirects.
func NewHTTPClient() *http.Client {
	return &http.Client{
		Timeout: DefaultTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errRedirect
		},
	}
}

// complete fills in the defaults of unset settings and checks the base URL.
func (s Settings) complete() (Settings, error) {
	if s.BaseURL == "" {
		s.BaseURL = DefaultBaseURL
	}
	s.BaseURL = strings.TrimRight(s.BaseURL, "/")
	if s.IdentityTokenFile == "" {
		s.IdentityTokenFile = DefaultIdentityTokenFile
	}
	if s.HTTPClient == nil {
		s.HTTPClient = NewHTTPClient()
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	if err := config.RequireSecureTokenEndpoint(s.BaseURL); err != nil {
		return s, errors.New("the Anthropic API base URL must use https")
	}
	u, err := url.Parse(s.BaseURL)
	if err != nil || u.Host == "" {
		return s, errors.New("the Anthropic API base URL is not a valid URL")
	}
	return s, nil
}

// A Pool holds one client per ClusterProviderConfig, so that each keeps its
// access token across reconciles instead of exchanging a new identity token
// every time.
type Pool struct {
	settings Settings

	mu      sync.Mutex
	clients map[string]*Client
	// ledgers holds one identity token ledger per organization ID.
	ledgers map[string]*ledger
}

// NewPool returns a pool of clients with the given settings.
func NewPool(s Settings) (*Pool, error) {
	s, err := s.complete()
	if err != nil {
		return nil, err
	}
	return &Pool{settings: s, clients: map[string]*Client{}, ledgers: map[string]*ledger{}}, nil
}

// Client returns the client of the named ClusterProviderConfig. It reuses
// the client, and with it the cached access token, while the federation
// settings stay the same.
func (p *Pool) Client(name string, fed Federation) *Client {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.clients[name]; ok && c.fed == fed {
		return c
	}
	l, ok := p.ledgers[fed.OrganizationID]
	if !ok {
		l = &ledger{}
		p.ledgers[fed.OrganizationID] = l
	}
	c := newClient(p.settings, fed, newTokenSource(p.settings, fed, l))
	p.clients[name] = c
	return c
}

// A Client calls the Anthropic Admin API for one organization.
type Client struct {
	api    sdk.Client
	fed    Federation
	tokens *TokenSource
	base   *url.URL

	mu    sync.Mutex
	orgID string
}

// newClient returns a client that authenticates with tokens. The settings
// must be complete.
func newClient(s Settings, fed Federation, tokens *TokenSource) *Client {
	base, _ := url.Parse(s.BaseURL) //nolint:errcheck // complete checked it.
	c := &Client{fed: fed, tokens: tokens, base: base}
	c.api = sdk.NewClient(
		// Read nothing from the environment: no API key, base URL, profile
		// or federation settings other than the ones given here.
		option.WithoutEnvironmentDefaults(),
		option.WithBaseURL(s.BaseURL+"/"),
		option.WithHTTPClient(s.HTTPClient),
		option.WithHeader("User-Agent", userAgent()),
		// The managed reconciler retries with a backoff. A retry inside
		// the SDK could repeat a create whose response was lost.
		option.WithMaxRetries(0),
		option.WithMiddleware(c.authorize),
	)
	return c
}

// authorize adds the access token to a request for the Anthropic API.
func (c *Client) authorize(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	if req.URL.Scheme != c.base.Scheme || req.URL.Host != c.base.Host {
		return nil, errors.New("refusing to send an access token outside the Anthropic API")
	}
	token, err := c.tokens.Token(req.Context())
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	// The Admin API accepts OAuth bearer tokens only with this beta.
	switch beta := req.Header.Get("anthropic-beta"); {
	case beta == "":
		req.Header.Set("anthropic-beta", config.OAuthAPIBetaHeader)
	case !strings.Contains(beta, config.OAuthAPIBetaHeader):
		req.Header.Set("anthropic-beta", beta+","+config.OAuthAPIBetaHeader)
	}
	resp, err := next(req)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		// Anthropic no longer accepts the token. Drop it so that the next
		// request exchanges a fresh identity token, if there is one.
		c.tokens.Invalidate(token)
	}
	return resp, err
}

// FederationRuleID returns the ID of the federation rule the client signs in
// with.
func (c *Client) FederationRuleID() string {
	return c.fed.FederationRuleID
}

// OrganizationID returns the ID of the organization the client manages, as
// Anthropic reports it.
func (c *Client) OrganizationID(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.orgID != "" {
		return c.orgID, nil
	}
	org, err := c.api.Organization.Get(ctx)
	if err != nil {
		return "", wrap(err)
	}
	c.orgID = org.ID
	return c.orgID, nil
}
