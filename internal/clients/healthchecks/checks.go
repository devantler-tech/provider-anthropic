// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package healthchecks

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// A Check is a Healthchecks check as the Management API v3 returns it to a
// read-write API key. A simple check has Timeout; a cron check has Schedule
// and TZ instead.
type Check struct {
	UUID              string  `json:"uuid"`
	Name              string  `json:"name"`
	Slug              string  `json:"slug"`
	Tags              string  `json:"tags"`
	Desc              string  `json:"desc"`
	Grace             int64   `json:"grace"`
	NPings            int64   `json:"n_pings"`
	Status            string  `json:"status"`
	Started           bool    `json:"started"`
	LastPing          *string `json:"last_ping"`
	NextPing          *string `json:"next_ping"`
	ManualResume      bool    `json:"manual_resume"`
	Methods           string  `json:"methods"`
	StartKw           string  `json:"start_kw"`
	SuccessKw         string  `json:"success_kw"`
	FailureKw         string  `json:"failure_kw"`
	FilterSubject     bool    `json:"filter_subject"`
	FilterBody        bool    `json:"filter_body"`
	FilterHTTPBody    bool    `json:"filter_http_body"`
	FilterDefaultFail bool    `json:"filter_default_fail"`
	PingURL           string  `json:"ping_url"`
	Channels          string  `json:"channels"`
	Timeout           *int64  `json:"timeout"`
	Schedule          *string `json:"schedule"`
	TZ                *string `json:"tz"`
}

// CheckInput is the body of a create or update request. A nil field is left
// out of the request: on create Healthchecks uses its default, on update it
// leaves the field unchanged. Tags, Channels and the keyword fields are in
// the API's own form; use JoinTags and JoinList. Sending Schedule makes the
// check a cron check; sending Timeout without Schedule makes it a simple
// check.
type CheckInput struct {
	Name              *string `json:"name,omitempty"`
	Slug              *string `json:"slug,omitempty"`
	Tags              *string `json:"tags,omitempty"`
	Desc              *string `json:"desc,omitempty"`
	Timeout           *int64  `json:"timeout,omitempty"`
	Grace             *int64  `json:"grace,omitempty"`
	Schedule          *string `json:"schedule,omitempty"`
	TZ                *string `json:"tz,omitempty"`
	ManualResume      *bool   `json:"manual_resume,omitempty"`
	Methods           *string `json:"methods,omitempty"`
	Channels          *string `json:"channels,omitempty"`
	StartKw           *string `json:"start_kw,omitempty"`
	SuccessKw         *string `json:"success_kw,omitempty"`
	FailureKw         *string `json:"failure_kw,omitempty"`
	FilterSubject     *bool   `json:"filter_subject,omitempty"`
	FilterBody        *bool   `json:"filter_body,omitempty"`
	FilterHTTPBody    *bool   `json:"filter_http_body,omitempty"`
	FilterDefaultFail *bool   `json:"filter_default_fail,omitempty"`
	// Unique names the fields by which create finds an existing check:
	// Healthchecks then updates that check and answers with it instead of
	// creating another. Update ignores it.
	Unique []string `json:"unique,omitempty"`
}

// A Channel is an integration of the project: an email address, a chat
// webhook and so on. The API can list integrations but not manage them.
type Channel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// decodeCheck decodes one check and refuses the answer to a read-only key,
// which leaves out the UUID, ping URL and integrations.
func decodeCheck(data []byte) (*Check, error) {
	c := &Check{}
	if err := decode(data, c); err != nil {
		return nil, err
	}
	if c.UUID == "" {
		return nil, ErrReadOnlyKey
	}
	return c, nil
}

// GetCheck returns the check with the supplied UUID
// (GET /api/v3/checks/<uuid>). A missing check is ErrNotFound.
func (c *Client) GetCheck(ctx context.Context, id string) (*Check, error) {
	id, err := requireUUID(id)
	if err != nil {
		return nil, err
	}
	data, err := c.do(ctx, http.MethodGet, c.endpoint(nil, false, "checks", id), nil)
	if err != nil {
		return nil, err
	}
	return decodeCheck(data)
}

// ListChecksOptions filter ListChecks.
type ListChecksOptions struct {
	// Slug keeps only checks with this slug.
	Slug string
	// Tags keeps only checks that have every one of these tags.
	Tags []string
}

