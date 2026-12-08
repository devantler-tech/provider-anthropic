// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package healthchecks is a small client for the parts of the Healthchecks.io
// Management API v3 that the provider manages: checks, and the integrations
// (channels) a check notifies.
package healthchecks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/devantler-tech/provider-healthchecks/internal/version"
)

// DefaultBaseURL is the hosted Healthchecks.io service.
const DefaultBaseURL = "https://healthchecks.io"

// DefaultTimeout bounds every HTTP request the client makes, including the
// time spent reading the response body.
const DefaultTimeout = 30 * time.Second

// maxResponseBytes bounds how much of a response body the client reads. A
// longer response is an error rather than silently cut short.
const maxResponseBytes = 4 << 20

// maxErrorMessageBytes bounds the part of a response body an error carries.
const maxErrorMessageBytes = 200

// apiKeyHeader is the header that carries the project API key.
const apiKeyHeader = "X-Api-Key" //nolint:gosec // A header name, not a credential.

// ErrNotFound reports that the requested Healthchecks object does not exist.
var ErrNotFound = errors.New("not found in Healthchecks")

// ErrUnauthorized reports that Healthchecks rejected the API key.
var ErrUnauthorized = errors.New("healthchecks rejected the API key")

// ErrRateLimited reports that Healthchecks answered HTTP 429. The request may
// be repeated later; the managed reconciler retries with a backoff.
var ErrRateLimited = errors.New("healthchecks rate limit reached")

// ErrReadOnlyKey reports that the API key is a read-only key. Healthchecks
// answers a read-only key without the check's UUID, ping URL and
// integrations, so the provider cannot manage checks with one.
var ErrReadOnlyKey = errors.New("the API key is read-only; the provider needs a read-write API key of the project")

// errRedirect refuses every redirect, with or without a Location. Following
// one would resend the API key to wherever Healthchecks or a proxy points,
// and would turn the redirect's empty body into "not found".
var errRedirect = errors.New("healthchecks answered with a redirect, which the provider never follows; set the credentials baseURL to the address Healthchecks serves directly")

// dropLocation removes the Location of every redirect before the HTTP client
// reads it, so the client neither follows nor parses one and do refuses it.
// Go's client quotes a Location it cannot parse in its error, and that
// Location could hold a check's UUID.
type dropLocation struct{ next http.RoundTripper }

func (t dropLocation) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if resp != nil && resp.StatusCode >= http.StatusMultipleChoices && resp.StatusCode < http.StatusBadRequest {
		resp.Header.Del("Location")
	}
	return resp, err
}

// ErrInvalidUUID reports an id that is not a UUID. Healthchecks routes check
// URLs by UUID and answers anything else with HTTP 404, which would read as
// "the check is gone", so the client refuses to send it.
var ErrInvalidUUID = errors.New("not a Healthchecks check UUID")

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// IsUUID reports whether s has the form of a UUID, the form of every check
// and integration id.
func IsUUID(s string) bool {
	return uuidPattern.MatchString(s)
}

// IsNotFound reports whether err means that the Healthchecks object does not
// exist.
func IsNotFound(err error) bool {
	return errors.Is(err, ErrNotFound)
}

// IsRateLimited reports whether err is Healthchecks' HTTP 429.
func IsRateLimited(err error) bool {
	return errors.Is(err, ErrRateLimited)
}

// An APIError is a response with an HTTP error status from Healthchecks.
type APIError struct {
	StatusCode int
	Message    string
	// RetryAfter is the Retry-After header of a 429 answer, if any.
	RetryAfter string
}

func (e *APIError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "healthchecks API answered HTTP %d", e.StatusCode)
	switch e.StatusCode {
	case http.StatusUnauthorized:
		b.WriteString(": the API key in the provider credentials was rejected; it must be a read-write API key of the project")
	case http.StatusForbidden:
		b.WriteString(": the request is not allowed for this API key, for example the check belongs to another project or the project's check limit is reached")
	case http.StatusTooManyRequests:
		b.WriteString(": rate limit reached (about 100 requests per minute); the provider retries later")
		if e.RetryAfter != "" {
			fmt.Fprintf(&b, " (Retry-After: %s)", e.RetryAfter)
		}
	}
	if e.Message != "" {
		fmt.Fprintf(&b, ": %s", e.Message)
	}
	return b.String()
}

