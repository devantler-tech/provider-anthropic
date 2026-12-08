// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package healthchecks

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"k8s.io/utils/ptr"

	"github.com/devantler-tech/provider-healthchecks/internal/clients/healthchecks/healthcheckstest"
)

const (
	checkID    = "00000000-0000-4000-8000-0000000000aa"
	missingID  = "00000000-0000-4000-8000-0000000000ff"
	emailID    = "4ec5a071-2d08-4baa-898a-eb4eb3cd6941"
	phoneID    = "746a083e-f542-4554-be1a-707ce16d3acc"
	slackOneID = "11111111-2d08-4baa-898a-eb4eb3cd6941"
	slackTwoID = "22222222-2d08-4baa-898a-eb4eb3cd6941"
	checkPath  = "/api/v3/checks/"
)

func newTestClient(t *testing.T, s *healthcheckstest.Server) *Client {
	t.Helper()
	c, err := New(Credentials{APIKey: healthcheckstest.APIKey, BaseURL: s.URL})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func seedChannels(s *healthcheckstest.Server) {
	s.Channels = []healthcheckstest.Channel{
		{ID: emailID, Name: "My Work Email", Kind: "email"},
		{ID: phoneID, Name: "My Phone", Kind: "sms"},
		{ID: slackOneID, Name: "Ops", Kind: "slack"},
		{ID: slackTwoID, Name: "Ops", Kind: "slack"},
	}
}

func TestParseCredentials(t *testing.T) {
	cases := map[string]struct {
		in      string
		want    Credentials
		wantErr string
	}{
		"Valid": {
			in:   `{"apiKey":"placeholder","baseURL":"https://healthchecks.example.com"}`,
			want: Credentials{APIKey: "placeholder", BaseURL: "https://healthchecks.example.com"},
		},
		"DefaultBaseURL": {
			in:   `{"apiKey":"placeholder"}`,
			want: Credentials{APIKey: "placeholder", BaseURL: DefaultBaseURL},
		},
		"UnknownKey": {
			in:      `{"apiKey":"placeholder","url":"https://healthchecks.example.com"}`,
			wantErr: "the key apiKey and the optional key baseURL",
		},
		"NotJSON": {
			in:      `apiKey=placeholder`,
			wantErr: "JSON object",
		},
		"KeyOfTheWrongType": {
			in:      `{"apiKey":["placeholder"]}`,
			wantErr: "JSON object",
		},
		"RelativeURL": {
			in:      `{"apiKey":"placeholder","baseURL":"healthchecks.example.com"}`,
			wantErr: "absolute https URL",
		},
		"WrongScheme": {
			in:      `{"apiKey":"placeholder","baseURL":"ftp://healthchecks.example.com"}`,
			wantErr: "absolute https URL",
		},
		"PlainHTTPOutsideTheCluster": {
			in:      `{"apiKey":"placeholder","baseURL":"http://healthchecks.example.com"}`,
			wantErr: "must use https",
		},
		"PlainHTTPToAnIPAddress": {
			in:      `{"apiKey":"placeholder","baseURL":"http://10.96.0.10:8000"}`,
			wantErr: "must use https",
		},
		"PlainHTTPToAService": {
			in:   `{"apiKey":"placeholder","baseURL":"http://healthchecks.monitoring.svc.cluster.local:8000"}`,
			want: Credentials{APIKey: "placeholder", BaseURL: "http://healthchecks.monitoring.svc.cluster.local:8000"},
		},
		"EmptyKey": {
			in:      `{"apiKey":" "}`,
			wantErr: "must not be empty",
		},
		"MissingKey": {
			in:      `{"baseURL":"https://healthchecks.example.com"}`,
			wantErr: "must not be empty",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ParseCredentials([]byte(tc.in))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ParseCredentials error = %v, want one containing %q", err, tc.wantErr)
				}
				if strings.Contains(err.Error(), "placeholder") {
					t.Fatalf("ParseCredentials error %q leaks the API key", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseCredentials: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("ParseCredentials (-want +got):\n%s", diff)
			}
		})
	}
}

