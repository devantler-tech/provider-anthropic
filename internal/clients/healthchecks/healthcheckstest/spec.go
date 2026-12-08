// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package healthcheckstest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
)

// A field validates one key of a create or update body, as the Spec model of
// hc/api/views.py does, and applies it to a check.
type field struct {
	key string
	set func(c *Check, v any) error
}

// fields are the keys applied in order. timeout, schedule and channels are
// handled after them, as _update does.
var fields = []field{
	{"name", text(100, func(c *Check, v string) { c.Name = v })},
	{"slug", slug},
	{"tags", text(500, func(c *Check, v string) { c.Tags = v })},
	{"desc", text(10000, func(c *Check, v string) { c.Desc = v })},
	{"grace", seconds(func(c *Check, v int64) { c.Grace = v })},
	{"tz", tz},
	{"manual_resume", boolean(func(c *Check, v bool) { c.ManualResume = v })},
	{"methods", methods},
	{"start_kw", text(200, func(c *Check, v string) { c.StartKw = v })},
	{"success_kw", text(200, func(c *Check, v string) { c.SuccessKw = v })},
	{"failure_kw", text(200, func(c *Check, v string) { c.FailureKw = v })},
	{"filter_subject", boolean(func(c *Check, v bool) { c.FilterSubject = v })},
	{"filter_body", boolean(func(c *Check, v bool) { c.FilterBody = v })},
	{"filter_http_body", boolean(func(c *Check, v bool) { c.FilterHTTPBody = v })},
	{"filter_default_fail", boolean(func(c *Check, v bool) { c.FilterDefaultFail = v })},
}

var errType = errors.New("has the wrong type")

func text(maxLen int, set func(*Check, string)) func(*Check, any) error {
	return func(c *Check, v any) error {
		s, ok := v.(string)
		if !ok {
			return errType
		}
		if len([]rune(s)) > maxLen {
			return fmt.Errorf("should have at most %d characters", maxLen)
		}
		set(c, s)
		return nil
	}
}

var slugPattern = regexp.MustCompile(`^[a-z0-9-_]*$`)

func slug(c *Check, v any) error {
	s, ok := v.(string)
	if !ok {
		return errType
	}
	if len(s) > 100 || !slugPattern.MatchString(s) {
		return errors.New("should match ^[a-z0-9-_]*$ and have at most 100 characters")
	}
	c.Slug = s
	return nil
}

func seconds(set func(*Check, int64)) func(*Check, any) error {
	return func(c *Check, v any) error {
		f, ok := v.(float64)
		if !ok || f != math.Trunc(f) {
			return errType
		}
		if f < 60 || f > 31536000 {
			return errors.New("should be between 60 and 31536000")
		}
		set(c, int64(f))
		return nil
	}
}

func boolean(set func(*Check, bool)) func(*Check, any) error {
	return func(c *Check, v any) error {
		b, ok := v.(bool)
		if !ok {
			return errType
		}
		set(c, b)
		return nil
	}
}

func methods(c *Check, v any) error {
	s, ok := v.(string)
	if !ok || (s != "" && s != "POST") {
		return errors.New(`should be "" or "POST"`)
	}
	c.Methods = s
	return nil
}

// timezones are the time zones the fake knows, with check_tz's mapping of
// legacy names to canonical ones.
var timezones = map[string]string{
	"UTC":               "UTC",
	"Europe/Copenhagen": "Europe/Copenhagen",
	"Europe/Kyiv":       "Europe/Kyiv",
	"Europe/Kiev":       "Europe/Kyiv",
	"America/New_York":  "America/New_York",
}

func tz(c *Check, v any) error {
	s, ok := v.(string)
	if !ok {
		return errType
	}
	canonical, ok := timezones[s]
	if !ok {
		return errors.New("is not a known time zone")
	}
	c.TZ = canonical
	return nil
}

var (
	cronField  = regexp.MustCompile(`^[0-9*/,-]+$`)
	onCalendar = map[string]bool{"minutely": true, "hourly": true, "daily": true, "weekly": true, "monthly": true, "yearly": true}
)

// validSchedule accepts a five-field cron expression or an OnCalendar
// shorthand; the real check_schedule parses both in full.
func validSchedule(s string) bool {
	parts := strings.Fields(s)
	if len(parts) != 5 {
		return onCalendar[s]
	}
	for _, p := range parts {
		if !cronField.MatchString(p) {
			return false
		}
	}
	return true
}

// apply validates body and applies it to c, in the order of _update: every
// field, the kind, and the integrations, which are resolved before anything
// is saved. On an error c may be half changed, so callers apply to a copy.
func (s *Server) apply(c *Check, body map[string]any) error {
	for _, f := range fields {
		v, ok := body[f.key]
		if !ok {
			continue
		}
		if err := f.set(c, v); err != nil {
			return fmt.Errorf("json validation error: %s %w", f.key, err)
		}
	}
	if err := applyKind(c, body); err != nil {
		return err
	}
	return s.applyChannels(c, body)
}

// applyKind mirrors Spec.kind(): a schedule makes a cron check, and a timeout
// without a schedule makes a simple check. A timeout sent with a schedule is
// validated and ignored.
func applyKind(c *Check, body map[string]any) error {
	timeout := c.Timeout
	if v, ok := body["timeout"]; ok {
		if err := seconds(func(_ *Check, t int64) { timeout = t })(c, v); err != nil {
			return fmt.Errorf("json validation error: timeout %w", err)
		}
	}
	if v, ok := body["schedule"]; ok {
		sched, isString := v.(string)
		if !isString || len(sched) > 100 || !validSchedule(sched) {
			return errors.New("json validation error: schedule is not a valid cron or OnCalendar expression")
		}
		c.Kind, c.Schedule = KindCron, sched
		return nil
	}
	if _, ok := body["timeout"]; ok {
		c.Kind, c.Timeout = KindSimple, timeout
	}
	return nil
}

// applyChannels mirrors the channels handling of _update: "*" assigns every
// integration, "" none, and otherwise each comma-separated item must be the
// id or the exact name of exactly one integration.
func (s *Server) applyChannels(c *Check, body map[string]any) error {
	v, ok := body["channels"]
	if !ok {
		return nil
	}
	spec, ok := v.(string)
	if !ok {
		return errors.New("json validation error: channels has the wrong type")
	}
	var ids []string
	switch spec {
	case "*":
		for _, ch := range s.Channels {
			ids = append(ids, ch.ID)
		}
	case "":
	default:
		for _, item := range strings.Split(spec, ",") {
			id, err := s.channelID(item)
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
	}
	c.Channels = ids
	return nil
}

func (s *Server) channelID(item string) (string, error) {
	if item == "" {
		return "", errors.New("empty channel identifier")
	}
	var matches []string
	for _, ch := range s.Channels {
		if ch.ID == item || ch.Name == item {
			matches = append(matches, ch.ID)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("invalid channel identifier: %s", item)
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("non-unique channel identifier: %s", item)
	}
}

type bodyKey struct{}

func withBody(ctx context.Context, body map[string]any) context.Context {
	return context.WithValue(ctx, bodyKey{}, body)
}

func bodyFrom(ctx context.Context) map[string]any {
	b, _ := ctx.Value(bodyKey{}).(map[string]any)
	return b
}
