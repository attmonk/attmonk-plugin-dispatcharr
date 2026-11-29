package samehost

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	sharedhttp "github.com/attmonk/silo-plugins/pkg/livemedia/httpclient"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func redirectTo(req *http.Request, location string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusFound,
		Status:     "302 Found",
		Header:     http.Header{"Location": []string{location}},
		Body:       http.NoBody,
		Request:    req,
	}
}

func okResponse(req *http.Request) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: req}
}

func TestClientFollowsSameHostRedirect(t *testing.T) {
	t.Parallel()

	var served atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		served.Add(1)
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(server.Close)

	response, err := NewClient(server.URL).Get(server.URL + "/start")
	if err != nil {
		t.Fatalf("same-host redirect should be followed: %v", err)
	}
	_ = response.Body.Close()
	if served.Load() != 1 {
		t.Fatalf("redirect target was served %d times, want 1", served.Load())
	}
}

func TestClientRefusesRedirectToAnotherHost(t *testing.T) {
	t.Parallel()

	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { targetHits.Add(1) }))
	t.Cleanup(target.Close)
	// 127.0.0.1 and localhost are different hosts even on one machine.
	otherName := strings.Replace(target.URL, "127.0.0.1", "localhost", 1)

	for name, location := range map[string]string{
		"loopback by another name": otherName + "/internal",
		"loopback literal":         "http://127.0.0.2:9/internal",
		"link-local metadata":      "http://169.254.169.254/latest/meta-data/",
		"private literal":          "http://10.255.255.1/x",
		"public host":              "https://elsewhere.example/x",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, location, http.StatusFound)
			}))
			t.Cleanup(server.Close)

			_, err := NewClient(server.URL).Get(server.URL + "/player_api.php?password=hunter2secret")
			if !errors.Is(err, ErrCrossHostRedirect) {
				t.Fatalf("expected a refused redirect, got %v", err)
			}
			redacted := sharedhttp.RedactErrorURL(err).Error()
			for _, leaked := range []string{location, server.URL, "169.254", "10.255", "hunter2secret", "127.0.0.1", "localhost"} {
				if strings.Contains(redacted, leaked) {
					t.Fatalf("redacted error leaked %q: %s", leaked, redacted)
				}
			}
		})
	}
	if targetHits.Load() != 0 {
		t.Fatal("redirect target was contacted")
	}
}

func TestClientHostComparisonIgnoresCaseAndTrailingDot(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		base, location string
		want           bool
	}{
		"case":              {"http://Provider.Example", "http://provider.example/next", true},
		"trailing dot":      {"http://provider.example.", "http://provider.example/next", true},
		"trailing dot dest": {"http://provider.example", "http://provider.example./next", true},
		"port and scheme":   {"http://provider.example:8080", "https://provider.example:8443/next", true},
		"ipv6":              {"http://[::1]:8080", "http://[::1]:9090/next", true},
		"subdomain":         {"http://provider.example", "http://cdn.provider.example/next", false},
		"suffix trick":      {"http://provider.example", "http://provider.example.evil.test/next", false},
		"no host":           {"", "http://provider.example/next", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			client := NewClient(tc.base)
			client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/start" {
					return redirectTo(req, tc.location), nil
				}
				return okResponse(req), nil
			})
			start := tc.base
			if start == "" {
				start = "http://provider.example"
			}
			response, err := client.Get(start + "/start")
			if tc.want {
				if err != nil {
					t.Fatalf("redirect should be followed: %v", err)
				}
				_ = response.Body.Close()
				return
			}
			if !errors.Is(err, ErrCrossHostRedirect) {
				t.Fatalf("redirect should be refused, got %v", err)
			}
		})
	}
}

func TestClientStopsEndlessSameHostRedirects(t *testing.T) {
	t.Parallel()

	client := NewClient("http://provider.example")
	client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return redirectTo(req, "/again"), nil
	})
	if _, err := client.Get("http://provider.example/again"); err == nil {
		t.Fatal("expected the redirect loop to stop")
	}
}

func TestClientKeepsEnvironmentProxy(t *testing.T) {
	t.Parallel()

	// A nil transport means http.DefaultTransport, which honours HTTP_PROXY.
	if client := NewClient("http://provider.example"); client.Transport != nil {
		t.Fatalf("API clients must keep the default transport, got %T", client.Transport)
	}
}