// TestPlainHTTPOnlyInsideTheCluster proves that the client sends the API key
// unencrypted only to localhost or a Service inside the cluster, also when Credentials
// are built directly rather than parsed.
func TestPlainHTTPOnlyInsideTheCluster(t *testing.T) {
	cases := map[string]bool{
		"https://healthchecks.io":                              true,
		"https://10.96.0.10":                                   true,
		"http://localhost:8000":                                true,
		"http://healthchecks.monitoring.svc":                   true,
		"http://healthchecks.monitoring.svc.cluster.local:800": true,
		"http://HEALTHCHECKS.Monitoring.SVC.cluster.local.":    true,
		"http://healthchecks.io":                               false,
		"http://healthchecks.monitoring":                       false,
		"http://healthchecks:8000":                             false,
		"http://healthchecks.monitoring.svc.example.com":       false,
		"http://127.0.0.1:8000":                                false,
		"http://10.96.0.10":                                    false,
		"http://[::1]:8000":                                    false,
	}
	for raw, allowed := range cases {
		t.Run(raw, func(t *testing.T) {
			_, err := New(Credentials{APIKey: "k", BaseURL: raw})
			if allowed && err != nil {
				t.Errorf("New(%s): %v, want it accepted", raw, err)
			}
			if !allowed && (err == nil || !strings.Contains(err.Error(), "must use https")) {
				t.Errorf("New(%s) error = %v, want https required", raw, err)
			}
		})
	}
}

