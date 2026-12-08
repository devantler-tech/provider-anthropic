// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package anthropic

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/config"
)

// ID prefixes of the Anthropic objects the provider deals with.
const (
	WorkspaceIDPrefix        = "wrkspc_"
	ServiceAccountIDPrefix   = "svac_"
	FederationIssuerIDPrefix = "fdis_"
	FederationRuleIDPrefix   = "fdrl_"
)

// Keys of the federation settings in a ClusterProviderConfig's Secret.
const (
	KeyOrganizationID   = "organizationId"
	KeyFederationRuleID = "federationRuleId"
	KeyServiceAccountID = "serviceAccountId"
	KeyWorkspaceID      = "workspaceId"
)

// settingKeys are the only keys a federation settings Secret may hold.
var settingKeys = []string{KeyOrganizationID, KeyFederationRuleID, KeyServiceAccountID, KeyWorkspaceID}

// Federation holds the settings of one ClusterProviderConfig's token
// exchange: which organization and federation rule the provider's identity
// token is exchanged under, and optionally the service account and workspace
// to check and scope the token to. None of them is a secret. The identity
// token path and the API base URL are deliberately not among them: they
// are provider settings, so that a Secret writer cannot make the provider
// present another identity or send its tokens elsewhere.
type Federation struct {
	OrganizationID   string `json:"organizationId"`
	FederationRuleID string `json:"federationRuleId"`
	ServiceAccountID string `json:"serviceAccountId,omitempty"`
	WorkspaceID      string `json:"workspaceId,omitempty"`
}

// ParseFederation reads the federation settings from a Secret's data. With a
// key, the settings are one JSON object under that key; without one, each
// setting is a key of its own. Unknown settings are an error.
func ParseFederation(data map[string][]byte, key string) (Federation, error) {
	var f Federation
	if key != "" {
		raw, ok := data[key]
		if !ok {
			return f, fmt.Errorf("the Secret has no key %q", key)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&f); err != nil {
			return Federation{}, fmt.Errorf("the federation settings under %q are not a JSON object of %s: %w", key, strings.Join(settingKeys, ", "), jsonError(err))
		}
		if dec.Decode(&struct{}{}) != io.EOF {
			return Federation{}, fmt.Errorf("the federation settings under %q hold more than one JSON value", key)
		}
	} else {
		for k := range data {
			if !slices.Contains(settingKeys, k) {
				return f, fmt.Errorf("the Secret holds the unknown key %q; the federation settings are %s", k, strings.Join(settingKeys, ", "))
			}
		}
		f = Federation{
			OrganizationID:   string(data[KeyOrganizationID]),
			FederationRuleID: string(data[KeyFederationRuleID]),
			ServiceAccountID: string(data[KeyServiceAccountID]),
			WorkspaceID:      string(data[KeyWorkspaceID]),
		}
	}
	f.OrganizationID = strings.TrimSpace(f.OrganizationID)
	f.FederationRuleID = strings.TrimSpace(f.FederationRuleID)
	f.ServiceAccountID = strings.TrimSpace(f.ServiceAccountID)
	f.WorkspaceID = strings.TrimSpace(f.WorkspaceID)
	return f, f.validate()
}

// jsonError drops the part of a JSON decoding error that could quote the
// input.
func jsonError(err error) error {
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return fmt.Errorf("invalid JSON at offset %d", syntaxErr.Offset)
	}
	return err
}

// validate checks that the settings are complete and well-formed.
func (f Federation) validate() error {
	switch {
	case f.OrganizationID == "":
		return fmt.Errorf("the federation settings need %s", KeyOrganizationID)
	case strings.ContainsAny(f.OrganizationID, " \t\r\n"):
		return fmt.Errorf("%s must not contain whitespace", KeyOrganizationID)
	case !strings.HasPrefix(f.FederationRuleID, FederationRuleIDPrefix):
		return fmt.Errorf("the federation settings need %s, a federation rule ID (%s...)", KeyFederationRuleID, FederationRuleIDPrefix)
	case f.ServiceAccountID != "" && !strings.HasPrefix(f.ServiceAccountID, ServiceAccountIDPrefix):
		return fmt.Errorf("%s must be a service account ID (%s...)", KeyServiceAccountID, ServiceAccountIDPrefix)
	case f.WorkspaceID != "" && !strings.HasPrefix(f.WorkspaceID, WorkspaceIDPrefix):
		return fmt.Errorf("%s must be a workspace ID (%s...)", KeyWorkspaceID, WorkspaceIDPrefix)
	}
	return nil
}

const (
	// refreshMargin is how long before its expiry an access token is
	// replaced.
	refreshMargin = 2 * time.Minute

	// minRemaining is how long an access token must still be valid to be
	// used while a new one cannot be had.
	minRemaining = 10 * time.Second

	// unknownLifetime is assumed when the exchange does not say how long
	// the access token lives.
	unknownLifetime = 5 * time.Minute

	// maxIdentityTokenBytes is the largest assertion Anthropic accepts.
	maxIdentityTokenBytes = 16 << 10
)

