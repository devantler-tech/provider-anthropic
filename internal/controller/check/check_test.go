// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package check

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/google/go-cmp/cmp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/devantler-tech/provider-healthchecks/apis/v1alpha1"
	"github.com/devantler-tech/provider-healthchecks/internal/clients/healthchecks"
	"github.com/devantler-tech/provider-healthchecks/internal/clients/healthchecks/healthcheckstest"
)

const (
	checkID   = "00000000-0000-4000-8000-0000000000aa"
	missingID = "00000000-0000-4000-8000-0000000000ff"
	emailID   = "4ec5a071-2d08-4baa-898a-eb4eb3cd6941"
	phoneID   = "746a083e-f542-4554-be1a-707ce16d3acc"
	opsOneID  = "11111111-2d08-4baa-898a-eb4eb3cd6941"
	opsTwoID  = "22222222-2d08-4baa-898a-eb4eb3cd6941"
	pingURL   = healthcheckstest.PingEndpoint + checkID
	checks    = "/api/v3/checks/"
	every5    = "*/5 * * * *"
	phone     = "My Phone"
	email     = "My Work Email"
	slug      = "prod-heartbeat"
	nightly   = "0 3 * * *"
)

func newExternal(t *testing.T) (*healthcheckstest.Server, func() managed.TypedExternalClient[*v1alpha1.Check]) {
	t.Helper()
	s := healthcheckstest.New(t)
	s.Channels = []healthcheckstest.Channel{
		{ID: emailID, Name: email, Kind: "email"},
		{ID: phoneID, Name: phone, Kind: "sms"},
		{ID: opsOneID, Name: "Ops", Kind: "slack"},
		{ID: opsTwoID, Name: "Ops", Kind: "slack"},
	}
	c, err := healthchecks.New(healthchecks.Credentials{APIKey: healthcheckstest.APIKey, BaseURL: s.URL})
	if err != nil {
		t.Fatalf("healthchecks.New: %v", err)
	}
	// Each reconcile connects anew, so a test reconcile gets a new external.
	return s, func() managed.TypedExternalClient[*v1alpha1.Check] { return NewExternal(c, nil) }
}

// seed adds a simple check that matches fullSpec.
func seed(s *healthcheckstest.Server) *healthcheckstest.Check {
	c := healthcheckstest.NewCheck(checkID)
	c.Name, c.Slug, c.Tags, c.Desc = "Prod heartbeat", slug, "prod web", "Pings every 5 minutes"
	c.Timeout, c.Grace = 300, 300
	c.ManualResume, c.Methods = true, "POST"
	c.Channels = []string{phoneID, emailID}
	c.StartKw, c.SuccessKw, c.FailureKw = "start", "ok, done", "fail"
	c.FilterSubject, c.FilterHTTPBody = true, true
	c.Status, c.LastPing, c.NextPing, c.NPings = "up", "2026-12-07T10:00:00+00:00", "2026-12-07T10:05:00+00:00", 42
	s.Checks[checkID] = c
	return c
}

// cron turns a seeded check into a cron check.
func cron(c *healthcheckstest.Check) {
	c.Kind, c.Schedule, c.TZ = healthcheckstest.KindCron, every5, "UTC"
}

// fullSpec manages every field, with the values of seed in another order
// and the integrations by name and by id.
func fullSpec() v1alpha1.CheckParameters {
	return v1alpha1.CheckParameters{
		Name:              ptr.To("Prod heartbeat"),
		Slug:              ptr.To(slug),
		Tags:              &[]string{"web", "prod"},
		Description:       ptr.To("Pings every 5 minutes"),
		Timeout:           ptr.To[int64](300),
		Grace:             ptr.To[int64](300),
		ManualResume:      ptr.To(true),
		Methods:           ptr.To("POST"),
		Channels:          &[]string{email, phoneID},
		StartKeywords:     &[]string{"start"},
		SuccessKeywords:   &[]string{"done", "ok"},
		FailureKeywords:   &[]string{"fail"},
		FilterSubject:     ptr.To(true),
		FilterBody:        ptr.To(false),
		FilterHTTPBody:    ptr.To(true),
		FilterDefaultFail: ptr.To(false),
	}
}

