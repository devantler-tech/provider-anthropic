// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package healthcheckstest is an in-memory fake of the parts of the
// Healthchecks.io Management API v3 that the provider uses, for tests. It
// mirrors the API documented at https://healthchecks.io/docs/api/ and the
// behaviour of hc/api/views.py and hc/api/models.py in healthchecks/healthchecks:
// the X-Api-Key header with read-write and read-only keys, {"error": "..."}
// bodies for 400 and 401, an HTML 404 for a missing check or a path that is
// not a UUID, a redirect for a collection route without its trailing slash,
// HTTP 429 when rate limited, integrations referred to by id or exact name,
// and check JSON with timeout for a simple check or schedule and tz for a
// cron check.
package healthcheckstest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

// API keys the fake accepts.
const (
	APIKey         = "fake-read-write-key-placeholder00"
	ReadOnlyAPIKey = "fake-read-only-key-placeholder000"
)

// PingEndpoint is the base of every check's ping URL, as on healthchecks.io.
const PingEndpoint = "https://hc-ping.com/"

// Kinds of check.
const (
	KindSimple = "simple"
	KindCron   = "cron"
)

// Defaults of a new check, from hc/api/models.py.
const (
	DefaultTimeout  = 86400
	DefaultGrace    = 3600
	DefaultTZ       = "UTC"
	DefaultSchedule = "* * * * *"
)

// A Request is one request the fake received. Body holds the decoded JSON
// body, or nil.
type Request struct {
	Method string
	Path   string
	Query  string
	Body   map[string]any
}

// A Channel is an integration held by the fake.
type Channel struct {
	ID   string
	Name string
	Kind string
}

// A Check is a check held by the fake. LastPing and NextPing are ISO 8601
// times, or "" for null.
type Check struct {
	UUID              string
	Name              string
	Slug              string
	Tags              string
	Desc              string
	Kind              string
	Timeout           int64
	Grace             int64
	Schedule          string
	TZ                string
	ManualResume      bool
	Methods           string
	Channels          []string
	StartKw           string
	SuccessKw         string
	FailureKw         string
	FilterSubject     bool
	FilterBody        bool
	FilterHTTPBody    bool
	FilterDefaultFail bool
	Status            string
	Started           bool
	LastPing          string
	NextPing          string
	NPings            int64
}

// NewCheck returns a check with Healthchecks' defaults.
func NewCheck(id string) *Check {
	return &Check{UUID: id, Kind: KindSimple, Timeout: DefaultTimeout, Grace: DefaultGrace, Schedule: DefaultSchedule, TZ: DefaultTZ, Status: "new"}
}

// A Server is the fake Healthchecks. Its exported fields may be read and
// seeded by a test; take Lock while the server may be serving.
type Server struct {
	*httptest.Server

	sync.Mutex
	Checks   map[string]*Check
	Channels []Channel
	Requests []Request

	// RateLimited answers the next RateLimited requests with HTTP 429, as
	// Healthchecks does past about 100 requests per minute.
	RateLimited int

	seq int
}

// LocalURL returns the URL of a test server with the host localhost. The
// client accepts plain http only for localhost or a Service inside the
// cluster, and refuses it for an IP address like 127.0.0.1.
func LocalURL(serverURL string) string {
	return strings.Replace(serverURL, "://127.0.0.1:", "://localhost:", 1)
}

// New starts a fake Healthchecks with no checks and no integrations, at a
// localhost URL. It is closed when the test ends.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{Checks: map[string]*Check{}}
	s.Server = httptest.NewServer(s.routes())
	s.URL = LocalURL(s.URL)
	t.Cleanup(s.Close)
	return s
}

// NewID returns a fresh, valid UUID in Healthchecks' lowercase form.
func (s *Server) NewID() string {
	s.seq++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", 1000+s.seq)
}

// RequestsMatching returns the recorded requests with the supplied method
// whose path has the supplied prefix.
func (s *Server) RequestsMatching(method, pathPrefix string) []Request {
	s.Lock()
	defer s.Unlock()
	var out []Request
	for _, r := range s.Requests {
		if r.Method == method && strings.HasPrefix(r.Path, pathPrefix) {
			out = append(out, r)
		}
	}
	return out
}

// ResetRequests forgets the recorded requests.
func (s *Server) ResetRequests() {
	s.Lock()
	defer s.Unlock()
	s.Requests = nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": message})
}

