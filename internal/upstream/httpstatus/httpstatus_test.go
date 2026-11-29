package httpstatus

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestParseRetryAfter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{"empty", "", 0},
		{"seconds", "42", 42 * time.Second},
		{"padded", " 7 ", 7 * time.Second},
		{"zero", "0", 0},
		{"negative", "-5", 0},
		{"garbage", "soon", 0},
		{"fractional is not a valid value", "1.5", 0},
		{"capped", "999999999999", MaxRetryAfter},
		{"http date", now.Add(90 * time.Second).UTC().Format(http.TimeFormat), 90 * time.Second},
		{"past http date", now.Add(-time.Minute).UTC().Format(http.TimeFormat), 0},
		{"far future http date is capped", now.Add(48 * time.Hour).UTC().Format(http.TimeFormat), MaxRetryAfter},
	}
	for _, tc := range cases {
		if got := ParseRetryAfter(tc.value, now); got != tc.want {
			t.Errorf("%s: ParseRetryAfter(%q) = %v, want %v", tc.name, tc.value, got, tc.want)
		}
	}
}

func TestNewKeepsMessageAndReadsRetryAfter(t *testing.T) {
	t.Parallel()
	response := &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": []string{"12"}}}
	err := New(response, "unexpected status 429: slow down")
	if err.Error() != "unexpected status 429: slow down" || err.Status != 429 || err.RetryAfter != 12*time.Second {
		t.Fatalf("unexpected error: %+v", err)
	}
	wrapped := fmt.Errorf("outer: %w", err)
	got, ok := As(wrapped)
	if !ok || got.Status != 429 {
		t.Fatalf("As did not find the status error: %v %v", got, ok)
	}
	if _, ok := As(fmt.Errorf("plain")); ok {
		t.Fatal("As matched a plain error")
	}
	if nilResponse := New(nil, "x"); nilResponse.Status != 0 || nilResponse.RetryAfter != 0 {
		t.Fatalf("nil response: %+v", nilResponse)
	}
}