func check(externalName string, p v1alpha1.CheckParameters) *v1alpha1.Check {
	cr := &v1alpha1.Check{ObjectMeta: metav1.ObjectMeta{Name: slug, Namespace: "default"}}
	cr.Spec.ForProvider = p
	if externalName != "" {
		meta.SetExternalName(cr, externalName)
	}
	return cr
}

// reconcile runs Observe and, when the check exists but differs, Update, as
// the managed reconciler does, each time with a new external. It returns the
// first observation.
func reconcile(t *testing.T, connect func() managed.TypedExternalClient[*v1alpha1.Check], cr *v1alpha1.Check) managed.ExternalObservation {
	t.Helper()
	e := connect()
	obs, err := e.Observe(context.Background(), cr)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if obs.ResourceExists && !obs.ResourceUpToDate {
		if _, err := e.Update(context.Background(), cr); err != nil {
			t.Fatalf("Update: %v", err)
		}
		again, err := connect().Observe(context.Background(), cr)
		if err != nil || !again.ResourceUpToDate {
			t.Fatalf("Observe after Update = %+v, %v, want up to date", again, err)
		}
	}
	return obs
}

func TestObserve(t *testing.T) {
	cases := map[string]struct {
		cr      *v1alpha1.Check
		want    managed.ExternalObservation
		wantErr string
	}{
		"NoExternalName": {
			cr:   check("", fullSpec()),
			want: managed.ExternalObservation{},
		},
		"ExternalNameNotUUID": {
			cr:      check(slug, fullSpec()),
			wantErr: `external name "prod-heartbeat" is not a Healthchecks check UUID`,
		},
		"NotFound": {
			cr:   check(missingID, fullSpec()),
			want: managed.ExternalObservation{},
		},
		"UpToDate": {
			cr:   check(checkID, fullSpec()),
			want: managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: true, ConnectionDetails: managed.ConnectionDetails{ConnectionKeyPingURL: []byte(pingURL)}},
		},
		"UppercaseExternalName": {
			cr:   check(strings.ToUpper(checkID), fullSpec()),
			want: managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: true, ConnectionDetails: managed.ConnectionDetails{ConnectionKeyPingURL: []byte(pingURL)}},
		},
		"UnknownChannelName": {
			cr:      check(checkID, func() v1alpha1.CheckParameters { p := fullSpec(); p.Channels = &[]string{"Pager"}; return p }()),
			wantErr: `no integration of the project has the id or name "Pager"`,
		},
		"AmbiguousChannelName": {
			cr:      check(checkID, func() v1alpha1.CheckParameters { p := fullSpec(); p.Channels = &[]string{"Ops"}; return p }()),
			wantErr: `2 integrations of the project match "Ops"; refer to the one you mean by its id`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, connect := newExternal(t)
			seed(s)

			got, err := connect().Observe(context.Background(), tc.cr)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Observe error = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Observe: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("Observe (-want +got):\n%s", diff)
			}
			if name == "NoExternalName" && len(s.Requests) != 0 {
				t.Errorf("requests = %v, want none", s.Requests)
			}
		})
	}
}

// TestObserveStatus proves what status.atProvider holds, and that no URL of
// the check, the ping URL above all, reaches anything a reader of the
// resource sees.
func TestObserveStatus(t *testing.T) {
	s, connect := newExternal(t)
	seed(s)
	cr := check(checkID, fullSpec())

	if _, err := connect().Observe(context.Background(), cr); err != nil {
		t.Fatalf("Observe: %v", err)
	}
	want := v1alpha1.CheckObservation{
		UUID:              checkID,
		Status:            "up",
		Started:           ptr.To(false),
		LastPing:          "2026-12-07T10:00:00+00:00",
		NextPing:          "2026-12-07T10:05:00+00:00",
		NPings:            ptr.To[int64](42),
		Name:              "Prod heartbeat",
		Slug:              slug,
		Tags:              []string{"prod", "web"},
		Description:       "Pings every 5 minutes",
		Timeout:           ptr.To[int64](300),
		Grace:             ptr.To[int64](300),
		ManualResume:      ptr.To(true),
		Methods:           "POST",
		Channels:          []string{emailID, phoneID},
		StartKeywords:     []string{"start"},
		SuccessKeywords:   []string{"ok", "done"},
		FailureKeywords:   []string{"fail"},
		FilterSubject:     ptr.To(true),
		FilterBody:        ptr.To(false),
		FilterHTTPBody:    ptr.To(true),
		FilterDefaultFail: ptr.To(false),
	}
	if diff := cmp.Diff(want, cr.Status.AtProvider); diff != "" {
		t.Errorf("status.atProvider (-want +got):\n%s", diff)
	}
	data, err := json.Marshal(cr)
	if err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{"hc-ping.com", "/api/v3/checks/" + checkID} {
		if strings.Contains(string(data), url) {
			t.Errorf("the resource holds a URL of the check (%s): %s", url, data)
		}
	}
}

