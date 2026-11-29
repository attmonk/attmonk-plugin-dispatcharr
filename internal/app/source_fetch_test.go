package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/config"
	sharedhttp "github.com/attmonk/silo-plugins/pkg/livemedia/httpclient"
)

const (
	sourceTestPlaylist = "#EXTM3U\n#EXTINF:-1 tvg-id=\"news.hd\",News HD\nhttps://streams.example/live/news-hd.m3u8\n"
	sourceTestGuide    = `<?xml version="1.0"?><tv><channel id="news.hd"><display-name>News HD</display-name></channel>` +
		`<programme start="20231114221320 +0000" stop="20231114231320 +0000" channel="news.hd"><title>Morning News</title></programme></tv>`
	sourceTestSecret = "hunter2secret"
)

// countingServer answers every request with body and counts the requests.
func countingServer(t *testing.T, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server, &hits
}

// assertNoURLInError fails if err mentions any part of the requested URL.
func assertNoURLInError(t *testing.T, err error, rawURL string) {
	t.Helper()
	parsed, parseErr := url.Parse(rawURL)
	if parseErr != nil {
		t.Fatalf("parse %q: %v", rawURL, parseErr)
	}
	message := err.Error()
	for _, leaked := range []string{sourceTestSecret, parsed.Host, parsed.Port(), "/playlist.m3u", "/guide.xml", "http://", "https://"} {
		if leaked != "" && strings.Contains(message, leaked) {
			t.Fatalf("error leaked %q from the request URL: %v", leaked, err)
		}
	}
}

func TestM3UFetchRefusesLoopbackThatIsNotConfigured(t *testing.T) {
	t.Parallel()

	server, hits := countingServer(t, sourceTestPlaylist)
	target := server.URL + "/playlist.m3u?token=" + sourceTestSecret
	service := NewService(Dependencies{})

	// No configured hosts at all: the fetch fails closed.
	_, err := service.fetchURL(context.Background(), target)
	if !errors.Is(err, sharedhttp.ErrBlockedAddress) {
		t.Fatalf("expected a refused address, got %v", err)
	}
	assertNoURLInError(t, err, target)

	// A different configured host does not exempt this one.
	other := config.Settings{SourceMode: config.SourceModeM3UXMLTV, M3UURL: "https://provider.example/playlist.m3u"}
	_, err = service.fetchURL(withSourceHosts(context.Background(), other), target)
	if !errors.Is(err, sharedhttp.ErrBlockedAddress) {
		t.Fatalf("expected a refused address with other hosts configured, got %v", err)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("refused fetch reached the server %d times", got)
	}
}

func TestXMLTVFetchRefusesLoopbackThatIsNotConfigured(t *testing.T) {
	t.Parallel()

	server, hits := countingServer(t, sourceTestGuide)
	target := server.URL + "/guide.xml?token=" + sourceTestSecret
	service := NewService(Dependencies{})

	_, err := service.fetchXMLTV(context.Background(), target, "epg", nil)
	if !errors.Is(err, sharedhttp.ErrBlockedAddress) {
		t.Fatalf("expected a refused address, got %v", err)
	}
	assertNoURLInError(t, err, target)
	if got := hits.Load(); got != 0 {
		t.Fatalf("refused fetch reached the server %d times", got)
	}
}

func TestSourceFetchAllowsConfiguredLANHosts(t *testing.T) {
	t.Parallel()

	playlist, _ := countingServer(t, sourceTestPlaylist)
	guide, _ := countingServer(t, sourceTestGuide)
	settings := config.Settings{
		SourceMode:      config.SourceModeM3UXMLTV,
		M3UURL:          playlist.URL + "/playlist.m3u",
		EPGXMLURL:       guide.URL + "/guide.xml",
		ChannelRefreshH: 24,
		EPGRefreshH:     6,
	}
	service := NewService(Dependencies{})
	ctx := withSourceHosts(context.Background(), settings)

	data, err := service.fetchURL(ctx, settings.M3UURL)
	if err != nil || string(data) != sourceTestPlaylist {
		t.Fatalf("configured playlist host should be allowed: %q, %v", data, err)
	}
	doc, err := service.fetchXMLTV(ctx, settings.EPGXMLURL, "", nil)
	if err != nil || len(doc.Programmes) != 1 {
		t.Fatalf("configured guide host should be allowed: %+v, %v", doc, err)
	}

	// The public entry point wires the same allowance into its fetches.
	if err := service.TestConnection(context.Background(), settings); err != nil {
		t.Fatalf("TestConnection with configured LAN hosts: %v", err)
	}
}

