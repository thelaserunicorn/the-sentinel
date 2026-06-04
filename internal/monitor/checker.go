// Package monitor performs the actual HTTP/HTTPS health probes.
// The check is intentionally simple: one request, a fixed timeout, and a
// binary UP/DOWN outcome.
package monitor

import (
	"context"
	"net/http"
	"time"
)

// Result is the outcome of a single probe.
type Result struct {
	Up        bool
	When      time.Time
	LatencyMs int64 // wall-clock duration of the request; 0 if it never connected
}

// Checker issues probes. It is safe for concurrent use because
// http.Client is concurrency-safe.
type Checker struct {
	client *http.Client
}

// New returns a Checker with a sensible per-request timeout. The underlying
// transport reuses connections and follows up to 5 redirects so monitoring
// of HTTP → HTTPS endpoints just works.
func New(timeout time.Duration) *Checker {
	return &Checker{
		client: &http.Client{
			Timeout: timeout,
		},
	}
}

// Probe performs a single GET against url. We use GET (not HEAD) because
// some misconfigured servers reply to HEAD with 4xx/5xx even when the site
// itself is healthy, which would produce false-down alerts.
func (c *Checker) Probe(ctx context.Context, url string) Result {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Result{Up: false, When: time.Now().UTC()}
	}
	// A descriptive User-Agent makes it easy to identify probe traffic in
	// upstream access logs without any privacy concerns.
	req.Header.Set("User-Agent", "the-sentinel/1.0 (+health-check)")
	req.Header.Set("Accept", "*/*")

	resp, err := c.client.Do(req)
	if err != nil {
		// Don't pollute the latency average with a connection failure
		// (it could be 0ms or full timeout — neither is a useful number).
		return Result{Up: false, When: time.Now().UTC()}
	}
	defer resp.Body.Close()
	// Drain a small portion of the body so the connection can be reused
	// from the keep-alive pool. Limit to 4 KiB — we don't care about the
	// payload, only that the server actually responded.
	_, _ = copyDiscard(resp.Body, 4096)

	return Result{
		Up:        resp.StatusCode >= 200 && resp.StatusCode < 400,
		When:      time.Now().UTC(),
		LatencyMs: time.Since(start).Milliseconds(),
	}
}

// copyDiscard is a tiny helper to avoid pulling in io.Copy just for this.
func copyDiscard(r interface{ Read(p []byte) (int, error) }, max int64) (int64, error) {
	buf := make([]byte, 1024)
	var total int64
	for total < max {
		n, err := r.Read(buf)
		total += int64(n)
		if err != nil {
			return total, err
		}
	}
	return total, nil
}
