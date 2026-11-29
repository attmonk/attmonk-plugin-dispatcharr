// Package httpstatus carries an upstream HTTP failure as a typed error, so the
// admin routes can tell a rate limit or a rejected login from a network
// failure without parsing error text.
package httpstatus

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// MaxRetryAfter caps how long an upstream can ask the admin to wait. A hostile
// or broken server could otherwise lock the Test button for days.
const MaxRetryAfter = time.Hour

// Error is a non-2xx upstream response. Error() returns the message the
// caller built, so existing error text does not change. RetryAfter is zero
// unless the response carried a usable Retry-After header.
type Error struct {
	Status     int
	RetryAfter time.Duration
	msg        string
}

func (e *Error) Error() string {
	if e == nil {
		return "unexpected upstream status"
	}
	return e.msg
}

// New builds an Error for response, with msg as its text. response may be nil.
func New(response *http.Response, msg string) *Error {
	e := &Error{msg: msg}
	if response != nil {
		e.Status = response.StatusCode
		e.RetryAfter = ParseRetryAfter(response.Header.Get("Retry-After"), time.Now())
	}
	return e
}

// As returns the Error in err's chain, if any.
func As(err error) (*Error, bool) {
	var statusErr *Error
	if errors.As(err, &statusErr) && statusErr != nil {
		return statusErr, true
	}
	return nil, false
}

// ParseRetryAfter reads a Retry-After value, which is either a whole number of
// seconds or an HTTP date. It returns 0 for a missing, malformed, negative or
// past value, and caps the result at MaxRetryAfter.
func ParseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	var wait time.Duration
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		if seconds > int64(MaxRetryAfter/time.Second) {
			return MaxRetryAfter
		}
		wait = time.Duration(seconds) * time.Second
	} else if when, err := http.ParseTime(value); err == nil {
		wait = when.Sub(now)
		if wait <= 0 {
			return 0
		}
	} else {
		return 0
	}
	if wait > MaxRetryAfter {
		return MaxRetryAfter
	}
	return wait
}