func TestNewDefaults(t *testing.T) {
	c, err := New(Credentials{APIKey: "k"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.http.Timeout != DefaultTimeout {
		t.Errorf("default HTTP timeout = %v, want %v", c.http.Timeout, DefaultTimeout)
	}
	if got := c.endpoint(nil, true, "checks"); got != "https://healthchecks.io/api/v3/checks/" {
		t.Errorf("default endpoint = %q, want the hosted service", got)
	}
	if _, err := New(Credentials{BaseURL: DefaultBaseURL}); err == nil {
		t.Error("New without an API key succeeded, want an error")
	}
}

// TestHTTPS proves the client works against an https Healthchecks.
func TestHTTPS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"channels":[]}`))
	}))
	t.Cleanup(srv.Close)
	c, err := New(Credentials{APIKey: "k", BaseURL: srv.URL}, WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.ListChannels(context.Background()); err != nil {
		t.Errorf("ListChannels over https: %v", err)
	}
}

// hangTransport holds every request until it is cancelled. It never touches
// the network, so no request can miss the client's deadline before it
// starts.
type hangTransport struct{ reached *atomic.Bool }

func (h hangTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	h.reached.Store(true)
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestTimeout(t *testing.T) {
	var reached atomic.Bool
	h := &http.Client{Timeout: 50 * time.Millisecond, Transport: hangTransport{reached: &reached}}
	c, err := New(Credentials{APIKey: "k"}, WithHTTPClient(h))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	start := time.Now()
	_, err = c.GetCheck(context.Background(), checkID)
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("GetCheck against a hanging server: error = %v, want a timeout", err)
	}
	if !reached.Load() {
		t.Fatal("the client never sent the request")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("GetCheck took %v, want it bounded by the client timeout", elapsed)
	}
}

func TestResponseSizeLimit(t *testing.T) {
	// check returns a valid check of exactly n bytes.
	check := func(n int) []byte {
		prefix, suffix := `{"uuid":"`+checkID+`","name":"`, `"}`
		return []byte(prefix + strings.Repeat("x", n-len(prefix)-len(suffix)) + suffix)
	}
	var size atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(check(int(size.Load())))
	}))
	t.Cleanup(srv.Close)
	c, _ := New(Credentials{APIKey: "k", BaseURL: healthcheckstest.LocalURL(srv.URL)})
	ctx := context.Background()

	size.Store(maxResponseBytes)
	if got, err := c.GetCheck(ctx, checkID); err != nil || got.UUID != checkID {
		t.Errorf("a response of exactly %d bytes: check = %v, error = %v, want it read whole", maxResponseBytes, got, err)
	}
	size.Store(maxResponseBytes + 1)
	if _, err := c.GetCheck(ctx, checkID); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a response of %d bytes: error = %v, want one saying it is too large", maxResponseBytes+1, err)
	}
}

// TestRedirectsAreRefused proves the client follows no redirect, not even
// with a caller's HTTP client: following one would resend the API key to
// another host, and a redirect's empty body would read as "not found".
func TestRedirectsAreRefused(t *testing.T) {
	var followed atomic.Bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		followed.Store(true)
	}))
	t.Cleanup(elsewhere.Close)

	for name, opts := range map[string][]Option{
		"DefaultClient": nil,
		"CallerClient":  {WithHTTPClient(&http.Client{})},
	} {
		t.Run(name, func(t *testing.T) {
			followed.Store(false)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusTemporaryRedirect)
			}))
			t.Cleanup(srv.Close)
			c, _ := New(Credentials{APIKey: "redirect-placeholder-key", BaseURL: healthcheckstest.LocalURL(srv.URL)}, opts...)

			_, err := c.GetCheck(context.Background(), checkID)
			if !errors.Is(err, errRedirect) || IsNotFound(err) {
				t.Errorf("error = %v, want the redirect refused and not read as not found", err)
			}
			if followed.Load() {
				t.Error("the client followed the redirect to another host")
			}
			if err != nil && strings.Contains(err.Error(), "redirect-placeholder-key") {
				t.Errorf("error %q leaks the API key", err)
			}
		})
	}
}

// TestRedirectWithoutLocationIsRefused proves that a redirect Go's client
// does not follow, because it has no Location, is refused too rather than
// read as an empty body.
func TestRedirectWithoutLocationIsRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	c, _ := New(Credentials{APIKey: "k", BaseURL: healthcheckstest.LocalURL(srv.URL)})

	if err := c.DeleteCheck(context.Background(), checkID); !errors.Is(err, errRedirect) {
		t.Errorf("error = %v, want the redirect refused", err)
	}
}

// TestRequestErrorsOmitTheCheckURL proves that an error from the HTTP client
// names no check. Go's *url.Error repeats the request URL, a check's URL holds
// its UUID, and the UUID is also its ping URL, which must stay out of the
// managed resource's conditions and events.
func TestRequestErrorsOmitTheCheckURL(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	downURL := healthcheckstest.LocalURL(down.URL)
	down.Close()
	elsewhere := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(elsewhere.Close)
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirecting.Close)
	// Go's client quotes a Location it cannot parse in its error.
	malformed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", r.URL.Path+"/%zz")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(malformed.Close)

	for name, baseURL := range map[string]string{
		"Unreachable":       downURL,
		"Redirect":          healthcheckstest.LocalURL(redirecting.URL),
		"MalformedRedirect": healthcheckstest.LocalURL(malformed.URL),
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := New(Credentials{APIKey: "k", BaseURL: baseURL})
			ctx := context.Background()
			_, getErr := c.GetCheck(ctx, checkID)
			_, updateErr := c.UpdateCheck(ctx, checkID, CheckInput{})
			deleteErr := c.DeleteCheck(ctx, checkID)
			for op, err := range map[string]error{"GetCheck": getErr, "UpdateCheck": updateErr, "DeleteCheck": deleteErr} {
				if err == nil {
					t.Errorf("%s: error = nil, want the request to fail", op)
				} else if strings.Contains(err.Error(), checkID) {
					t.Errorf("%s: error %q names the check", op, err)
				}
			}
		})
	}
}

// TestEmptyBodyIsAnError proves that an empty 200 from something in between
// is an error, never a check or an empty list.
func TestEmptyBodyIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(" \n"))
	}))
	t.Cleanup(srv.Close)
	c, _ := New(Credentials{APIKey: "k", BaseURL: healthcheckstest.LocalURL(srv.URL)})

	if _, err := c.GetCheck(context.Background(), checkID); err == nil || IsNotFound(err) {
		t.Errorf("GetCheck error = %v, want an error that is not \"not found\"", err)
	}
	if _, err := c.ListChannels(context.Background()); err == nil {
		t.Error("ListChannels of an empty body succeeded, want an error")
	}
}

// TestRequests proves the API key travels only in the X-Api-Key header, and
// that a base URL's path prefix and the routes' exact trailing slashes are
// kept: Healthchecks answers the other form of a route with a redirect.
func TestRequests(t *testing.T) {
	type seen struct{ key, agent, path, query, body string }
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, seen{r.Header.Get("X-Api-Key"), r.Header.Get("User-Agent"), r.URL.Path, r.URL.RawQuery, string(body)})
		switch {
		case strings.HasSuffix(r.URL.Path, "/channels/"):
			_, _ = w.Write([]byte(`{"channels":[]}`))
		case strings.HasSuffix(r.URL.Path, "/checks/") && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"checks":[]}`))
		default:
			_, _ = w.Write([]byte(`{"uuid":"` + checkID + `"}`))
		}
	}))
	t.Cleanup(srv.Close)
	c, _ := New(Credentials{APIKey: "header-placeholder-key", BaseURL: healthcheckstest.LocalURL(srv.URL) + "/hc/"})
	ctx := context.Background()

	_, _ = c.ListChannels(ctx)
	_, _ = c.ListChecks(ctx, ListChecksOptions{Slug: "backup", Tags: []string{"prod", "db"}})
	_, _ = c.CreateCheck(ctx, CheckInput{Name: ptr.To("Backup")})
	_, _ = c.GetCheck(ctx, checkID)
	_, _ = c.UpdateCheck(ctx, checkID, CheckInput{})
	_ = c.DeleteCheck(ctx, checkID)

	wantPaths := []string{"/hc/api/v3/channels/", "/hc/api/v3/checks/", "/hc/api/v3/checks/", "/hc/api/v3/checks/" + checkID, "/hc/api/v3/checks/" + checkID, "/hc/api/v3/checks/" + checkID}
	if len(got) != len(wantPaths) {
		t.Fatalf("requests = %+v, want %d", got, len(wantPaths))
	}
	for i, r := range got {
		if r.path != wantPaths[i] {
			t.Errorf("request %d path = %q, want %q", i, r.path, wantPaths[i])
		}
		if r.key != "header-placeholder-key" || !strings.HasPrefix(r.agent, "provider-healthchecks/") {
			t.Errorf("request %d headers X-Api-Key=%q User-Agent=%q", i, r.key, r.agent)
		}
		if strings.Contains(r.path+r.query+r.body, "placeholder-key") {
			t.Errorf("request %d carries the API key outside its header: %+v", i, r)
		}
	}
	if got[1].query != "slug=backup&tag=prod&tag=db" {
		t.Errorf("list query = %q", got[1].query)
	}
}

