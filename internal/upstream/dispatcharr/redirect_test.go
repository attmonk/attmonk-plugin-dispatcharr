package dispatcharr

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAPIClientRefusesRedirectToAnotherHost(t *testing.T) {
	t.Parallel()

	for _, location := range []string{"http://169.254.169.254/latest/meta-data/", "http://127.0.0.2:9/api/accounts/users/me/"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, location, http.StatusFound)
		}))
		err := NewAPIKeyClient(server.URL, "hunter2secret").TestConnection(t.Context())
		server.Close()
		if err == nil {
			t.Fatalf("redirect to %s should be refused", location)
		}
		for _, leaked := range []string{location, "169.254", "127.0.0.2", "hunter2secret", server.URL} {
			if strings.Contains(err.Error(), leaked) {
				t.Fatalf("error leaked %q: %v", leaked, err)
			}
		}
	}
}

func TestAPIClientFollowsSameHostRedirect(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/accounts/users/me/" {
			http.Redirect(w, r, "/moved/me/", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)

	if err := NewAPIKeyClient(server.URL, "key").TestConnection(t.Context()); err != nil {
		t.Fatalf("same-host redirect should be followed: %v", err)
	}
}
