package wyzeapi

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Wyze blocks an address that repeats a failed login, so each failure
// doubles the wait from loginPauseMin to loginPauseMax. A rate limit waits
// for the time Wyze asks for, or rateLimitPause.
const (
	loginPauseMin     = 30 * time.Second
	loginPauseMax     = 15 * time.Minute
	rateLimitPause    = 15 * time.Minute
	rateLimitPauseMax = 24 * time.Hour
)

// loginPause holds the wait between failed logins.
type loginPause struct {
	fails int
	until time.Time
	err   error
}

// check returns a *LoginPausedError while the pause runs.
func (p *loginPause) check(now time.Time) error {
	if now.Before(p.until) {
		return &LoginPausedError{Until: p.until, Err: p.err}
	}
	return nil
}

// failed records a failure and returns the wait before the next attempt. A
// request that got no reply does not count.
func (p *loginPause) failed(now time.Time, err error) time.Duration {
	if _, ok := errors.AsType[*networkError](err); ok {
		return 0
	}
	p.fails++
	wait := loginPauseMax
	if p.fails < 6 {
		wait = min(loginPauseMin<<(p.fails-1), loginPauseMax)
	}
	if limit, ok := errors.AsType[*RateLimitError](err); ok {
		wait = limit.wait()
	}
	p.until, p.err = now.Add(wait), err
	return wait
}

// LoginPausedError is a call that did not go to Wyze because an earlier
// login failed and its wait has not ended.
type LoginPausedError struct {
	Until time.Time
	Err   error // the login failure
}

func (e *LoginPausedError) Error() string {
	return fmt.Sprintf("Wyze login paused until %s: %v", e.Until.Format(time.RFC3339), e.Err)
}

func (e *LoginPausedError) Unwrap() error { return e.Err }

// IsBackoff says whether err means that more Wyze calls now are useless:
// a rate limit or a paused login.
func IsBackoff(err error) bool {
	return BackoffWait(err) > 0
}

// BackoffWait is how long to make no more Wyze calls after err; 0 when err
// is not a rate limit or a paused login.
func BackoffWait(err error) time.Duration {
	if paused, ok := errors.AsType[*LoginPausedError](err); ok {
		return max(time.Until(paused.Until), time.Second)
	}
	if limit, ok := errors.AsType[*RateLimitError](err); ok {
		return limit.wait()
	}
	return 0
}

// wait is the time Wyze asked for, or rateLimitPause.
func (e *RateLimitError) wait() time.Duration {
	if e.RetryAfter <= 0 {
		return rateLimitPause
	}
	return min(e.RetryAfter, rateLimitPauseMax)
}

// retryAfter reads a Retry-After header: seconds or an HTTP date. 0 is
// none.
func retryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(min(max(n, 0), int(rateLimitPauseMax/time.Second))) * time.Second
	}
	return untilTime(http.TimeFormat, v)
}

// untilTime is the wait until the time v in layout; 0 when v does not parse
// or is past.
func untilTime(layout, v string) time.Duration {
	t, err := time.Parse(layout, v)
	if err != nil {
		return 0
	}
	return max(time.Until(t), 0)
}