func TestUnauthorized(t *testing.T) {
	s := healthcheckstest.New(t)
	for name, key := range map[string]string{
		"WrongKey":    "wrong-placeholder-key",
		"ReadOnlyKey": healthcheckstest.ReadOnlyAPIKey,
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := New(Credentials{APIKey: key, BaseURL: s.URL})
			_, err := c.CreateCheck(context.Background(), CheckInput{Name: ptr.To("Backup")})
			if !errors.Is(err, ErrUnauthorized) || IsNotFound(err) {
				t.Fatalf("CreateCheck error = %v, want ErrUnauthorized", err)
			}
			if !strings.Contains(err.Error(), "must be a read-write API key") {
				t.Errorf("error %q does not say what key is needed", err)
			}
			if strings.Contains(err.Error(), key) {
				t.Errorf("error %q leaks the API key", err)
			}
		})
	}
	if len(s.Checks) != 0 {
		t.Errorf("checks = %v, want none created", s.Checks)
	}
}

// TestReadOnlyKey proves that a read-only key, which Healthchecks answers
// without the check's UUID and integrations, is refused clearly rather than
// read as a check with no UUID.
func TestReadOnlyKey(t *testing.T) {
	s := healthcheckstest.New(t)
	s.Checks[checkID] = healthcheckstest.NewCheck(checkID)
	c, _ := New(Credentials{APIKey: healthcheckstest.ReadOnlyAPIKey, BaseURL: s.URL})

	if _, err := c.GetCheck(context.Background(), checkID); !errors.Is(err, ErrReadOnlyKey) {
		t.Errorf("GetCheck with a read-only key: error = %v, want ErrReadOnlyKey", err)
	}
	if _, err := c.ListChecks(context.Background(), ListChecksOptions{}); !errors.Is(err, ErrReadOnlyKey) {
		t.Errorf("ListChecks with a read-only key: error = %v, want ErrReadOnlyKey", err)
	}
}

