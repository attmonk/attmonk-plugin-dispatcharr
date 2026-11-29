package xtream

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/httpstatus"
)

// Admin Test reads the provider's status, so Xtream rate limits and rejections
// must reach it typed, with the error text callers already match unchanged.
func TestXtreamErrorsCarryTheStatusAndRetryAfter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status     int
		retryAfter string
		want       time.Duration
	}{
		{http.StatusTooManyRequests, "17", 17 * time.Second},
		{http.StatusForbidden, "", 0},
	} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tc.retryAfter != "" {
				w.Header().Set("Retry-After", tc.retryAfter)
			}
			http.Error(w, "provider says no", tc.status)
		}))
		err := NewClient(upstream.URL, "viewer", "secret-password").TestConnection(t.Context())
		upstream.Close()
		statusErr, ok := httpstatus.As(err)
		if !ok || statusErr.Status != tc.status || statusErr.RetryAfter != tc.want {
			t.Fatalf("status %d: got %v (%+v)", tc.status, err, statusErr)
		}
		if strings.Contains(err.Error(), "secret-password") || strings.Contains(err.Error(), "provider says no") {
			t.Fatalf("the error must not carry the password or the provider's body: %q", err.Error())
		}
	}
}