// ListChecks returns the project's checks (GET /api/v3/checks/).
func (c *Client) ListChecks(ctx context.Context, o ListChecksOptions) ([]Check, error) {
	q := url.Values{}
	if o.Slug != "" {
		q.Set("slug", o.Slug)
	}
	for _, t := range o.Tags {
		q.Add("tag", t)
	}
	data, err := c.do(ctx, http.MethodGet, c.endpoint(q, true, "checks"), nil)
	if err != nil {
		return nil, err
	}
	var r struct {
		Checks []Check `json:"checks"`
	}
	if err := decode(data, &r); err != nil {
		return nil, err
	}
	for _, ch := range r.Checks {
		if ch.UUID == "" {
			return nil, ErrReadOnlyKey
		}
	}
	return r.Checks, nil
}

// CreateCheck creates a check (POST /api/v3/checks/), or, when in.Unique
// finds one, updates and returns that check. Healthchecks assigns the UUID.
func (c *Client) CreateCheck(ctx context.Context, in CheckInput) (*Check, error) {
	data, err := c.do(ctx, http.MethodPost, c.endpoint(nil, true, "checks"), in)
	if err != nil {
		return nil, err
	}
	return decodeCheck(data)
}

// UpdateCheck changes the fields of in that are set and leaves the rest
// unchanged (POST /api/v3/checks/<uuid>).
func (c *Client) UpdateCheck(ctx context.Context, id string, in CheckInput) (*Check, error) {
	id, err := requireUUID(id)
	if err != nil {
		return nil, err
	}
	data, err := c.do(ctx, http.MethodPost, c.endpoint(nil, false, "checks", id), in)
	if err != nil {
		return nil, err
	}
	return decodeCheck(data)
}

// DeleteCheck deletes a check (DELETE /api/v3/checks/<uuid>). A check that is
// already gone is not an error.
func (c *Client) DeleteCheck(ctx context.Context, id string) error {
	id, err := requireUUID(id)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodDelete, c.endpoint(nil, false, "checks", id), nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// ListChannels returns the project's integrations (GET /api/v3/channels/).
func (c *Client) ListChannels(ctx context.Context) ([]Channel, error) {
	data, err := c.do(ctx, http.MethodGet, c.endpoint(nil, true, "channels"), nil)
	if err != nil {
		return nil, err
	}
	var r struct {
		Channels []Channel `json:"channels"`
	}
	if err := decode(data, &r); err != nil {
		return nil, err
	}
	return r.Channels, nil
}

// ResolveChannels returns the ids of the integrations that refs name, sorted
// and without repeats. Each ref is an integration id or an exact integration
// name, as the API itself accepts them. A ref that names no integration, or
// that names more than one, is an error.
func ResolveChannels(channels []Channel, refs []string) ([]string, error) {
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		var matches []string
		for _, ch := range channels {
			if strings.EqualFold(ch.ID, ref) || ch.Name == ref {
				matches = append(matches, strings.ToLower(ch.ID))
			}
		}
		slices.Sort(matches)
		matches = slices.Compact(matches)
		switch len(matches) {
		case 0:
			return nil, fmt.Errorf("no integration of the project has the id or name %q", ref)
		case 1:
			out = append(out, matches[0])
		default:
			return nil, fmt.Errorf("%d integrations of the project match %q; refer to the one you mean by its id", len(matches), ref)
		}
	}
	return SortedSet(out), nil
}

// SplitTags returns the tags of Healthchecks' space-separated tags string.
func SplitTags(s string) []string {
	return strings.Fields(s)
}

// JoinTags returns tags in Healthchecks' space-separated form.
func JoinTags(tags []string) string {
	return strings.Join(tags, " ")
}

// SplitList returns the items of a comma-separated string, such as a check's
// integrations or keywords, trimmed and without empty items.
func SplitList(s string) []string {
	var out []string
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// JoinList returns items in Healthchecks' comma-separated form.
func JoinList(items []string) string {
	return strings.Join(items, ",")
}

// SortedSet returns the distinct items of s, sorted, as a new slice that is
// never nil.
func SortedSet(s []string) []string {
	out := append(make([]string, 0, len(s)), s...)
	slices.Sort(out)
	return slices.Compact(out)
}

// SameSet reports whether a and b hold the same items, ignoring order and
// repeats.
func SameSet(a, b []string) bool {
	return slices.Equal(SortedSet(a), SortedSet(b))
}