func TestRateLimited(t *testing.T) {
	s := healthcheckstest.New(t)
	s.Checks[checkID] = healthcheckstest.NewCheck(checkID)
	c := newTestClient(t, s)
	s.RateLimited = 1

	_, err := c.GetCheck(context.Background(), checkID)
	if !IsRateLimited(err) || IsNotFound(err) {
		t.Fatalf("GetCheck while rate limited: error = %v, want ErrRateLimited", err)
	}
	if !strings.Contains(err.Error(), "retries later") || !strings.Contains(err.Error(), "Retry-After: 60") {
		t.Errorf("error %q does not say the request is retried", err)
	}
	if _, err := c.GetCheck(context.Background(), checkID); err != nil {
		t.Errorf("GetCheck after the limit: %v", err)
	}
	// A rate-limited delete is not "already gone".
	s.RateLimited = 1
	if err := c.DeleteCheck(context.Background(), checkID); !IsRateLimited(err) {
		t.Errorf("DeleteCheck while rate limited: error = %v, want ErrRateLimited", err)
	}
}

func TestNotFound(t *testing.T) {
	s := healthcheckstest.New(t)
	c := newTestClient(t, s)
	ctx := context.Background()

	_, err := c.GetCheck(ctx, missingID)
	if !IsNotFound(err) {
		t.Errorf("GetCheck(missing) error = %v, want not found", err)
	}
	if _, err := c.UpdateCheck(ctx, missingID, CheckInput{Name: ptr.To("x")}); !IsNotFound(err) {
		t.Errorf("UpdateCheck(missing) error = %v, want not found", err)
	}
	if err := c.DeleteCheck(ctx, missingID); err != nil {
		t.Errorf("DeleteCheck(missing) error = %v, want success: it is already gone", err)
	}
}

func TestInvalidUUIDIsNotSent(t *testing.T) {
	s := healthcheckstest.New(t)
	c := newTestClient(t, s)
	ctx := context.Background()

	for name, call := range map[string]func() error{
		"GetCheck":    func() error { _, err := c.GetCheck(ctx, "../channels/"); return err },
		"UpdateCheck": func() error { _, err := c.UpdateCheck(ctx, "prod-heartbeat", CheckInput{}); return err },
		"DeleteCheck": func() error { return c.DeleteCheck(ctx, "") },
	} {
		if err := call(); !errors.Is(err, ErrInvalidUUID) || IsNotFound(err) {
			t.Errorf("%s error = %v, want ErrInvalidUUID", name, err)
		}
	}
	if len(s.Requests) != 0 {
		t.Errorf("requests = %v, want none for invalid ids", s.Requests)
	}
}

func TestAPIErrorMessage(t *testing.T) {
	s := healthcheckstest.New(t)
	c := newTestClient(t, s)

	_, err := c.CreateCheck(context.Background(), CheckInput{Slug: ptr.To("Not A Slug")})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("CreateCheck with a bad slug: error = %v, want an HTTP 400 APIError", err)
	}
	if !strings.HasPrefix(apiErr.Message, "json validation error: slug") {
		t.Errorf("message = %q, want Healthchecks' error", apiErr.Message)
	}
	if len(s.Checks) != 0 {
		t.Errorf("checks = %v, want none created by a rejected request", s.Checks)
	}

	for name, tc := range map[string]struct{ body, want string }{
		"JSON":      {`{"error":"wrong api key"}`, "wrong api key"},
		"HTML":      {"<h1>Not Found</h1>", "<h1>Not Found</h1>"},
		"Truncated": {strings.Repeat("é", 300), strings.Repeat("é", maxErrorMessageBytes/2)},
	} {
		t.Run(name, func(t *testing.T) {
			if got := apiError(http.StatusBadRequest, []byte(tc.body)).Message; got != tc.want {
				t.Errorf("message = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAPIKeyIsRedacted proves the key never reaches an error, even from a
// proxy that repeats the request headers in its error page.
func TestAPIKeyIsRedacted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("upstream failed for X-Api-Key: " + r.Header.Get("X-Api-Key")))
	}))
	t.Cleanup(srv.Close)
	c, _ := New(Credentials{APIKey: "echoed-placeholder-key", BaseURL: healthcheckstest.LocalURL(srv.URL)})

	_, err := c.GetCheck(context.Background(), checkID)
	if err == nil || strings.Contains(err.Error(), "echoed-placeholder-key") || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("error = %v, want the key redacted", err)
	}
}

