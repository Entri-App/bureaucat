package jiraimport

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
	// maxRetries bounds how often one request is retried after a rate limit or server error.
	maxRetries = 8
	// maxBackoff caps the wait between retries when Jira sends no Retry-After.
	maxBackoff = 60 * time.Second
	// maxErrorBody is how much of an error response is kept for the error message.
	maxErrorBody = 2048
)

// ErrNotFound is returned for a 404 response.
var ErrNotFound = errors.New("not found")

// statusError is a non-2xx Jira response that was not retried.
type statusError struct {
	Status int
	Method string
	Path   string
	Body   string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("jira %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

// Client calls the Jira Cloud REST APIs with basic auth (account email + API token).
type Client struct {
	baseURL *url.URL
	email   string
	token   string
	http    *http.Client
	sleep   func(context.Context, time.Duration) error
}

// NewClient returns a client for the site at baseURL, e.g. https://example.atlassian.net.
func NewClient(baseURL, email, token string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("invalid Jira URL %q", baseURL)
	}
	if email == "" || token == "" {
		return nil, errors.New("a Jira account email and API token are required")
	}
	return &Client{
		baseURL: u,
		email:   email,
		token:   token,
		http:    &http.Client{Timeout: 5 * time.Minute},
		sleep:   sleepCtx,
	}, nil
}

// BaseURL returns the site URL without a trailing slash.
func (c *Client) BaseURL() string { return c.baseURL.String() }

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

// getJSON GETs path (relative to the site, may carry a query) and decodes the JSON response into out.
func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	return c.doJSON(ctx, http.MethodGet, path, nil, out)
}

// postJSON POSTs body as JSON and decodes the JSON response into out.
func (c *Client) postJSON(ctx context.Context, path string, body, out any) error {
	return c.doJSON(ctx, http.MethodPost, path, body, out)
}

func (c *Client) doJSON(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	resp, err := c.do(ctx, method, c.resolve(path), payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("jira %s %s: decoding response: %w", method, path, err)
	}
	return nil
}

// download GETs an absolute URL (e.g. an attachment's content link) and returns the open body.
// Go's client drops the Authorization header when Jira redirects to its media host, which
// serves a signed URL, so the credentials never leave the site.
func (c *Client) download(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	resp, err := c.do(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (c *Client) resolve(path string) string {
	ref, err := url.Parse(path)
	if err != nil {
		return c.baseURL.String() + path
	}
	return c.baseURL.ResolveReference(ref).String()
}

// do sends one request, retrying on 429 and 5xx with Retry-After or exponential backoff.
// The caller closes the body of a successful response.
func (c *Client) do(ctx context.Context, method, target string, payload []byte) (*http.Response, error) {
	backoff := time.Second
	for attempt := 0; ; attempt++ {
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, target, body)
		if err != nil {
			return nil, err
		}
		req.SetBasicAuth(c.email, c.token)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil || attempt >= maxRetries {
				return nil, err
			}
			if err := c.sleep(ctx, backoff); err != nil {
				return nil, err
			}
			backoff = nextBackoff(backoff)
			continue
		}
		if resp.StatusCode < 300 {
			return resp, nil
		}

		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		if retryable && attempt < maxRetries {
			wait := retryAfter(resp.Header.Get("Retry-After"), backoff)
			resp.Body.Close()
			if err := c.sleep(ctx, wait); err != nil {
				return nil, err
			}
			backoff = nextBackoff(backoff)
			continue
		}

		msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("jira %s %s: %w", method, req.URL.Path, ErrNotFound)
		}
		return nil, &statusError{Status: resp.StatusCode, Method: method, Path: req.URL.Path, Body: strings.TrimSpace(string(msg))}
	}
}

func nextBackoff(d time.Duration) time.Duration {
	d *= 2
	if d > maxBackoff {
		return maxBackoff
	}
	return d
}

// retryAfter reads a Retry-After header in seconds, falling back to fallback.
func retryAfter(header string, fallback time.Duration) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && secs > 0 {
		d := time.Duration(secs) * time.Second
		if d > 5*time.Minute {
			return 5 * time.Minute
		}
		return d
	}
	return fallback
}