// writeNotFound answers like Django's get_object_or_404 in production: an
// HTML page, not JSON.
func writeNotFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte("<!doctype html>\n<title>Not Found</title>\n<h1>Not Found</h1>"))
}

// access is what an API key may do.
type access int

const (
	readOnly access = iota + 1
	readWrite
)

type handler func(w http.ResponseWriter, r *http.Request, a access, body map[string]any)

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v3/checks/", s.auth(false, s.listChecks))
	mux.HandleFunc("POST /api/v3/checks/", s.auth(true, s.createCheck))
	mux.HandleFunc("GET /api/v3/checks/{uuid}", s.auth(false, s.withCheck(s.getCheck)))
	mux.HandleFunc("POST /api/v3/checks/{uuid}", s.auth(true, s.withCheck(s.updateCheck)))
	mux.HandleFunc("DELETE /api/v3/checks/{uuid}", s.auth(true, s.withCheck(s.deleteCheck)))
	mux.HandleFunc("GET /api/v3/channels/", s.auth(false, s.listChannels))
	// Django's APPEND_SLASH answers a collection route without its slash
	// with a redirect.
	for _, p := range []string{"/api/v3/checks", "/api/v3/channels"} {
		mux.Handle(p, http.RedirectHandler(p+"/", http.StatusMovedPermanently))
	}
	return s.record(mux)
}

// record logs every request, answers 429 while rate limited, then serves it
// under the lock.
func (s *Server) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		s.Lock()
		defer s.Unlock()
		s.Requests = append(s.Requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: body})
		if s.RateLimited > 0 {
			s.RateLimited--
			w.Header().Set("Retry-After", "60")
			http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r.WithContext(withBody(r.Context(), body)))
	})
}

// auth mirrors hc/api/decorators.py: the key comes from X-Api-Key, a missing
// key and a wrong key are HTTP 401, and a write refuses a read-only key.
func (s *Server) auth(write bool, next handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("X-Api-Key")
		var a access
		switch key {
		case "":
			writeError(w, http.StatusUnauthorized, "missing api key")
			return
		case APIKey:
			a = readWrite
		case ReadOnlyAPIKey:
			a = readOnly
		}
		if a == 0 || (write && a != readWrite) {
			writeError(w, http.StatusUnauthorized, "wrong api key")
			return
		}
		next(w, r, a, bodyFrom(r.Context()))
	}
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// withCheck finds the check of the path. Django's <uuid:code> converter
// matches only a lowercase UUID, and get_object_or_404 answers a missing
// check, both with an HTML 404.
func (s *Server) withCheck(next func(http.ResponseWriter, *Check, access, map[string]any)) handler {
	return func(w http.ResponseWriter, r *http.Request, a access, body map[string]any) {
		id := r.PathValue("uuid")
		c, ok := s.Checks[id]
		if !uuidPattern.MatchString(id) || !ok {
			writeNotFound(w)
			return
		}
		next(w, c, a, body)
	}
}

