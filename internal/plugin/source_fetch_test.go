package plugin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/app"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/cache"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/config"
	sharedhttp "github.com/attmonk/silo-plugins/pkg/livemedia/httpclient"
)

func TestTestConnectionURLGuardsPrivateAddresses(t *testing.T) {
	t.Parallel()

	const secret = "hunter2secret"
	var hits atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
	}))
	t.Cleanup(listener.Close)
	target := listener.URL + "/playlist.m3u?token=" + secret

	// Not a configured host: a loopback address is refused before any request.
	err := testConnectionURL(context.Background(), target, nil)
	if !errors.Is(err, sharedhttp.ErrBlockedAddress) {
		t.Fatalf("expected a refused address, got %v", err)
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), listener.Listener.Addr().String()) {
		t.Fatalf("error echoed the request URL: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("refused probe reached the server %d times", hits.Load())
	}

	// The host the admin typed may be on the LAN.
	if err := testConnectionURL(context.Background(), target, app.URLHosts(target)); err != nil {
		t.Fatalf("configured host should be allowed: %v", err)
	}

	// A redirect from the configured host to a private address is refused.
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	t.Cleanup(redirector.Close)
	err = testConnectionURL(context.Background(), redirector.URL+"/guide.xml", app.URLHosts(redirector.URL))
	if !errors.Is(err, sharedhttp.ErrBlockedAddress) {
		t.Fatalf("expected the redirect to be refused, got %v", err)
	}
	if strings.Contains(err.Error(), "169.254") {
		t.Fatalf("error echoed the redirect target: %v", err)
	}
}

// adminTestConnection posts the admin page's "Test connection" request with
// the real connection check and returns the response body.
func adminTestConnection(t *testing.T, payload string) (int, string) {
	t.Helper()
	server := NewHTTPRoutesServerWithSettings(cache.NewStore(), nil)
	server.connectionStorage = config.NewConnectionStore(filepath.Join(t.TempDir(), "connection.json"))
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method:  http.MethodPost,
		Path:    "/dispatcharr/api/admin-connection",
		Headers: map[string]string{"x-silo-user-role": "admin"},
		Body:    []byte(payload),
	})
	if err != nil {
		t.Fatalf("admin connection test: %v", err)
	}
	return int(response.GetStatusCode()), string(response.GetBody())
}

func TestAdminTestConnectionErrorsNameNeitherHostNorAddress(t *testing.T) {
	t.Parallel()

	// A port that was just closed: the configured host may be private, so the
	// dial is attempted and refused by the operating system.
	closed := httptest.NewServer(http.NotFoundHandler())
	closedHost := closed.Listener.Addr().String()
	closed.Close()

	for name, tc := range map[string]struct {
		m3u    string
		leaked []string
		want   string // what the error from the connection check itself says
		code   string // what the admin page is told
	}{
		"unreachable": {
			m3u:    "http://" + closedHost + "/playlist.m3u?token=hunter2secret",
			leaked: []string{closedHost, "127.0.0.1", "hunter2secret"},
			want:   "connection failed",
			code:   `"code":"unreachable"`,
		},
		"unresolvable": {
			m3u:    "http://no-such-provider.invalid/playlist.m3u?token=hunter2secret",
			leaked: []string{"no-such-provider", "hunter2secret"},
			want:   "", // a resolver may answer "host not found" or fail the dial; either is generic
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			payload := `{"action":"test","sourceMode":"m3u_xmltv","m3uUrl":"` + tc.m3u + `","epgXmlUrl":"` + tc.m3u + `"}`
			status, body := adminTestConnection(t, payload)
			if status == http.StatusOK {
				t.Fatalf("expected the test to fail, got %d: %s", status, body)
			}
			for _, leaked := range append(tc.leaked, "dial", "lookup", "tcp", "udp", "refused", ":53") {
				if strings.Contains(body, leaked) {
					t.Fatalf("response leaked %q: %s", leaked, body)
				}
			}
			if tc.code != "" && !strings.Contains(body, tc.code) {
				t.Fatalf("response should carry %s: %s", tc.code, body)
			}

			// The error the check returns is what reaches logs, so it must be
			// just as generic as the page's message.
			checkErr := CheckConnection(context.Background(), config.ConnectionSettings{SourceMode: config.SourceModeM3UXMLTV, M3UURL: tc.m3u, EPGXMLURL: tc.m3u})
			if checkErr == nil {
				t.Fatal("expected the connection check to fail")
			}
			for _, leaked := range append(tc.leaked, "dial", "lookup", "tcp", "udp", "refused", ":53") {
				if strings.Contains(checkErr.Error(), leaked) {
					t.Fatalf("check error leaked %q: %v", leaked, checkErr)
				}
			}
			if tc.want != "" && !strings.Contains(checkErr.Error(), tc.want) {
				t.Fatalf("check error should say %q: %v", tc.want, checkErr)
			}
		})
	}
}

func TestConfiguredStreamHostsFollowTheActiveSourceMode(t *testing.T) {
	t.Parallel()

	settings := config.Settings{
		SourceMode:     config.SourceModeXtream,
		XtreamBaseURL:  "http://xtream.example:8080",
		DispatcharrURL: "http://dispatcharr.example:9191",
		M3UURL:         "http://stale-playlist.example/list.m3u",
		EPGXMLURL:      "http://guide.example/epg.xml",
	}
	got := configuredStreamHosts(settings)
	if strings.Join(got, ",") != "xtream.example,guide.example" {
		t.Fatalf("Xtream mode hosts = %v", got)
	}
	if strings.Join(got, ",") != strings.Join(app.SourceHosts(settings), ",") {
		t.Fatalf("the relay and the playlist fetches must share one host list: %v vs %v", got, app.SourceHosts(settings))
	}

	settings.SourceMode = config.SourceModeAPIKey
	if got := configuredStreamHosts(settings); strings.Join(got, ",") != "dispatcharr.example" {
		t.Fatalf("API key mode hosts = %v", got)
	}
	settings.SourceMode = config.SourceModeM3UXMLTV
	if got := configuredStreamHosts(settings); strings.Join(got, ",") != "stale-playlist.example,guide.example" {
		t.Fatalf("M3U mode hosts = %v", got)
	}
}
