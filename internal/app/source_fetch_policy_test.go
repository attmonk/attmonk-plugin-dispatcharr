package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/config"
	sharedhttp "github.com/attmonk/silo-plugins/pkg/livemedia/httpclient"
)

func TestSourceFetchFollowsThreeRedirectsAndRefusesTheFourth(t *testing.T) {
	t.Parallel()

	// /hop/0 redirects to /hop/1 and so on; the chain ends at /done.
	chain := func(length int) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var hop int
			if _, err := fmt.Sscanf(r.URL.Path, "/hop/%d", &hop); err != nil {
				_, _ = w.Write([]byte(sourceTestPlaylist))
				return
			}
			next := fmt.Sprintf("/hop/%d", hop+1)
			if hop+1 >= length {
				next = "/done"
			}
			http.Redirect(w, r, next, http.StatusFound)
		}))
		t.Cleanup(server.Close)
		return server
	}

	for name, tc := range map[string]struct {
		redirects int
		wantErr   bool
	}{
		"three redirects are followed": {redirects: 3},
		"a fourth redirect is refused": {redirects: 4, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			server := chain(tc.redirects)
			settings := config.Settings{SourceMode: config.SourceModeM3UXMLTV, M3UURL: server.URL + "/hop/0?token=" + sourceTestSecret}
			data, err := NewService(Dependencies{}).fetchURL(withSourceHosts(context.Background(), settings), settings.M3UURL)
			if !tc.wantErr {
				if err != nil || string(data) != sourceTestPlaylist {
					t.Fatalf("expected the playlist after %d redirects: %q, %v", tc.redirects, data, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "stopped after 3 redirects") {
				t.Fatalf("expected the redirect limit to stop the fetch, got %v", err)
			}
			assertNoURLInError(t, err, settings.M3UURL)
		})
	}
}

// stubTransport answers a request for the first host with a redirect to a
// public host, and that host with the playlist. Nothing touches the network.
type stubTransport struct{ requested []string }

func (s *stubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s.requested = append(s.requested, req.URL.Host)
	if req.URL.Host == "provider.example" {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"https://cdn.public.example/playlist.m3u"}},
			Body:       http.NoBody,
			Request:    req,
		}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(sourceTestPlaylist)), Request: req}, nil
}

func TestSourceClientAllowsRedirectToAPublicHost(t *testing.T) {
	t.Parallel()

	// Many providers hand the playlist off to a CDN, so a redirect to another
	// host is fine; only the dial guard decides whether its address is allowed.
	client := NewSourceClient(time.Minute, "provider.example")
	stub := &stubTransport{}
	client.Transport = stub

	response, err := client.Get("https://provider.example/playlist.m3u")
	if err != nil {
		t.Fatalf("redirect to a public host should be followed: %v", err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if string(body) != sourceTestPlaylist {
		t.Fatalf("unexpected body %q", body)
	}
	if strings.Join(stub.requested, ",") != "provider.example,cdn.public.example" {
		t.Fatalf("expected the CDN to be requested after the redirect, got %v", stub.requested)
	}
}

func TestResolvePlaybackFailsClosedWithoutSourceHosts(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	playlist := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(sourceTestPlaylist))
	}))
	t.Cleanup(playlist.Close)
	service := NewService(Dependencies{})
	settings := config.Settings{SourceMode: config.SourceModeM3UXMLTV, M3UURL: playlist.URL + "/playlist.m3u?token=" + sourceTestSecret, EPGXMLURL: playlist.URL + "/guide.xml"}

	// A context that carries no source hosts allows no private address, so
	// the loopback playlist is refused before any request is made.
	_, err := service.fetchURL(context.Background(), settings.M3UURL)
	if !errors.Is(err, sharedhttp.ErrBlockedAddress) {
		t.Fatalf("a bare context must fail closed, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("refused fetch reached the server %d times", hits.Load())
	}

	// ResolvePlayback builds its own host list from the settings it is given,
	// so the configured playlist resolves even though the caller's context
	// carries none.
	resolved, err := service.ResolvePlayback(context.Background(), settings, 1)
	if err != nil || resolved != "https://streams.example/live/news-hd.m3u8" {
		t.Fatalf("configured playlist should resolve: %q, %v", resolved, err)
	}
}

func TestSourceFetchErrorHidesHostsAndAddresses(t *testing.T) {
	t.Parallel()

	const host = "provider.example"
	target := "https://" + host + "/playlist.m3u?token=" + sourceTestSecret
	dnsError := &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	opError := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP("203.0.113.7"), Port: 8443}, Err: syscall.ECONNREFUSED}
	wrappedOp := &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "server misbehaving", Name: host}}

	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"dns error":         {dnsError, "host not found"},
		"op error":          {opError, "connection failed"},
		"op error over dns": {wrappedOp, "host not found"},
		"url error dns":     {&url.Error{Op: "Get", URL: target, Err: dnsError}, "host not found"},
		"url error op":      {&url.Error{Op: "Get", URL: target, Err: opError}, "connection failed"},
		"wrapped url error": {fmt.Errorf("fetch: %w", &url.Error{Op: "Get", URL: target, Err: opError}), "connection failed"},
		"wrapped dns":       {fmt.Errorf("lookup %s: %w", host, dnsError), "host not found"},
		"nested url error":  {&url.Error{Op: "Get", URL: target, Err: fmt.Errorf("tls: %w", opError)}, "connection failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := SourceFetchError(tc.err)
			if !strings.Contains(got.Error(), tc.want) {
				t.Fatalf("message %q should say %q", got, tc.want)
			}
			for _, leaked := range []string{host, "203.0.113", "8443", sourceTestSecret, "dial", "tcp", "refused", "http"} {
				if strings.Contains(got.Error(), leaked) {
					t.Fatalf("message %q leaked %q", got, leaked)
				}
			}
			if !errors.Is(got, tc.err) {
				t.Fatalf("the original error should stay reachable through Unwrap")
			}
		})
	}

	if SourceFetchError(nil) != nil {
		t.Fatal("nil must stay nil")
	}
	blocked := SourceFetchError(&url.Error{Op: "Get", URL: target, Err: &net.OpError{Op: "dial", Err: sharedhttp.ErrBlockedAddress}})
	if !errors.Is(blocked, sharedhttp.ErrBlockedAddress) || strings.Contains(blocked.Error(), host) {
		t.Fatalf("a refused address keeps its own message: %v", blocked)
	}
}
