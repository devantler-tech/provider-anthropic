// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package anthropic

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/config"
)

// maxErrorMessageBytes bounds the part of an Anthropic error message that an
// error carries into conditions and events.
const maxErrorMessageBytes = 200

// An APIError is an error response of the Anthropic API. It carries only
// what helps to act on it: never the request, its URL, its body or any
// header.
type APIError struct {
	StatusCode int
	// Type is the error type Anthropic reports, such as not_found_error.
	Type string
	// Message is Anthropic's explanation, truncated.
	Message   string
	RequestID string
}

// Error describes the error and how to act on it.
func (e *APIError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Anthropic API answered %d", e.StatusCode)
	if e.Type != "" {
		b.WriteString(" " + e.Type)
	}
	if e.Message != "" {
		b.WriteString(": " + e.Message)
	}
	if e.RequestID != "" {
		b.WriteString(" (request-id " + e.RequestID + ")")
	}
	if hint := hintFor(e.StatusCode); hint != "" && (e.StatusCode != http.StatusNotFound || e.missing()) {
		b.WriteString("; " + hint)
	}
	return b.String()
}

// missing reports whether Anthropic itself says that the object does not
// exist. A 404 without its error type proves nothing: a proxy sends one too.
func (e *APIError) missing() bool {
	return e.StatusCode == http.StatusNotFound && e.Type == "not_found_error"
}

// hintFor says what an error status usually means for this provider.
func hintFor(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "Anthropic rejected the request as invalid, or the object is archived"
	case http.StatusUnauthorized:
		return "Anthropic rejected the access token; check the ClusterProviderConfig's federation rule"
	case http.StatusForbidden:
		return "the access token is not allowed to do this; the federation rule of the ClusterProviderConfig must grant org:admin to an admin service account"
	case http.StatusNotFound:
		return "the object does not exist in the organization"
	case http.StatusConflict:
		return "the name is already taken in the organization"
	case http.StatusTooManyRequests:
		return "rate limited; the provider retries later"
	}
	return ""
}

// statusOf returns the HTTP status of an API error, or 0.
func statusOf(err error) int {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode
	}
	return 0
}

// IsNotFound reports whether err is Anthropic's own answer that the object
// does not exist.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.missing()
}

// IsConflict reports whether err is an HTTP 409 of the Anthropic API.
func IsConflict(err error) bool { return statusOf(err) == http.StatusConflict }

// IsBadRequest reports whether err is an HTTP 400 of the Anthropic API.
func IsBadRequest(err error) bool { return statusOf(err) == http.StatusBadRequest }

// IsUnauthorized reports whether err is an HTTP 401 of the Anthropic API.
func IsUnauthorized(err error) bool { return statusOf(err) == http.StatusUnauthorized }

// IsForbidden reports whether err is an HTTP 403 of the Anthropic API.
func IsForbidden(err error) bool { return statusOf(err) == http.StatusForbidden }

// A TokenExchangeError is a failed exchange of the provider's identity
// token for an access token. It carries no part of the request, and of the
// response only the status, the OAuth error code and the request ID.
type TokenExchangeError struct {
	StatusCode int
	// Code is the RFC 6749 error code, such as invalid_grant.
	Code      string
	RequestID string
}

// Error describes the failed exchange and how to act on it.
func (e *TokenExchangeError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Anthropic refused to exchange the provider's identity token (HTTP %d", e.StatusCode)
	if e.Code != "" {
		b.WriteString(", " + e.Code)
	}
	if e.RequestID != "" {
		b.WriteString(", request-id " + e.RequestID)
	}
	b.WriteString(")")
	switch {
	case e.StatusCode == http.StatusUnauthorized || e.StatusCode == http.StatusBadRequest:
		b.WriteString("; check organizationId and federationRuleId of the ClusterProviderConfig, and that the rule's issuer and match conditions accept the provider pod's service account token; the authentication history in the Claude Console names the reason")
	case e.StatusCode >= http.StatusInternalServerError:
		b.WriteString("; the provider retries later")
	}
	return b.String()
}

// ErrIdentityTokenNotRotated reports that the identity token file still
// holds a token that was already exchanged. Anthropic accepts a token that
// carries a jti claim only once, so the provider waits for the kubelet to
// rotate it.
var ErrIdentityTokenNotRotated = errors.New("the provider's identity token was already exchanged and the kubelet has not rotated it yet; the provider retries once it has")

// wrap turns an error of the SDK into one that is safe to put into
// conditions, events and logs.
func wrap(err error) error {
	if err == nil {
		return nil
	}
	var sdkErr *sdk.Error
	if errors.As(err, &sdkErr) {
		return apiError(sdkErr)
	}
	var tokenErr *TokenExchangeError
	if errors.As(err, &tokenErr) {
		return tokenErr
	}
	if errors.Is(err, ErrIdentityTokenNotRotated) {
		return ErrIdentityTokenNotRotated
	}
	return withoutPath(err)
}

// apiError keeps the safe parts of an SDK error. The SDK's own message
// repeats the request path and the whole response body.
func apiError(e *sdk.Error) *APIError {
	out := &APIError{StatusCode: e.StatusCode, RequestID: e.RequestID, Message: truncate(e.Message)}
	if t := string(e.Type()); t != "" {
		out.Type = t
	}
	return out
}

// exchangeError keeps the safe parts of a failed token exchange.
func exchangeError(err error) error {
	var fe *config.FederationExchangeError
	if !errors.As(err, &fe) {
		// A transport error repeats the token endpoint's URL, which is
		// not secret, but keep the same shape as every other error.
		return fmt.Errorf("cannot exchange the provider's identity token: %w", withoutPath(err))
	}
	out := &TokenExchangeError{StatusCode: fe.StatusCode, RequestID: fe.RequestID}
	// The body is untrusted: keep only an RFC 6749 error code that looks
	// like one.
	var body struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal([]byte(fe.Body), &body) == nil {
		var code string
		if json.Unmarshal(body.Error, &code) == nil && isErrorCode(code) {
			out.Code = code
		}
	}
	return out
}

// isErrorCode reports whether s looks like an OAuth error code.
func isErrorCode(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && r != '_' {
			return false
		}
	}
	return true
}

// withoutPath keeps only the scheme and host of the URL that a *url.Error
// repeats. A request URL can hold IDs and query parameters, and the error
// reaches the managed resource's conditions and events. It returns a new
// url.Error rather than err: a wrapper such as the SDK's token exchange
// error formatted its message, URL included, before it got here. An error
// whose URL has no path already, such as one exchangeError returned, is
// kept with its context.
func withoutPath(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}
	safe := "[redacted]"
	if u, parseErr := url.Parse(urlErr.URL); parseErr == nil {
		safe = (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
	}
	if urlErr.URL == safe {
		return err
	}
	return &url.Error{Op: urlErr.Op, URL: safe, Err: urlErr.Err}
}

// truncate shortens s to maxErrorMessageBytes without splitting a rune.
func truncate(s string) string {
	if len(s) <= maxErrorMessageBytes {
		return s
	}
	cut := maxErrorMessageBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}