// TestObserveRateLimited proves that HTTP 429 is an error to retry, never
// "the check does not exist", which would create a second check.
func TestObserveRateLimited(t *testing.T) {
	s, connect := newExternal(t)
	seed(s)
	s.RateLimited = 1

	obs, err := connect().Observe(context.Background(), check(checkID, fullSpec()))
	if !healthchecks.IsRateLimited(err) || obs.ResourceExists {
		t.Errorf("Observe while rate limited = %+v, %v, want a rate limit error", obs, err)
	}
}

// TestObserveWhileDeleting proves that a channel reference that no longer
// resolves does not stop a deletion: Observe still reports the check.
func TestObserveWhileDeleting(t *testing.T) {
	s, connect := newExternal(t)
	seed(s)
	p := fullSpec()
	p.Channels = &[]string{"Removed integration"}
	cr := check(checkID, p)
	now := metav1.Now()
	cr.SetDeletionTimestamp(&now)

	obs, err := connect().Observe(context.Background(), cr)
	if err != nil || !obs.ResourceExists {
		t.Fatalf("Observe while deleting = %+v, %v, want the check found", obs, err)
	}
	if got := len(s.RequestsMatching(http.MethodGet, "/api/v3/channels/")); got != 0 {
		t.Errorf("integration requests = %d, want none while deleting", got)
	}
}

// TestDrift proves that every managed field is compared, and that Update
// brings the check back in line with the spec.
func TestDrift(t *testing.T) {
	cases := map[string]struct {
		seed func(*healthcheckstest.Check)
		spec func(*v1alpha1.CheckParameters)
	}{
		"name":        {spec: func(p *v1alpha1.CheckParameters) { p.Name = ptr.To("Renamed") }},
		fieldSlug:     {spec: func(p *v1alpha1.CheckParameters) { p.Slug = ptr.To("renamed") }},
		"tags":        {spec: func(p *v1alpha1.CheckParameters) { p.Tags = &[]string{"prod"} }},
		"description": {spec: func(p *v1alpha1.CheckParameters) { p.Description = ptr.To("Other") }},
		"timeout":     {spec: func(p *v1alpha1.CheckParameters) { p.Timeout = ptr.To[int64](600) }},
		"schedule": {spec: func(p *v1alpha1.CheckParameters) {
			p.Timeout, p.Schedule = nil, ptr.To(nightly)
		}},
		"timezone": {seed: cron, spec: func(p *v1alpha1.CheckParameters) {
			p.Timeout, p.Schedule, p.Timezone = nil, ptr.To(every5), ptr.To("Europe/Copenhagen")
		}},
		"grace":           {spec: func(p *v1alpha1.CheckParameters) { p.Grace = ptr.To[int64](600) }},
		"manualResume":    {spec: func(p *v1alpha1.CheckParameters) { p.ManualResume = ptr.To(false) }},
		"methods":         {spec: func(p *v1alpha1.CheckParameters) { p.Methods = ptr.To("") }},
		fieldChannels:     {spec: func(p *v1alpha1.CheckParameters) { p.Channels = &[]string{phone} }},
		"startKeywords":   {spec: func(p *v1alpha1.CheckParameters) { p.StartKeywords = &[]string{"begin"} }},
		"successKeywords": {spec: func(p *v1alpha1.CheckParameters) { p.SuccessKeywords = &[]string{"ok"} }},
		"failureKeywords": {spec: func(p *v1alpha1.CheckParameters) { p.FailureKeywords = &[]string{} }},
		"filterSubject":   {spec: func(p *v1alpha1.CheckParameters) { p.FilterSubject = ptr.To(false) }},
		"filterBody":      {spec: func(p *v1alpha1.CheckParameters) { p.FilterBody = ptr.To(true) }},
		"filterHTTPBody":  {spec: func(p *v1alpha1.CheckParameters) { p.FilterHTTPBody = ptr.To(false) }},
		"filterDefaultFail": {spec: func(p *v1alpha1.CheckParameters) {
			p.FilterDefaultFail = ptr.To(true)
		}},
	}
	for field, tc := range cases {
		t.Run(field, func(t *testing.T) {
			s, connect := newExternal(t)
			c := seed(s)
			p := fullSpec()
			if tc.seed != nil {
				tc.seed(c)
				p.Timeout, p.Schedule = nil, ptr.To(every5)
			}
			tc.spec(&p)
			cr := check(checkID, p)

			obs := reconcile(t, connect, cr)
			if obs.ResourceUpToDate || obs.Diff != field {
				t.Errorf("first Observe = up to date %v, diff %q, want only %s to differ", obs.ResourceUpToDate, obs.Diff, field)
			}
		})
	}
}

