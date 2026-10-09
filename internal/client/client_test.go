package client

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newTestClient(t *testing.T, srv *httptest.Server, token string) *Client {
	t.Helper()
	c, err := New(srv.URL, token, "test")
	if err != nil {
		t.Fatal(err)
	}
	c.Sleep = func(context.Context, time.Duration) error { return nil }
	return c
}

// T6: a 3xx is never followed, so the bearer token never reaches the second server.
func TestT6NeverFollowsRedirects(t *testing.T) {
	var secondSawAuth, secondHits atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondHits.Add(1)
		if r.Header.Get("Authorization") != "" {
			secondSawAuth.Add(1)
		}
	}))
	defer second.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, second.URL+"/x", http.StatusFound)
	}))
	defer first.Close()

	c := newTestClient(t, first, "tok-secret")
	err := c.Do(context.Background(), "GET", "/api/v1/me", nil, nil, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 302 {
		t.Fatalf("a 3xx must be an error, got %v", err)
	}
	if secondHits.Load() != 0 {
		t.Fatalf("the redirect target received %d request(s); it must receive none", secondHits.Load())
	}

	// Same host, another path: Go would forward the header here too. The provider requests nothing.
	var followHits atomic.Int32
	same := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/followed" {
			followHits.Add(1)
			return
		}
		http.Redirect(w, r, "/followed", http.StatusFound)
	}))
	defer same.Close()
	if err := newTestClient(t, same, "tok-secret").Do(context.Background(), "GET", "/api/v1/me", nil, nil, nil); !errors.As(err, &apiErr) || apiErr.Status != 302 {
		t.Fatalf("a same-host 3xx must be an error, got %v", err)
	}
	if followHits.Load() != 0 {
		t.Fatalf("a same-host redirect target received %d request(s); it must receive none", followHits.Load())
	}

	// Control: http.DefaultClient follows the 302 and Go forwards Authorization to the second
	// server, because Go compares host names and both are 127.0.0.1. The provider's client did not.
	req, _ := http.NewRequest("GET", first.URL, nil)
	req.Header.Set("Authorization", "Bearer tok-secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if secondSawAuth.Load() == 0 {
		t.Fatal("control failed: the naive client should have delivered the bearer token")
	}
}

// T7: 429 + Retry-After is retried; four 429s are an error.
func TestT7RetriesOn429(t *testing.T) {
	var calls atomic.Int32
	var slept []time.Duration
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return
		}
		w.Write([]byte(`{"id":"x"}`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv, "t")
	c.Sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	var out struct{ ID string }
	if err := c.Do(context.Background(), "GET", "/api/v1/me", nil, nil, &out); err != nil || out.ID != "x" {
		t.Fatalf("expected success after one retry, got %v %+v", err, out)
	}
	if calls.Load() != 2 || len(slept) != 1 || slept[0] != time.Second {
		t.Fatalf("calls=%d slept=%v", calls.Load(), slept)
	}

	calls.Store(0)
	slept = nil
	always := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "86400")
		w.WriteHeader(429)
		w.Write([]byte(`{"error":"Rate limit exceeded"}`))
	}))
	defer always.Close()
	c2 := newTestClient(t, always, "t")
	c2.Sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	err := c2.Do(context.Background(), "GET", "/api/v1/me", nil, nil, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 429 || calls.Load() != 4 {
		t.Fatalf("four 429s must be an error after 4 calls; got %v after %d", err, calls.Load())
	}
	for _, d := range slept {
		if d != maxRetryAfter {
			t.Fatalf("Retry-After of a day must be capped at %s, slept %s", maxRetryAfter, d)
		}
	}
}