// checkJSON mirrors Check.to_dict. A read-only key does not see the UUID,
// the URLs or the integrations.
func (s *Server) checkJSON(c *Check, a access) map[string]any {
	out := map[string]any{
		"name": c.Name, "slug": c.Slug, "tags": c.Tags, "desc": c.Desc,
		"grace": c.Grace, "n_pings": c.NPings, "status": c.Status, "started": c.Started,
		"last_ping": nullable(c.LastPing), "next_ping": nullable(c.NextPing),
		"manual_resume": c.ManualResume, "methods": c.Methods,
		"subject": "", "subject_fail": "",
		"start_kw": c.StartKw, "success_kw": c.SuccessKw, "failure_kw": c.FailureKw,
		"filter_subject": c.FilterSubject, "filter_body": c.FilterBody,
		"filter_http_body": c.FilterHTTPBody, "filter_default_fail": c.FilterDefaultFail,
		"badge_url": s.URL + "/b/2/" + c.UUID + ".svg",
	}
	if c.FilterSubject {
		out["subject"], out["subject_fail"] = c.SuccessKw, c.FailureKw
	}
	if c.Kind == KindSimple {
		out["timeout"] = c.Timeout
	} else {
		out["schedule"], out["tz"] = c.Schedule, c.TZ
	}
	if a == readOnly {
		out["unique_key"] = "unique-" + c.UUID[len(c.UUID)-12:]
		return out
	}
	update := s.URL + "/api/v3/checks/" + c.UUID
	channels := slices.Clone(c.Channels)
	slices.Sort(channels)
	out["uuid"] = c.UUID
	out["ping_url"] = PingEndpoint + c.UUID
	out["update_url"] = update
	out["pause_url"] = update + "/pause"
	out["resume_url"] = update + "/resume"
	out["channels"] = strings.Join(channels, ",")
	return out
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *Server) listChecks(w http.ResponseWriter, r *http.Request, a access, _ map[string]any) {
	q := r.URL.Query()
	ids := make([]string, 0, len(s.Checks))
	for id := range s.Checks {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := []map[string]any{}
	for _, id := range ids {
		c := s.Checks[id]
		if (q.Has("slug") && c.Slug != q.Get("slug")) || !hasTags(c.Tags, q["tag"]) {
			continue
		}
		out = append(out, s.checkJSON(c, a))
	}
	writeJSON(w, http.StatusOK, map[string]any{"checks": out})
}

func hasTags(tags string, want []string) bool {
	have := strings.Fields(tags)
	for _, t := range want {
		if !slices.Contains(have, t) {
			return false
		}
	}
	return true
}

func (s *Server) getCheck(w http.ResponseWriter, c *Check, a access, _ map[string]any) {
	writeJSON(w, http.StatusOK, s.checkJSON(c, a))
}

// createCheck mirrors create_check: with "unique", a check whose listed
// fields equal the body's is updated and answered with 200 instead of a new
// check being created. A listed field the body leaves out matches nothing.
func (s *Server) createCheck(w http.ResponseWriter, _ *http.Request, a access, body map[string]any) {
	existing, err := s.lookup(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if existing != nil {
		s.updateCheck(w, existing, a, body)
		return
	}
	c := NewCheck(s.NewID())
	if err := s.apply(c, body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Checks[c.UUID] = c
	writeJSON(w, http.StatusCreated, s.checkJSON(c, a))
}

// uniqueFields are the "unique" fields the fake supports, with the value of
// each on a check.
var uniqueFields = map[string]func(*Check) string{
	"name": func(c *Check) string { return c.Name },
	"slug": func(c *Check) string { return c.Slug },
}

// lookup mirrors _lookup for the fields the fake supports, name and slug.
// Of several matches it returns the one with the smallest UUID, so that tests
// are deterministic.
func (s *Server) lookup(body map[string]any) (*Check, error) {
	v, ok := body["unique"]
	if !ok {
		return nil, nil
	}
	fields, ok := v.([]any)
	if !ok {
		return nil, errors.New("json validation error: unique has the wrong type")
	}
	var match []*Check
	for _, c := range s.Checks {
		match = append(match, c)
	}
	for _, f := range fields {
		key, _ := f.(string)
		get, supported := uniqueFields[key]
		if !supported {
			return nil, fmt.Errorf("json validation error: unique %q is not supported by the fake", f)
		}
		want, present := body[key].(string)
		if !present {
			return nil, nil
		}
		match = slices.DeleteFunc(match, func(c *Check) bool { return get(c) != want })
	}
	if len(match) == 0 {
		return nil, nil
	}
	return slices.MinFunc(match, func(a, b *Check) int { return strings.Compare(a.UUID, b.UUID) }), nil
}

func (s *Server) updateCheck(w http.ResponseWriter, c *Check, a access, body map[string]any) {
	updated := *c
	updated.Channels = slices.Clone(c.Channels)
	if err := s.apply(&updated, body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	*c = updated
	writeJSON(w, http.StatusOK, s.checkJSON(c, a))
}

func (s *Server) deleteCheck(w http.ResponseWriter, c *Check, a access, _ map[string]any) {
	delete(s.Checks, c.UUID)
	writeJSON(w, http.StatusOK, s.checkJSON(c, a))
}

func (s *Server) listChannels(w http.ResponseWriter, _ *http.Request, _ access, _ map[string]any) {
	out := make([]map[string]any, 0, len(s.Channels))
	for _, ch := range s.Channels {
		out = append(out, map[string]any{"id": ch.ID, "name": ch.Name, "kind": ch.Kind})
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": out})
}