func TestSwitchKind(t *testing.T) {
	t.Run("SimpleToCron", func(t *testing.T) {
		s, connect := newExternal(t)
		seed(s)
		p := fullSpec()
		p.Timeout, p.Schedule, p.Timezone = nil, ptr.To(nightly), ptr.To("Europe/Copenhagen")
		cr := check(checkID, p)

		reconcile(t, connect, cr)
		c := s.Checks[checkID]
		if c.Kind != healthcheckstest.KindCron || c.Schedule != nightly || c.TZ != "Europe/Copenhagen" {
			t.Errorf("check kind %s schedule %q tz %q, want a nightly cron check", c.Kind, c.Schedule, c.TZ)
		}
		if cr.Status.AtProvider.Timeout != nil || cr.Status.AtProvider.Schedule != nightly {
			t.Errorf("status = timeout %v schedule %q", cr.Status.AtProvider.Timeout, cr.Status.AtProvider.Schedule)
		}
	})
	t.Run("CronToSimple", func(t *testing.T) {
		s, connect := newExternal(t)
		cron(seed(s))
		p := fullSpec()
		p.Timeout = ptr.To[int64](900)
		cr := check(checkID, p)

		e := connect()
		if _, err := e.Observe(context.Background(), cr); err != nil {
			t.Fatalf("Observe: %v", err)
		}
		// The spec asks for a timeout, so it never gets the cron check's
		// schedule, which the CRD would refuse next to the timeout.
		if cr.Spec.ForProvider.Schedule != nil || cr.Spec.ForProvider.Timezone != nil {
			t.Errorf("spec schedule %v timezone %v, want them left unset", cr.Spec.ForProvider.Schedule, cr.Spec.ForProvider.Timezone)
		}
		s.ResetRequests()
		if _, err := e.Update(context.Background(), cr); err != nil {
			t.Fatalf("Update: %v", err)
		}
		update := s.RequestsMatching(http.MethodPost, checks+checkID)
		if len(update) != 1 || update[0].Body["timeout"] != 900.0 || update[0].Body["schedule"] != nil {
			t.Fatalf("update requests = %+v, want one with a timeout and no schedule", update)
		}
		if c := s.Checks[checkID]; c.Kind != healthcheckstest.KindSimple || c.Timeout != 900 {
			t.Errorf("check kind %s timeout %d, want a simple check with timeout 900", c.Kind, c.Timeout)
		}
		obs, err := connect().Observe(context.Background(), cr)
		if err != nil || !obs.ResourceUpToDate {
			t.Errorf("Observe after switching = %+v, %v, want up to date", obs, err)
		}
	})
}