// T8: api_url normalization, the whole of the CLI's rule.
func TestT8NormalizeAPIURL(t *testing.T) {
	ok := map[string]string{
		"http://127.0.0.1:3000":                "http://127.0.0.1:3000",
		"http://localhost:3000":                "http://localhost:3000",
		"http://[::1]:3000":                    "http://[::1]:3000",
		"https://ohapi.dev":                    "https://ohapi.dev",
		"https://user:tok@ohapi.dev/v1/?x=1#f": "https://ohapi.dev/v1",
		"https://ohapi.dev/sub/path///":        "https://ohapi.dev/sub/path",
	}
	for in, want := range ok {
		got, err := NormalizeAPIURL(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{
		"", "not a url", "http://ohapi.dev", "http://127.0.0.1.evil.com", "http://localhost.evil.com",
		"ftp://ohapi.dev", "https://", "//ohapi.dev",
	} {
		if got, err := NormalizeAPIURL(bad); err == nil {
			t.Errorf("%q must be refused, got %q", bad, got)
		}
	}
	// The token in userinfo appears in no error string.
	_, err := NormalizeAPIURL("http://user:tok-in-userinfo@example.com")
	if err == nil || strings.Contains(err.Error(), "tok-in-userinfo") {
		t.Errorf("error must exist and not carry userinfo: %v", err)
	}

	// Zero requests are made for a bad URL: New fails before any client exists.
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	for _, bad := range []string{"", "not a url"} {
		if _, err := New(bad, "t", "v"); err == nil {
			t.Errorf("New(%q) must fail", bad)
		}
	}
	if hits.Load() != 0 {
		t.Error("a bad api_url must make no request")
	}

	// Control: a client that trusts a prefix check sends the bearer to 127.0.0.1.evil.com. A custom
	// dialer stands in for DNS and lands on a local server that plays the evil host.
	var evilHits, evilAuth atomic.Int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		if r.Header.Get("Authorization") == "Bearer tok-secret" {
			evilAuth.Add(1)
		}
	}))
	defer evil.Close()
	const evilURL = "http://127.0.0.1.evil.com"
	naiveAccepts := strings.HasPrefix(evilURL, "http://127.0.0.1") // the rejected predicate
	if !naiveAccepts {
		t.Fatal("control failed: the naive prefix check should accept the evil host")
	}
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, evil.Listener.Addr().String())
	}
	naiveClient := &http.Client{Transport: &http.Transport{DialContext: dial}}
	nreq, _ := http.NewRequest("GET", evilURL+"/api/v1/me", nil)
	nreq.Header.Set("Authorization", "Bearer tok-secret")
	nresp, err := naiveClient.Do(nreq)
	if err != nil {
		t.Fatal(err)
	}
	nresp.Body.Close()
	if evilAuth.Load() != 1 {
		t.Fatal("control failed: the prefix-check client should have delivered the bearer to the evil host")
	}
	before := evilHits.Load()
	if _, err := New(evilURL, "tok-secret", "v"); err == nil {
		t.Fatal("New must refuse the evil host")
	}
	if evilHits.Load() != before {
		t.Fatal("the provider's client sent a request to the evil host")
	}
}

// The evil host never receives the token: New refuses it.
func TestT8EvilHostNeverReceivesToken(t *testing.T) {
	if _, err := New("http://127.0.0.1.evil.com", "tok", "v"); err == nil {
		t.Fatal("http://127.0.0.1.evil.com must be refused")
	}
}

func TestPendingAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/a":
			w.WriteHeader(202)
			w.Write([]byte(`{"key":"K","pending":true,"changeRequestId":"cabc123"}`))
		case "/api/v1/b":
			w.Header().Set("Location", "/api/v1/change-requests/cfromheader")
			w.WriteHeader(202)
			w.Write([]byte(`{}`))
		case "/api/v1/c":
			w.WriteHeader(404)
			w.Write([]byte(`{"error":"Secret not found"}`))
		case "/api/v1/d":
			w.WriteHeader(502)
			w.Write([]byte(`<html>bad gateway SENTINEL</html>`))
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv, "tok")
	ctx := context.Background()

	var p *Pending
	if err := c.Do(ctx, "PUT", "/api/v1/a", nil, map[string]string{"v": "1"}, nil); !errors.As(err, &p) || p.ChangeRequestID != "cabc123" {
		t.Fatalf("body id: %v", err)
	}
	if err := c.Do(ctx, "PUT", "/api/v1/b", nil, nil, nil); !errors.As(err, &p) || p.ChangeRequestID != "cfromheader" {
		t.Fatalf("Location fallback: %v", err)
	}
	if err := c.Do(ctx, "GET", "/api/v1/c", nil, nil, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("404 must match ErrNotFound: %v", err)
	}
	err := c.Do(ctx, "GET", "/api/v1/d", nil, nil, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Message != "HTTP 502" || strings.Contains(err.Error(), "SENTINEL") {
		t.Fatalf("a non-{error} body must be 'HTTP <status>' and never echoed: %v", err)
	}
}