// Is lets errors.Is match ErrNotFound, ErrUnauthorized and ErrRateLimited.
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrNotFound:
		return e.StatusCode == http.StatusNotFound
	case ErrUnauthorized:
		return e.StatusCode == http.StatusUnauthorized
	case ErrRateLimited:
		return e.StatusCode == http.StatusTooManyRequests
	}
	return false
}

// Credentials are the contents of the ProviderConfig credentials: a
// read-write API key of one Healthchecks project, and the base URL of a
// self-hosted Healthchecks, which defaults to DefaultBaseURL.
type Credentials struct {
	APIKey  string `json:"apiKey"`
	BaseURL string `json:"baseURL,omitempty"`
}

// ParseCredentials parses and validates credentials in their JSON form,
// {"apiKey": "...", "baseURL": "..."}. Unknown keys are rejected so that a
// misspelt key fails loudly. The key never appears in an error.
func ParseCredentials(data []byte) (Credentials, error) {
	var c Credentials
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		// The decoder's message can quote the input, so it is not wrapped.
		return Credentials{}, errors.New("credentials must be a JSON object with the key apiKey and the optional key baseURL")
	}
	if c.BaseURL == "" {
		c.BaseURL = DefaultBaseURL
	}
	if _, err := parseURL(c.BaseURL); err != nil {
		return Credentials{}, err
	}
	if strings.TrimSpace(c.APIKey) == "" {
		return Credentials{}, errors.New("credentials apiKey must not be empty")
	}
	return c, nil
}

// parseURL accepts an https URL, and a plain http one only for a host inside
// the cluster: localhost, or a Service name ending in .svc or
// .svc.cluster.local. Anywhere else the API key would cross networks
// unencrypted.
func parseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("credentials baseURL must be an absolute https URL, or http for a Service inside the cluster")
	}
	if u.Scheme == "http" && !clusterLocal(u.Hostname()) {
		return nil, fmt.Errorf("credentials baseURL must use https: plain http is allowed only for localhost or a Service inside the cluster (a host ending in .svc or .svc.cluster.local), and %q is not one", u.Hostname())
	}
	return u, nil
}

// clusterLocal reports whether host is localhost or the name of a Service
// inside the cluster. An IP address never is: it can name any host. Neither
// is any other single-label name: the resolver tries it with the node's
// search domains too, which can lead outside the cluster.
func clusterLocal(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" || net.ParseIP(host) != nil {
		return false
	}
	return host == "localhost" || strings.HasSuffix(host, ".svc") || strings.HasSuffix(host, ".svc.cluster.local")
}

// A Client talks to one Healthchecks project with one API key.
type Client struct {
	base   *url.URL
	apiKey string
	http   *http.Client
}

// An Option configures a Client.
type Option func(*Client)

// WithHTTPClient replaces the HTTP client, for example to change the timeout.
// The client still refuses every redirect, whatever h's CheckRedirect says,
// because it removes the Location of every redirect h's Transport returns.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) { c.http = h }
}

// New returns a Client for the supplied credentials. It does not contact
// Healthchecks.
func New(creds Credentials, opts ...Option) (*Client, error) {
	raw := creds.BaseURL
	if raw == "" {
		raw = DefaultBaseURL
	}
	base, err := parseURL(raw)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(creds.APIKey) == "" {
		return nil, errors.New("credentials apiKey must not be empty")
	}
	c := &Client{
		base:   base,
		apiKey: creds.APIKey,
		http:   &http.Client{Timeout: DefaultTimeout},
	}
	for _, o := range opts {
		o(c)
	}
	h := *c.http
	if h.Transport == nil {
		h.Transport = http.DefaultTransport
	}
	h.Transport = dropLocation{next: h.Transport}
	c.http = &h
	return c, nil
}