func TestLateInitialize(t *testing.T) {
	cases := map[string]struct {
		seed func(*healthcheckstest.Check)
		spec v1alpha1.CheckParameters
		want func(*v1alpha1.CheckParameters)
	}{
		// The timeout, schedule, timezone and integrations are never
		// late-initialized, so a spec can switch the kind later and never
		// keeps the id of an integration someone deleted.
		"SimpleCheck": {
			want: func(*v1alpha1.CheckParameters) {},
		},
		"CronCheck": {
			seed: cron,
			want: func(*v1alpha1.CheckParameters) {},
		},
		"ScheduleWithoutTimezone": {
			seed: cron,
			spec: v1alpha1.CheckParameters{Schedule: ptr.To(every5)},
			want: func(p *v1alpha1.CheckParameters) { p.Schedule = ptr.To(every5) },
		},
		"TimeoutOnCronCheck": {
			seed: cron,
			spec: v1alpha1.CheckParameters{Timeout: ptr.To[int64](900)},
			want: func(p *v1alpha1.CheckParameters) { p.Timeout = ptr.To[int64](900) },
		},
		"SetFieldsAreKept": {
			spec: v1alpha1.CheckParameters{Name: ptr.To("Renamed"), Channels: &[]string{phone}},
			want: func(p *v1alpha1.CheckParameters) { p.Name, p.Channels = ptr.To("Renamed"), &[]string{phone} },
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, connect := newExternal(t)
			c := seed(s)
			if tc.seed != nil {
				tc.seed(c)
			}
			cr := check(checkID, tc.spec)

			obs, err := connect().Observe(context.Background(), cr)
			if err != nil || !obs.ResourceLateInitialized {
				t.Fatalf("Observe = %+v, %v, want the spec late-initialized", obs, err)
			}
			want := fullSpec()
			want.Tags = &[]string{"prod", "web"}
			want.Timeout, want.Channels = nil, nil
			want.SuccessKeywords = &[]string{"ok", "done"}
			tc.want(&want)
			if diff := cmp.Diff(want, cr.Spec.ForProvider); diff != "" {
				t.Errorf("late-initialized spec (-want +got):\n%s", diff)
			}

			// Late initialization is idempotent.
			again, err := connect().Observe(context.Background(), cr)
			if err != nil || again.ResourceLateInitialized {
				t.Errorf("second Observe = %+v, %v, want nothing more late-initialized", again, err)
			}
		})
	}
}