func TestSourceFetchRefusesRedirectsToPrivateAddresses(t *testing.T) {
	t.Parallel()

	internal, internalHits := countingServer(t, "internal secret")
	// localhost and 127.0.0.1 are different hosts, so allowing one must not
	// allow a redirect to the other.
	internalByName := strings.Replace(internal.URL, "127.0.0.1", "localhost", 1)

	for name, location := range map[string]string{
		"loopback by another name": internalByName + "/playlist.m3u",
		"link-local metadata":      "http://169.254.169.254/latest/meta-data/",
		"private literal":          "http://10.255.255.1/playlist.m3u",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var redirects atomic.Int32
			configured := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				redirects.Add(1)
				http.Redirect(w, r, location, http.StatusFound)
			}))
			t.Cleanup(configured.Close)
			target := configured.URL + "/playlist.m3u?token=" + sourceTestSecret
			settings := config.Settings{SourceMode: config.SourceModeM3UXMLTV, M3UURL: target, EPGXMLURL: configured.URL + "/guide.xml"}
			service := NewService(Dependencies{})
			ctx := withSourceHosts(context.Background(), settings)

			before := internalHits.Load()
			_, err := service.fetchURL(ctx, target)
			if !errors.Is(err, sharedhttp.ErrBlockedAddress) {
				t.Fatalf("expected the redirect to be refused at dial time, got %v", err)
			}
			assertNoURLInError(t, err, target)
			assertNoURLInError(t, err, location)
			if redirects.Load() != 1 {
				t.Fatalf("configured host should have been asked once, got %d", redirects.Load())
			}
			if internalHits.Load() != before {
				t.Fatal("redirect target was contacted")
			}

			_, err = service.fetchXMLTV(ctx, configured.URL+"/guide.xml?token="+sourceTestSecret, "", nil)
			if !errors.Is(err, sharedhttp.ErrBlockedAddress) {
				t.Fatalf("expected the guide redirect to be refused, got %v", err)
			}
			if internalHits.Load() != before {
				t.Fatal("guide redirect target was contacted")
			}
		})
	}
}

func TestSourceFetchRefusesNonHTTPRedirect(t *testing.T) {
	t.Parallel()

	configured := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
	}))
	t.Cleanup(configured.Close)
	settings := config.Settings{SourceMode: config.SourceModeM3UXMLTV, M3UURL: configured.URL + "/playlist.m3u"}

	_, err := NewService(Dependencies{}).fetchURL(withSourceHosts(context.Background(), settings), settings.M3UURL)
	if !errors.Is(err, sharedhttp.ErrBlockedScheme) {
		t.Fatalf("expected a refused scheme, got %v", err)
	}
	if strings.Contains(err.Error(), "passwd") {
		t.Fatalf("error leaked the redirect target: %v", err)
	}
}

func TestSourceHostsFollowTheActiveSourceMode(t *testing.T) {
	t.Parallel()

	all := config.Settings{
		DispatcharrURL: "https://dispatcharr.example:9191/prefix",
		XtreamBaseURL:  "http://xtream.example",
		M3UURL:         "https://user:pass@m3u.example/list.m3u?token=abc",
		EPGXMLURL:      "https://guide.example/epg.xml",
	}
	for mode, want := range map[config.SourceMode]string{
		config.SourceModeDirectLogin: "dispatcharr.example",
		config.SourceModeAPIKey:      "dispatcharr.example",
		config.SourceModeXtream:      "xtream.example,guide.example",
		config.SourceModeM3UXMLTV:    "m3u.example,guide.example",
		"":                           "dispatcharr.example", // inferred: a Dispatcharr URL and no mode
	} {
		settings := all
		settings.SourceMode = mode
		if got := strings.Join(SourceHosts(settings), ","); got != want {
			t.Errorf("mode %q: SourceHosts = %q, want %q", mode, got, want)
		}
	}
	if hosts := SourceHosts(config.Settings{M3UURL: "https://m3u.example/list.m3u"}); len(hosts) != 0 {
		t.Fatalf("no active mode must exempt nothing, got %v", hosts)
	}
	if hosts := URLHosts("", "  ", "http://[::1"); len(hosts) != 0 {
		t.Fatalf("empty and malformed URLs must yield no hosts, got %v", hosts)
	}
}