// endpoint returns the URL of an API v3 route. Healthchecks routes are exact
// about their trailing slash and answer the other form with a redirect, so a
// collection route passes trailingSlash.
func (c *Client) endpoint(query url.Values, trailingSlash bool, segments ...string) string {
	escaped := make([]string, 0, len(segments)+2)
	escaped = append(escaped, "api", "v3")
	for _, s := range segments {
		escaped = append(escaped, url.PathEscape(s))
	}
	u := c.base.JoinPath(escaped...)
	if trailingSlash {
		u.Path += "/"
	}
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	return u.String()
}

// newRequest returns an authenticated request with in, if any, as its JSON
// body. The API key travels in the X-Api-Key header only, never in a URL or a
// body, so it cannot reach a log line or an error.
func (c *Client) newRequest(ctx context.Context, method, target string, in any) (*http.Request, error) {
	var reader io.Reader
	if in != nil {
		body, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, withoutPath(err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "provider-healthchecks/"+version.Version)
	req.Header.Set(apiKeyHeader, c.apiKey)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// do makes one authenticated request and returns the body of a successful
// response.
func (c *Client) do(ctx context.Context, method, target string, in any) ([]byte, error) {
	req, err := c.newRequest(ctx, method, target, in)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, withoutPath(err)
	}
	defer resp.Body.Close() //nolint:errcheck // Nothing useful to do with a close error after a full read.
	// dropLocation leaves every redirect without a Location, so none is followed.
	if resp.StatusCode >= http.StatusMultipleChoices && resp.StatusCode < http.StatusBadRequest {
		return nil, errRedirect
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read the response: %w", err)
	}
	if len(data) > maxResponseBytes {
		return nil, fmt.Errorf("the Healthchecks response is larger than %d bytes", maxResponseBytes)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		e := apiError(resp.StatusCode, data)
		// Healthchecks never repeats the key, but a proxy in between might.
		e.Message = strings.ReplaceAll(e.Message, c.apiKey, "[redacted]")
		e.RetryAfter = truncate(resp.Header.Get("Retry-After"), 50)
		return nil, e
	}
	return data, nil
}

// decode decodes a successful response. Healthchecks always answers with a
// JSON object, so an empty body is an error rather than proof of anything.
func decode(data []byte, out any) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return errors.New("healthchecks answered with an empty body where it always sends JSON; check that the credentials baseURL points at Healthchecks itself")
	}
	if err := json.Unmarshal(trimmed, out); err != nil {
		return fmt.Errorf("cannot decode the Healthchecks response: %w", err)
	}
	return nil
}

// apiError reads Healthchecks' {"error": "..."} body, or the start of any
// other body.
func apiError(status int, data []byte) *APIError {
	var b struct {
		Error string `json:"error"`
	}
	msg := ""
	if err := json.Unmarshal(data, &b); err == nil {
		msg = b.Error
	}
	if msg == "" {
		msg = strings.TrimSpace(string(data))
	}
	return &APIError{StatusCode: status, Message: truncate(msg, maxErrorMessageBytes)}
}

// truncate cuts s to at most n bytes without splitting a character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// requireUUID returns id in lowercase. Healthchecks routes check URLs by a
// lowercase UUID only and answers an uppercase one with 404, which would read
// as "the check is gone".
func requireUUID(id string) (string, error) {
	if !IsUUID(id) {
		return "", fmt.Errorf("%q is %w", id, ErrInvalidUUID)
	}
	return strings.ToLower(id), nil
}

// withoutPath keeps only the scheme and host of the URL that a *url.Error
// repeats. A check's URL holds its UUID, which is also its ping URL, and the
// error reaches the managed resource's conditions and events.
func withoutPath(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		u, parseErr := url.Parse(urlErr.URL)
		if parseErr != nil {
			urlErr.URL = "[redacted]"
		} else {
			urlErr.URL = (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
		}
	}
	return err
}