// TestLateInitializeEmptyLists proves that an empty list is late-initialized
// as [] rather than left unset, so it is saved and stays managed.
func TestLateInitializeEmptyLists(t *testing.T) {
	s, connect := newExternal(t)
	s.Checks[checkID] = healthcheckstest.NewCheck(checkID)
	cr := check(checkID, v1alpha1.CheckParameters{})

	if _, err := connect().Observe(context.Background(), cr); err != nil {
		t.Fatalf("Observe: %v", err)
	}
	data, err := json.Marshal(cr.Spec.ForProvider)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"tags":[]`, `"startKeywords":[]`, `"grace":3600`, `"methods":""`} {
		if !strings.Contains(string(data), key) {
			t.Errorf("late-initialized spec %s lacks %s", data, key)
		}
	}
	for _, key := range []string{"timeout", "schedule", "timezone", "channels"} {
		if strings.Contains(string(data), key) {
			t.Errorf("late-initialized spec %s has %s, which is never late-initialized", data, key)
		}
	}
}

func TestCreate(t *testing.T) {
	s, connect := newExternal(t)
	p := v1alpha1.CheckParameters{
		Slug:     ptr.To(slug),
		Timeout:  ptr.To[int64](300),
		Grace:    ptr.To[int64](300),
		Channels: &[]string{email, phone},
	}
	cr := check("", p)

	got, err := connect().Create(context.Background(), cr)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	id := meta.GetExternalName(cr)
	created, ok := s.Checks[id]
	if !ok {
		t.Fatalf("external name %q is not the UUID of a check in Healthchecks", id)
	}
	want := managed.ExternalCreation{ConnectionDetails: managed.ConnectionDetails{ConnectionKeyPingURL: []byte(healthcheckstest.PingEndpoint + id)}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Create (-want +got):\n%s", diff)
	}
	// Only the fields the spec sets are sent, the integrations as ids, and
	// the API's "unique" upsert on the slug.
	create := s.RequestsMatching(http.MethodPost, checks)
	wantBody := map[string]any{"slug": slug, "timeout": 300.0, "grace": 300.0, "channels": emailID + "," + phoneID, "unique": []any{"slug"}}
	if len(create) != 1 {
		t.Fatalf("create requests = %+v, want 1", create)
	}
	if diff := cmp.Diff(wantBody, create[0].Body); diff != "" {
		t.Errorf("create body (-want +got):\n%s", diff)
	}
	if created.Slug != slug || created.Timeout != 300 || len(created.Channels) != 2 {
		t.Errorf("created check = %+v", created)
	}

	obs, err := connect().Observe(context.Background(), cr)
	if err != nil || !obs.ResourceExists || !obs.ResourceUpToDate {
		t.Errorf("Observe after Create = %+v, %v, want existing and up to date", obs, err)
	}
}

// TestCreateRepeated proves that a create Healthchecks saved but whose answer
// was lost, repeated with the same slug, updates that check instead of adding
// a second one; and that without a slug no upsert is asked for, so an empty
// slug cannot match an unrelated check.
func TestCreateRepeated(t *testing.T) {
	t.Run("WithSlug", func(t *testing.T) {
		s, connect := newExternal(t)
		seed(s)
		p := fullSpec()
		p.Description = ptr.To("Changed")
		cr := check("", p)

		if _, err := connect().Create(context.Background(), cr); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if id := meta.GetExternalName(cr); id != checkID || len(s.Checks) != 1 {
			t.Fatalf("external name %q with %d checks, want %q and the one check", id, len(s.Checks), checkID)
		}
		if got := s.Checks[checkID].Desc; got != "Changed" {
			t.Errorf("description %q, want the spec applied to the found check", got)
		}
	})
	for name, s := range map[string]*string{"NoSlug": nil, "EmptySlug": ptr.To("")} {
		t.Run(name, func(t *testing.T) {
			srv, connect := newExternal(t)
			seed(srv).Slug = ""
			cr := check("", v1alpha1.CheckParameters{Slug: s, Timeout: ptr.To[int64](300)})

			if _, err := connect().Create(context.Background(), cr); err != nil {
				t.Fatalf("Create: %v", err)
			}
			create := srv.RequestsMatching(http.MethodPost, checks)
			if len(create) != 1 || create[0].Body["unique"] != nil {
				t.Fatalf("create requests = %+v, want one without unique", create)
			}
			if len(srv.Checks) != 2 {
				t.Errorf("%d checks, want the seeded one and a new one", len(srv.Checks))
			}
		})
	}
}

// TestLegacyTimezone proves that a spec with a legacy time zone name matches
// the canonical name Healthchecks stores for it, so it is not updated forever.
func TestLegacyTimezone(t *testing.T) {
	s, connect := newExternal(t)
	c := seed(s)
	cron(c)
	c.TZ = "Europe/Kyiv"
	p := fullSpec()
	p.Timeout, p.Schedule, p.Timezone = nil, ptr.To(every5), ptr.To("Europe/Kiev")

	obs, err := connect().Observe(context.Background(), check(checkID, p))
	if err != nil || !obs.ResourceUpToDate {
		t.Errorf("Observe = %+v, %v, want up to date", obs, err)
	}
}

// TestDeleteWithInvalidExternalName proves that an external name that cannot
// be a check does not hold up a deletion.
func TestDeleteWithInvalidExternalName(t *testing.T) {
	s, connect := newExternal(t)
	cr := check(slug, fullSpec())
	now := metav1.Now()
	cr.SetDeletionTimestamp(&now)

	obs, err := connect().Observe(context.Background(), cr)
	if err != nil || obs.ResourceExists {
		t.Errorf("Observe while deleting = %+v, %v, want no check and no error", obs, err)
	}
	if len(s.Requests) != 0 {
		t.Errorf("requests = %v, want none", s.Requests)
	}
}

// TestCreateResolvesChannelsFirst proves that a channel reference that does
// not resolve fails before anything is sent, so no check is created.
func TestCreateResolvesChannelsFirst(t *testing.T) {
	for name, ref := range map[string]string{"Unknown": "Pager", "Ambiguous": "Ops"} {
		t.Run(name, func(t *testing.T) {
			s, connect := newExternal(t)
			cr := check("", v1alpha1.CheckParameters{Channels: &[]string{ref}})

			if _, err := connect().Create(context.Background(), cr); err == nil || !strings.Contains(err.Error(), "cannot resolve spec.forProvider.channels") {
				t.Fatalf("Create error = %v, want the channel reference refused", err)
			}
			if got := s.RequestsMatching(http.MethodPost, checks); len(got) != 0 || len(s.Checks) != 0 {
				t.Errorf("create requests = %+v, checks = %v, want none", got, s.Checks)
			}
			if meta.GetExternalName(cr) != "" {
				t.Errorf("external name = %q, want none", meta.GetExternalName(cr))
			}
		})
	}
}

// TestUpdateSendsOnlyManagedFields proves that Update sends the fields the
// user set, not the ones Observe late-initialized in the same reconcile.
func TestUpdateSendsOnlyManagedFields(t *testing.T) {
	s, connect := newExternal(t)
	seed(s)
	cr := check(checkID, v1alpha1.CheckParameters{Name: ptr.To("Renamed"), Grace: ptr.To[int64](600), Channels: &[]string{}})

	e := connect()
	obs, err := e.Observe(context.Background(), cr)
	if err != nil || obs.ResourceUpToDate || !obs.ResourceLateInitialized {
		t.Fatalf("Observe = %+v, %v, want drift and a late-initialized spec", obs, err)
	}
	if _, err := e.Update(context.Background(), cr); err != nil {
		t.Fatalf("Update: %v", err)
	}
	update := s.RequestsMatching(http.MethodPost, checks+checkID)
	if len(update) != 1 {
		t.Fatalf("update requests = %+v, want 1", update)
	}
	if diff := cmp.Diff(map[string]any{"name": "Renamed", "grace": 600.0, "channels": ""}, update[0].Body); diff != "" {
		t.Errorf("update body (-want +got):\n%s", diff)
	}
	if got := s.Checks[checkID]; got.Name != "Renamed" || got.Grace != 600 || len(got.Channels) != 0 || got.Timeout != 300 {
		t.Errorf("check after Update = %+v", got)
	}
	// An empty list of integrations needs no lookup, in Observe or Update.
	if got := len(s.RequestsMatching(http.MethodGet, "/api/v3/channels/")); got != 0 {
		t.Errorf("integration requests = %d, want none for []", got)
	}
}

// TestChannelsListedOncePerReconcile proves the integrations are fetched
// once for the Observe and Update of one reconcile.
func TestChannelsListedOncePerReconcile(t *testing.T) {
	s, connect := newExternal(t)
	seed(s)
	p := fullSpec()
	p.Channels = &[]string{phone}
	cr := check(checkID, p)

	e := connect()
	if obs, err := e.Observe(context.Background(), cr); err != nil || obs.ResourceUpToDate {
		t.Fatalf("Observe = %+v, %v, want drift", obs, err)
	}
	if _, err := e.Update(context.Background(), cr); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got := len(s.RequestsMatching(http.MethodGet, "/api/v3/channels/")); got != 1 {
		t.Errorf("integration requests = %d, want 1", got)
	}
	if got := s.Checks[checkID].Channels; !cmp.Equal(got, []string{phoneID}) {
		t.Errorf("check integrations = %v, want only My Phone", got)
	}
}

func TestDelete(t *testing.T) {
	s, connect := newExternal(t)
	seed(s)
	cr := check(checkID, fullSpec())

	if _, err := connect().Delete(context.Background(), cr); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := s.Checks[checkID]; ok {
		t.Error("check still exists after Delete")
	}
	// A check that is already gone counts as deleted.
	if _, err := connect().Delete(context.Background(), cr); err != nil {
		t.Errorf("second Delete: %v, want success", err)
	}
	if got := len(s.RequestsMatching(http.MethodDelete, checks+checkID)); got != 2 {
		t.Errorf("delete requests = %d, want 2", got)
	}
	obs, err := connect().Observe(context.Background(), cr)
	if err != nil || obs.ResourceExists {
		t.Errorf("Observe after Delete = %+v, %v, want the check gone", obs, err)
	}
}

// TestAdoption proves that setting the external name to an existing check's
// UUID adopts it: nothing is created, and the empty spec is filled in.
func TestAdoption(t *testing.T) {
	s, connect := newExternal(t)
	seed(s)
	cr := check(checkID, v1alpha1.CheckParameters{})

	obs, err := connect().Observe(context.Background(), cr)
	if err != nil || !obs.ResourceExists || !obs.ResourceUpToDate {
		t.Fatalf("Observe = %+v, %v, want the check adopted as it is", obs, err)
	}
	if got := s.RequestsMatching(http.MethodPost, checks); len(got) != 0 {
		t.Errorf("create or update requests = %+v, want none", got)
	}
	if string(obs.ConnectionDetails[ConnectionKeyPingURL]) != pingURL {
		t.Errorf("connection details = %v, want the ping URL", obs.ConnectionDetails)
	}
}