// A ledger remembers the last identity token that was presented to one
// Anthropic organization. Every client of that organization shares it,
// because they all read the same identity token file, and Anthropic accepts
// a token that carries a jti claim only once per issuer, and issuers belong
// to one organization. Its lock also serializes the exchanges.
type ledger struct {
	mu   sync.Mutex
	last [sha256.Size]byte
	used bool
}

// A TokenSource hands out the access token of one ClusterProviderConfig. It
// exchanges the identity token only when it has no access token that is
// valid for longer than refreshMargin, re-reads the identity token file for
// every exchange, and never presents the same identity token twice.
type TokenSource struct {
	settings Settings
	fed      Federation
	ledger   *ledger

	mu     sync.Mutex
	token  string
	expiry time.Time
}

// NewTokenSource returns a token source for fed. The settings must have been
// completed by NewPool; tests that build a source directly pass complete
// settings.
func NewTokenSource(s Settings, fed Federation) *TokenSource {
	return newTokenSource(s, fed, &ledger{})
}

func newTokenSource(s Settings, fed Federation, l *ledger) *TokenSource {
	return &TokenSource{settings: s, fed: fed, ledger: l}
}

// Token returns an access token for the Anthropic API.
func (s *TokenSource) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.token != "" && s.settings.Now().Before(s.expiry.Add(-refreshMargin)) {
		return s.token, nil
	}

	s.ledger.mu.Lock()
	defer s.ledger.mu.Unlock()

	assertion, err := s.readIdentityToken()
	if err != nil {
		return s.stale(err)
	}
	sum := sha256.Sum256([]byte(assertion))
	if s.ledger.used && sum == s.ledger.last {
		return s.stale(ErrIdentityTokenNotRotated)
	}

	creds, err := config.ExchangeFederationAssertion(ctx, config.FederationExchangeParams{
		Assertion:        assertion,
		FederationRuleID: s.fed.FederationRuleID,
		OrganizationID:   s.fed.OrganizationID,
		ServiceAccountID: s.fed.ServiceAccountID,
		WorkspaceID:      s.fed.WorkspaceID,
		BaseURL:          s.settings.BaseURL,
		HTTPClient:       s.settings.HTTPClient,
		UserAgent:        userAgent(),
	})
	if err != nil {
		if consumed(err) {
			s.ledger.last, s.ledger.used = sum, true
		}
		return s.stale(exchangeError(err))
	}
	s.ledger.last, s.ledger.used = sum, true

	now := s.settings.Now()
	s.token = creds.AccessToken
	s.expiry = now.Add(unknownLifetime)
	if creds.ExpiresAt != nil {
		// The SDK measures the lifetime against the wall clock.
		s.expiry = now.Add(time.Until(*creds.ExpiresAt))
	}
	return s.token, nil
}

// consumed reports whether a failed exchange may have used up its identity
// token. When Anthropic answered, it may have recorded the token's jti, and
// presenting it again would only be refused as a replay. A server error or a
// rate limit refuses the request before the token is looked at.
func consumed(err error) bool {
	var fe *config.FederationExchangeError
	return errors.As(err, &fe) && fe.StatusCode < http.StatusInternalServerError && fe.StatusCode != http.StatusTooManyRequests
}

// stale returns the current access token while it is still usable, and err
// otherwise.
func (s *TokenSource) stale(err error) (string, error) {
	if s.token != "" && s.settings.Now().Before(s.expiry.Add(-minRemaining)) {
		return s.token, nil
	}
	s.token, s.expiry = "", time.Time{}
	return "", err
}

// Invalidate drops token if it is the current access token, because
// Anthropic refused it.
func (s *TokenSource) Invalidate(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token == token {
		s.token, s.expiry = "", time.Time{}
	}
}

// readIdentityToken reads the provider pod's identity token.
func (s *TokenSource) readIdentityToken() (string, error) {
	f, err := os.Open(s.settings.IdentityTokenFile)
	if err != nil {
		// The path is a provider setting, not a secret, and saying which
		// file is missing is what makes the error actionable.
		return "", fmt.Errorf("cannot read the provider's identity token: %w", err)
	}
	defer f.Close() //nolint:errcheck // Read-only file.
	raw, err := io.ReadAll(io.LimitReader(f, maxIdentityTokenBytes+1))
	if err != nil {
		return "", fmt.Errorf("cannot read the provider's identity token: %w", err)
	}
	if len(raw) > maxIdentityTokenBytes {
		return "", errors.New("the provider's identity token is larger than the 16 KiB Anthropic accepts")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", errors.New("the provider's identity token file is empty")
	}
	return token, nil
}
