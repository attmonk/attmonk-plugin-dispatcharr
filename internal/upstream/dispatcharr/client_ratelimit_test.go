package dispatcharr

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/httpstatus"
)

func TestTestConnectionSurfacesRateLimitWithRetryAfter(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "17")
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}))
	defer upstream.Close()

	err := NewAPIKeyClient(upstream.URL, "key-value-1234567890").TestConnection(t.Context())
	statusErr, ok := httpstatus.As(err)
	if !ok || statusErr.Status != http.StatusTooManyRequests || statusErr.RetryAfter != 17*time.Second {
		t.Fatalf("expected a 429 status error with Retry-After 17s, got %v (%+v)", err, statusErr)
	}
	// The text the old callers saw is unchanged.
	if !strings.HasPrefix(err.Error(), "unexpected status 429") {
		t.Fatalf("error text changed: %q", err.Error())
	}
}

func TestLoginSurfacesRateLimitWithoutRetryAfter(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "too many", http.StatusTooManyRequests)
	}))
	defer upstream.Close()

	err := NewLoginClient(upstream.URL, "admin", "pw").TestConnection(t.Context())
	statusErr, ok := httpstatus.As(err)
	if !ok || statusErr.Status != http.StatusTooManyRequests || statusErr.RetryAfter != 0 {
		t.Fatalf("expected a 429 status error without Retry-After, got %v (%+v)", err, statusErr)
	}
}
