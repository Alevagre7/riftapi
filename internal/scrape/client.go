package scrape

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultClientTimeout = 30 * time.Second
	maxResponseBytes     = 32 << 20
	maxRetryAfter        = 30 * time.Second
)

// ClientConfig is the configuration for the HTTP client. Build it from
// env vars in the caller; the scrape package does not read the env
// directly.
type ClientConfig struct {
	BaseURL    string        // e.g. "https://playriftbound.com"
	UserAgent  string        // e.g. "riftapi/0.1 (+https://...)"
	Timeout    time.Duration // per-request; 30s is a good default
	MaxRetries int           // 0 means no retries; 2 is a good default
}

// Client fetches the upstream card gallery. One Client per process is
// sufficient; the underlying http.Client is safe for concurrent use.
type Client struct {
	cfg        ClientConfig
	httpClient *http.Client
}

// NewClient returns a Client that issues requests with the supplied
// configuration.
func NewClient(cfg ClientConfig) *Client {
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultClientTimeout
	}
	if cfg.MaxRetries < 0 {
		cfg.MaxRetries = 0
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &Client{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: cfg.Timeout,
		},
	}
}

// Fetch GETs the card gallery HTML and returns the response body.
func (c *Client) Fetch(ctx context.Context) ([]byte, error) {
	return c.fetchURL(ctx, c.URL())
}

// FetchNextData GETs Next.js's JSON data endpoint for the card gallery
// (/_next/data/{buildID}/en-us/card-gallery.json), which is served from an
// independent edge cache entry and provides a fast second render when the HTML
// response contains an upstream pagination-boundary duplicate.
func (c *Client) FetchNextData(ctx context.Context, buildID string) ([]byte, error) {
	u := c.NextDataURL(buildID)
	if u == "" {
		return nil, fmt.Errorf("empty Next.js build ID")
	}
	return c.fetchURL(ctx, u)
}

// fetchURL GETs targetURL and returns the response body. It retries on
// network errors, per-request timeouts (while the caller's ctx remains live),
// HTTP 429 (honoring Retry-After, capped at maxRetryAfter), and 5xx responses
// with exponential backoff. It does NOT retry on other 4xx statuses.
//
// On retry exhaustion, returns the last error wrapped with a
// "giving up after N attempts" prefix.
func (c *Client) fetchURL(ctx context.Context, targetURL string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var (
		lastErr    error
		retryDelay time.Duration
	)

	for attempt := 0; attempt <= c.cfg.MaxRetries; attempt++ {
		if attempt > 0 {
			wait := retryDelay
			if wait <= 0 {
				wait = backoffDelay(attempt)
			}
			retryDelay = 0
			if err := sleepWithContext(ctx, wait); err != nil {
				return nil, err
			}
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if err != nil {
			return nil, fmt.Errorf("creating request: %w", err)
		}
		req.Header.Set("User-Agent", c.cfg.UserAgent)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			// Only abort retries when the caller's parent context is done;
			// a per-request http.Client.Timeout error must remain retryable.
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = fmt.Errorf("request failed: %w", err)
			continue
		}

		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		closeErr := resp.Body.Close()
		if readErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = fmt.Errorf("reading body: %w", readErr)
			continue
		}
		if closeErr != nil {
			lastErr = fmt.Errorf("closing response body: %w", closeErr)
			continue
		}
		if len(body) > maxResponseBytes {
			return nil, fmt.Errorf("response body exceeds %d bytes", maxResponseBytes)
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return body, nil
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			retryDelay = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
			lastErr = fmt.Errorf("unexpected status %d: %s", resp.StatusCode, responseSummary(body))
			continue
		}

		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return nil, fmt.Errorf("unexpected status %d: %s", resp.StatusCode, responseSummary(body))
		}

		// 5xx or other server-issue status: retry.
		lastErr = fmt.Errorf("unexpected status %d: %s", resp.StatusCode, responseSummary(body))
	}

	return nil, fmt.Errorf("giving up after %d attempts: %w", c.cfg.MaxRetries+1, lastErr)
}

func backoffDelay(attempt int) time.Duration {
	shift := attempt - 1
	if shift > 5 {
		shift = 5
	}
	wait := 500 * time.Millisecond * time.Duration(1<<shift)
	jitter := time.Duration(rand.Int63n(int64(wait)/5)) - wait/10
	return wait + jitter
}

func parseRetryAfter(header string, now time.Time) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0
	}
	var d time.Duration
	if secs, err := strconv.Atoi(header); err == nil {
		if secs <= 0 {
			return 0
		}
		d = time.Duration(secs) * time.Second
	} else if t, err := http.ParseTime(header); err == nil {
		d = t.Sub(now)
		if d <= 0 {
			return 0
		}
	} else {
		return 0
	}
	if d > maxRetryAfter {
		return maxRetryAfter
	}
	return d
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// URL returns the gallery URL the client is configured to fetch.
func (c *Client) URL() string {
	return c.cfg.BaseURL + "/en-us/card-gallery/"
}

// NextDataURL returns the Next.js JSON data URL for buildID, or "" if buildID
// is empty.
func (c *Client) NextDataURL(buildID string) string {
	buildID = strings.TrimSpace(buildID)
	if buildID == "" {
		return ""
	}
	return c.cfg.BaseURL + "/_next/data/" + url.PathEscape(buildID) + "/en-us/card-gallery.json"
}

func responseSummary(body []byte) string {
	const maxSummaryBytes = 2048
	if len(body) > maxSummaryBytes {
		return string(body[:maxSummaryBytes]) + "…"
	}
	return string(body)
}
