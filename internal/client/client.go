// Package client is the HTTP client for the ohapi machine API (/api/v1).
//
// Three rules shape it. The bearer token goes to exactly one origin and a redirect is never
// followed. No request body, response body or secret value is ever logged or put in an error;
// only the server's own `{error}` text is quoted. A 202 is not a success: it comes back as
// *Pending, and the caller decides what that means.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultAPIURL is the CLI's DEFAULT_API_URL.
	DefaultAPIURL = "https://ohapi.dev"

	requestTimeout  = 30 * time.Second
	maxRetries      = 3
	maxRetryAfter   = 30 * time.Second
	maxMessageBytes = 500
)

// ErrNotFound is what an *APIError with status 404 matches through errors.Is.
var ErrNotFound = errors.New("not found")

// APIError is a non-2xx answer. Message is the server's `{error}` text or `HTTP <status>`.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return e.Message }

// Is lets errors.Is(err, ErrNotFound) match a 404.
func (e *APIError) Is(target error) bool {
	return target == ErrNotFound && e.Status == http.StatusNotFound
}

// Pending is a 202: dual control queued the write. Nothing has been applied.
type Pending struct{ ChangeRequestID string }

func (p *Pending) Error() string {
	return "change request " + p.ChangeRequestID + " is awaiting approval"
}

// Client talks to one ohapi server with one token.
type Client struct {
	base      string // scheme://host[:port] + path, no trailing slash
	origin    string // scheme://host[:port]
	token     string
	userAgent string
	http      *http.Client

	// Sleep is replaceable so tests do not wait out a Retry-After.
	Sleep func(ctx context.Context, d time.Duration) error
}

// NormalizeAPIURL applies the whole of the CLI's normalizeApiUrl rule (cli/lib/config.js).
// It fails closed: a parse failure, an empty string or a missing host is an error.
func NormalizeAPIURL(raw string) (string, error) {
	invalid := errors.New("api_url is not a valid URL")
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", invalid
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", invalid
	}
	switch u.Scheme {
	case "https":
	case "http":
		// Equality on the hostname, never a prefix or substring test. url.Hostname() strips the
		// brackets from [::1].
		switch u.Hostname() {
		case "127.0.0.1", "localhost", "::1":
		default:
			return "", errors.New("api_url must use https, except for 127.0.0.1, localhost and [::1]")
		}
	default:
		return "", errors.New("api_url must use https, except for 127.0.0.1, localhost and [::1]")
	}
	// Userinfo, query and fragment are dropped and never reported.
	out := url.URL{Scheme: u.Scheme, Host: u.Host, Path: strings.TrimRight(u.Path, "/")}
	return out.String(), nil
}

// New builds a client. apiURL is normalized; token must be non-empty.
func New(apiURL, token, version string) (*Client, error) {
	base, err := NormalizeAPIURL(apiURL)
	if err != nil {
		return nil, err
	}
	if token == "" {
		return nil, errors.New("an ohapi API token is required")
	}
	u, _ := url.Parse(base)
	return &Client{
		base:      base,
		origin:    u.Scheme + "://" + u.Host,
		token:     token,
		userAgent: "terraform-provider-ohapi/" + version,
		http: &http.Client{
			Timeout: requestTimeout,
			// A 3xx would replay the bearer token to another origin.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		Sleep: sleepCtx,
	}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// BaseURL returns the normalized API URL (no userinfo, no query).
func (c *Client) BaseURL() string { return c.base }

// Path builds /api/v1/... from segments, escaping each one. A segment that is empty, "." or ".."
// is refused: new URL() style normalisation would change which endpoint is addressed.
func Path(segments ...string) (string, error) {
	var b strings.Builder
	b.WriteString("/api/v1")
	for _, s := range segments {
		if s == "" || s == "." || s == ".." {
			return "", errors.New("invalid path segment")
		}
		b.WriteString("/")
		b.WriteString(url.PathEscape(s))
	}
	return b.String(), nil
}

// Do sends one request. headers are per request. body, when non-nil, is sent as JSON. out, when
// non-nil, receives a 2xx JSON body. A 202 returns *Pending; any other non-2xx returns *APIError.
func (c *Client) Do(ctx context.Context, method, path string, headers map[string]string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return errors.New("could not encode the request body")
		}
	}

	for attempt := 0; ; attempt++ {
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
		if err != nil {
			return errors.New("could not build the request")
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}

		resp, err := c.http.Do(req)
		if err != nil {
			// The error text of a *url.Error carries the URL; ours has no userinfo or token, but
			// keep to the method and path only.
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("%s %s failed: the request did not complete", method, path)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("%s %s failed: could not read the response", method, path)
		}

		if resp.StatusCode == http.StatusTooManyRequests && attempt < maxRetries {
			if err := c.Sleep(ctx, retryAfter(resp.Header.Get("Retry-After"))); err != nil {
				return err
			}
			continue
		}

		switch {
		case resp.StatusCode == http.StatusAccepted:
			return c.pending(raw, resp.Header.Get("Location"))
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			if out == nil || len(bytes.TrimSpace(raw)) == 0 {
				return nil
			}
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("%s %s: the response was not the expected JSON", method, path)
			}
			return nil
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			return &APIError{Status: resp.StatusCode, Message: fmt.Sprintf("Request failed with HTTP %d (redirects are not followed)", resp.StatusCode)}
		default:
			return &APIError{Status: resp.StatusCode, Message: errorMessage(raw, resp.StatusCode)}
		}
	}
}

// retryAfter reads delta-seconds or an HTTP-date. Anything else, or a date in the past, is one second.
func retryAfter(header string) time.Duration {
	header = strings.TrimSpace(header)
	seconds, err := strconv.Atoi(header)
	if err != nil {
		seconds = 1
		if when, derr := http.ParseTime(header); derr == nil {
			seconds = int(time.Until(when).Round(time.Second) / time.Second)
		}
	}
	if seconds < 1 {
		seconds = 1
	}
	d := time.Duration(seconds) * time.Second
	if d > maxRetryAfter {
		d = maxRetryAfter
	}
	return d
}

func errorMessage(raw []byte, status int) string {
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &body) == nil && strings.TrimSpace(body.Error) != "" {
		msg := body.Error
		if len(msg) > maxMessageBytes {
			msg = msg[:maxMessageBytes]
		}
		return msg
	}
	return fmt.Sprintf("HTTP %d", status)
}

// pending reads the change request id from the body, falling back to the Location header. The
// header is a path (/api/v1/change-requests/{id}); only its last segment is used and it is never
// requested or followed.
func (c *Client) pending(raw []byte, location string) error {
	var body struct {
		ChangeRequestID string `json:"changeRequestId"`
	}
	_ = json.Unmarshal(raw, &body)
	id := body.ChangeRequestID
	if id == "" && location != "" {
		if u, err := url.Parse(location); err == nil {
			if i := strings.LastIndex(u.Path, "/"); i >= 0 {
				id = u.Path[i+1:]
			}
		}
	}
	if id == "" {
		return &APIError{Status: http.StatusAccepted, Message: "The write was queued for approval, but the server returned no change request id"}
	}
	return &Pending{ChangeRequestID: id}
}