func TestCheckLifecycle(t *testing.T) {
	s := healthcheckstest.New(t)
	seedChannels(s)
	c := newTestClient(t, s)
	ctx := context.Background()

	created, err := c.CreateCheck(ctx, CheckInput{
		Name:     ptr.To("Backups"),
		Slug:     ptr.To("prod-backups"),
		Tags:     ptr.To("prod db"),
		Timeout:  ptr.To[int64](300),
		Grace:    ptr.To[int64](120),
		Channels: ptr.To(JoinList([]string{phoneID, emailID})),
		StartKw:  ptr.To("start,begin"),
	})
	if err != nil {
		t.Fatalf("CreateCheck: %v", err)
	}
	create := s.RequestsMatching(http.MethodPost, checkPath)[0]
	wantBody := map[string]any{"name": "Backups", "slug": "prod-backups", "tags": "prod db", "timeout": 300.0, "grace": 120.0, "channels": phoneID + "," + emailID, "start_kw": "start,begin"}
	if diff := cmp.Diff(wantBody, create.Body); diff != "" {
		t.Errorf("create body (-want +got):\n%s", diff)
	}
	if created.UUID == "" || created.PingURL != healthcheckstest.PingEndpoint+created.UUID {
		t.Errorf("created check UUID %q ping URL %q", created.UUID, created.PingURL)
	}
	if created.Timeout == nil || *created.Timeout != 300 || created.Schedule != nil {
		t.Errorf("created check timeout %v schedule %v, want a simple check with timeout 300", created.Timeout, created.Schedule)
	}
	if created.Channels != emailID+","+phoneID {
		t.Errorf("created check channels = %q, want both, sorted", created.Channels)
	}

	// Sending a schedule turns the check into a cron check; the omitted
	// fields stay as they are.
	s.ResetRequests()
	cron, err := c.UpdateCheck(ctx, created.UUID, CheckInput{Schedule: ptr.To("0 3 * * *"), TZ: ptr.To("Europe/Copenhagen")})
	if err != nil {
		t.Fatalf("UpdateCheck(schedule): %v", err)
	}
	if diff := cmp.Diff(map[string]any{"schedule": "0 3 * * *", "tz": "Europe/Copenhagen"}, s.Requests[0].Body); diff != "" {
		t.Errorf("update body (-want +got):\n%s", diff)
	}
	if cron.Timeout != nil || ptr.Deref(cron.Schedule, "") != "0 3 * * *" || ptr.Deref(cron.TZ, "") != "Europe/Copenhagen" {
		t.Errorf("after setting a schedule: timeout %v schedule %v tz %v, want a cron check", cron.Timeout, cron.Schedule, cron.TZ)
	}
	if cron.Name != "Backups" || cron.Grace != 120 || cron.Channels != created.Channels {
		t.Errorf("after setting a schedule: %+v, want the other fields unchanged", cron)
	}

	// Sending a timeout without a schedule turns it back into a simple check.
	simple, err := c.UpdateCheck(ctx, created.UUID, CheckInput{Timeout: ptr.To[int64](600)})
	if err != nil {
		t.Fatalf("UpdateCheck(timeout): %v", err)
	}
	if simple.Schedule != nil || ptr.Deref(simple.Timeout, 0) != 600 {
		t.Errorf("after setting a timeout: timeout %v schedule %v, want a simple check", simple.Timeout, simple.Schedule)
	}

	// An empty channels value removes every integration.
	none, err := c.UpdateCheck(ctx, created.UUID, CheckInput{Channels: ptr.To("")})
	if err != nil || none.Channels != "" {
		t.Errorf("UpdateCheck(no channels) = %q, %v, want none", none.Channels, err)
	}

	got, err := c.GetCheck(ctx, created.UUID)
	if err != nil || got.UUID != created.UUID || got.Status != "new" || got.LastPing != nil {
		t.Errorf("GetCheck = %+v, %v", got, err)
	}

	if err := c.DeleteCheck(ctx, created.UUID); err != nil {
		t.Fatalf("DeleteCheck: %v", err)
	}
	if _, ok := s.Checks[created.UUID]; ok {
		t.Error("check still exists after DeleteCheck")
	}
}

