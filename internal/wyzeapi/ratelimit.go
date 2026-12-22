package wyzeapi

import (
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// A 429 with no wait time pauses its host for limitPauseMin, doubled to
// limitPauseMax when the next request gets a 429 too. It is not known if
// Wyze counts for each account, host or path, so the whole host waits.
const (
	limitPauseMin = time.Minute
	limitPauseMax = 15 * time.Minute
	// limitReserve is how many requests stay unused before Wyze's count
	// for a path resets.
	limitReserve = 10
)

// rateLimits holds the pauses that Wyze's answers asked for, by host after
// a 429 and by host and path when few requests remain.
type rateLimits struct {
	mu    sync.Mutex
	until map[string]time.Time
	fails map[string]int // 429s in a row, by host
}

// check returns a *RateLimitError while a pause for u runs.
func (l *rateLimits) check(u *url.URL, now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, key := range []string{u.Host, u.Host + u.Path} {
		if wait := l.until[key].Sub(now); wait > 0 {
			return &RateLimitError{RetryAfter: wait}
		}
	}
	return nil
}

// observe reads the limits in an answer. It returns a *RateLimitError when
// Wyze refused the request. An answer that says few requests remain is
// good, and only the next request to its path waits.
func (l *rateLimits) observe(u *url.URL, resp *http.Response, now time.Time) error {
	h := resp.Header
	resetBy := h.Get("X-RateLimit-Reset-By")
	wait := retryAfter(h.Get("Retry-After"))
	if wait == 0 {
		wait = min(untilTime(time.UnixDate, resetBy), rateLimitPauseMax)
	}
	remaining, err := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	counted := err == nil

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.until == nil {
		l.until, l.fails = map[string]time.Time{}, map[string]int{}
	}
	if resp.StatusCode == http.StatusTooManyRequests ||
		resp.StatusCode == http.StatusServiceUnavailable && h.Get("Retry-After") != "" {
		pause := wait
		if pause == 0 {
			// Requests that were on their way together count once.
			if !now.Before(l.until[u.Host]) {
				l.fails[u.Host]++
			}
			pause = min(limitPauseMin<<min(max(l.fails[u.Host]-1, 0), 4), limitPauseMax)
		}
		if until := now.Add(pause); until.After(l.until[u.Host]) {
			l.until[u.Host] = until
		}
		return &RateLimitError{Remaining: remaining, ResetBy: resetBy, RetryAfter: wait}
	}

	delete(l.fails, u.Host)
	reserve := limitReserve
	if limit, err := strconv.Atoi(h.Get("X-RateLimit-Limit")); err == nil {
		reserve = min(reserve, limit/10)
	}
	if counted && remaining <= reserve {
		if wait == 0 {
			wait = limitPauseMin
		}
		l.until[u.Host+u.Path] = now.Add(wait)
	}
	return nil
}

// send does one request to Wyze. While a rate limit pause runs it returns a
// *RateLimitError and sends nothing. The metrics have the requests that
// failed here; the caller records the others.
func (c *Client) send(req *http.Request) (*http.Response, error) {
	start := time.Now()
	if err := c.limits.check(req.URL, start); err != nil {
		return nil, err
	}
	record := func(status int) {
		if c.metrics != nil {
			c.metrics.record(req.URL.String(), status, time.Since(start), true)
		}
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		record(0)
		return nil, classifyNetworkError(err)
	}
	if err := c.limits.observe(req.URL, resp, time.Now()); err != nil {
		resp.Body.Close()
		record(resp.StatusCode)
		c.log.Warn().Err(err).Str("host", req.URL.Host).Str("path", req.URL.Path).Msg("Wyze rate limit; no more requests to this host for now")
		return nil, err
	}
	return resp, nil
}