func TestPathRefusesDotSegments(t *testing.T) {
	for _, bad := range []string{"", ".", ".."} {
		if _, err := Path("projects", bad); err == nil {
			t.Errorf("segment %q must be refused", bad)
		}
	}
	if p, err := Path("projects", "a/b"); err != nil || p != "/api/v1/projects/a%2Fb" {
		t.Errorf("slash must be escaped: %q %v", p, err)
	}
}

func TestRequestHeaders(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv, "tok")
	if err := c.DeleteSecret(context.Background(), "cproj1234", "production", "KEY", true); err != nil {
		t.Fatal(err)
	}
	if got.Get("Authorization") != "Bearer tok" || got.Get("x-confirm-production") != "true" ||
		!strings.HasPrefix(got.Get("User-Agent"), "terraform-provider-ohapi/") {
		t.Fatalf("headers: %v", got)
	}
	if err := c.DeleteSecret(context.Background(), "cproj1234", "production", "KEY", false); err != nil {
		t.Fatal(err)
	}
	if got.Get("x-confirm-production") != "" {
		t.Fatal("x-confirm-production must be absent when false")
	}
}

// A Retry-After HTTP-date is honoured up to the same cap; an unparseable value sleeps one second.
func TestRetryAfterHTTPDate(t *testing.T) {
	now := time.Now()
	if d := retryAfter(now.Add(10 * time.Second).UTC().Format(http.TimeFormat)); d < 8*time.Second || d > 10*time.Second {
		t.Fatalf("a date ten seconds out must sleep about ten seconds, slept %s", d)
	}
	if d := retryAfter(now.Add(24 * time.Hour).UTC().Format(http.TimeFormat)); d != maxRetryAfter {
		t.Fatalf("a date a day out must be capped at %s, slept %s", maxRetryAfter, d)
	}
	if d := retryAfter(now.Add(-time.Hour).UTC().Format(http.TimeFormat)); d != time.Second {
		t.Fatalf("a past date must sleep one second, slept %s", d)
	}
	if d := retryAfter("soon"); d != time.Second {
		t.Fatalf("garbage must sleep one second, slept %s", d)
	}
}

// A hostile totalPages must not drive an unbounded walk: it is an error, after a bounded number of GETs.
func TestListOrganizationsPageCap(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"data":[],"page":1,"pageSize":500,"total":0,"totalPages":1000000}`))
	}))
	defer srv.Close()
	if _, err := newTestClient(t, srv, "t").ListOrganizations(context.Background()); err == nil {
		t.Fatal("a walk past the page cap must be an error, not a partial list")
	}
	if calls.Load() > maxOrganizationPages {
		t.Fatalf("made %d requests, cap is %d", calls.Load(), maxOrganizationPages)
	}
}

// An explicit null note clears it: the wire matches the pointer-means-null rule of the other fields.
func TestWriteBodiesSendNullNote(t *testing.T) {
	for _, v := range []any{SecretWrite{Value: "x"}, SecretPatch{}} {
		raw, _ := json.Marshal(v)
		if !strings.Contains(string(raw), `"note":null`) {
			t.Fatalf("a nil note must marshal as null: %s", raw)
		}
	}
}