func TestCreateDefaults(t *testing.T) {
	s := healthcheckstest.New(t)
	seedChannels(s)
	c := newTestClient(t, s)

	created, err := c.CreateCheck(context.Background(), CheckInput{})
	if err != nil {
		t.Fatalf("CreateCheck: %v", err)
	}
	if ptr.Deref(created.Timeout, 0) != 86400 || created.Grace != 3600 || created.Channels != "" {
		t.Errorf("created check %+v, want Healthchecks' defaults and no integrations", created)
	}
	if body := s.RequestsMatching(http.MethodPost, checkPath)[0].Body; len(body) != 0 {
		t.Errorf("create body = %v, want empty: unset fields are not sent", body)
	}
}

func TestListChecks(t *testing.T) {
	s := healthcheckstest.New(t)
	for i, spec := range []struct{ slug, tags string }{{"backup", "prod db"}, {"backup", "staging db"}, {"web", "prod"}} {
		id := []string{checkID, missingID, emailID}[i]
		ch := healthcheckstest.NewCheck(id)
		ch.Slug, ch.Tags = spec.slug, spec.tags
		s.Checks[id] = ch
	}
	c := newTestClient(t, s)

	got, err := c.ListChecks(context.Background(), ListChecksOptions{Slug: "backup", Tags: []string{"prod"}})
	if err != nil {
		t.Fatalf("ListChecks: %v", err)
	}
	if len(got) != 1 || got[0].UUID != checkID {
		t.Errorf("ListChecks(slug backup, tag prod) = %+v, want only %s", got, checkID)
	}
}

func TestResolveChannels(t *testing.T) {
	s := healthcheckstest.New(t)
	seedChannels(s)
	channels, err := newTestClient(t, s).ListChannels(context.Background())
	if err != nil || len(channels) != 4 {
		t.Fatalf("ListChannels = %v, %v, want 4 integrations", channels, err)
	}
	if channels[0] != (Channel{ID: emailID, Name: "My Work Email", Kind: "email"}) {
		t.Errorf("first integration = %+v", channels[0])
	}

	cases := map[string]struct {
		refs    []string
		want    []string
		wantErr string
	}{
		"ByName":            {refs: []string{"My Phone"}, want: []string{phoneID}},
		"ByID":              {refs: []string{emailID}, want: []string{emailID}},
		"ByUppercaseID":     {refs: []string{strings.ToUpper(emailID)}, want: []string{emailID}},
		"SortedAndDistinct": {refs: []string{"My Phone", "My Work Email", emailID}, want: []string{emailID, phoneID}},
		"OneOfTwoByID":      {refs: []string{slackTwoID}, want: []string{slackTwoID}},
		"None":              {refs: []string{}, want: []string{}},
		"NameIsExact":       {refs: []string{"my phone"}, wantErr: `no integration of the project has the id or name "my phone"`},
		"UnknownID":         {refs: []string{missingID}, wantErr: "no integration"},
		"Ambiguous":         {refs: []string{"Ops"}, wantErr: `2 integrations of the project match "Ops"; refer to the one you mean by its id`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ResolveChannels(channels, tc.refs)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ResolveChannels error = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveChannels: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("ResolveChannels (-want +got):\n%s", diff)
			}
		})
	}
}

func TestLists(t *testing.T) {
	if got := SplitTags("  prod   db "); !cmp.Equal(got, []string{"prod", "db"}) {
		t.Errorf("SplitTags = %q", got)
	}
	if got := SplitList("start, begin,,"); !cmp.Equal(got, []string{"start", "begin"}) {
		t.Errorf("SplitList = %q", got)
	}
	if got := SplitList(""); got != nil {
		t.Errorf("SplitList(\"\") = %q, want nil", got)
	}
	if JoinTags([]string{"a", "b"}) != "a b" || JoinList([]string{"a", "b"}) != "a,b" {
		t.Error("JoinTags or JoinList joins with the wrong separator")
	}
	if !SameSet([]string{"b", "a", "a"}, []string{"a", "b"}) || SameSet([]string{"a"}, []string{"a", "b"}) || !SameSet(nil, []string{}) {
		t.Error("SameSet compares more than the distinct items")
	}
}
