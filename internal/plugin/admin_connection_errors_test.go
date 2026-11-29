package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/cache"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/config"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/dispatcharr"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/httpstatus"
)

// Strings that must never appear in an error body: they are the secrets and
// addresses a probe error could carry.
var adminErrorLeakMarkers = []string{"supersecret-api-key-1234", "hunter2-password", "token=abc123", "private.internal.example", "viewer:pw"}

func postAdminConnection(t *testing.T, server *HTTPRoutesServer, body string) (*pluginv1.HandleHTTPResponse, adminConnectionError) {
	t.Helper()
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method:  http.MethodPost,
		Path:    "/dispatcharr/api/admin-connection",
		Headers: map[string]string{"x-silo-user-role": "admin"},
		Body:    []byte(body),
	})
	if err != nil {
		t.Fatalf("admin connection route: %v", err)
	}
	var parsed adminConnectionError
	if response.GetStatusCode() != http.StatusOK {
		if err := json.Unmarshal(response.GetBody(), &parsed); err != nil {
			t.Fatalf("error body is not JSON (status %d): %q", response.GetStatusCode(), response.GetBody())
		}
		if got := response.GetHeaders()["content-type"]; got != "application/json" {
			t.Fatalf("error content-type = %q", got)
		}
	}
	for _, marker := range adminErrorLeakMarkers {
		if strings.Contains(string(response.GetBody()), marker) {
			t.Fatalf("error body leaked %q: %s", marker, response.GetBody())
		}
	}
	return response, parsed
}

func newAdminConnectionTestServer(t *testing.T, tester func(context.Context, config.ConnectionSettings) error) *HTTPRoutesServer {
	t.Helper()
	server := NewHTTPRoutesServerWithSettings(cache.NewStore(), nil)
	server.connectionStorage = config.NewConnectionStore(filepath.Join(t.TempDir(), "connection.json"))
	server.connectionTester = tester
	return server
}

func TestAdminConnectionValidationErrorsNameTheirField(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		body  string
		field string
		code  string
	}{
		{"direct without url", `{"sourceMode":"direct_login","username":"a","password":"b"}`, config.FieldBaseURL, adminCodeFieldRequired},
		{"direct without username", `{"sourceMode":"direct_login","baseUrl":"https://d.example.com","password":"b"}`, config.FieldUsername, adminCodeFieldRequired},
		{"direct without password", `{"sourceMode":"direct_login","baseUrl":"https://d.example.com","username":"a"}`, config.FieldPassword, adminCodeFieldRequired},
		{"api key missing", `{"sourceMode":"api_key","baseUrl":"https://d.example.com"}`, config.FieldAPIKey, adminCodeFieldRequired},
		{"api key without url", `{"sourceMode":"api_key","apiKey":"supersecret-api-key-1234"}`, config.FieldBaseURL, adminCodeFieldRequired},
		{"xtream without password", `{"sourceMode":"xtream","baseUrl":"https://x.example.com","username":"u"}`, config.FieldPassword, adminCodeFieldRequired},
		{"m3u without guide", `{"sourceMode":"m3u_xmltv","m3uUrl":"https://x.example.com/a.m3u"}`, config.FieldEPGXMLURL, adminCodeFieldRequired},
		{"url without scheme", `{"sourceMode":"api_key","baseUrl":"dispatcharr.local:9191","apiKey":"supersecret-api-key-1234"}`, config.FieldBaseURL, adminCodeURLInvalid},
		{"url with other scheme", `{"sourceMode":"direct_login","baseUrl":"ftp://d.example.com","username":"a","password":"hunter2-password"}`, config.FieldBaseURL, adminCodeURLInvalid},
		{"playlist not a url", `{"sourceMode":"m3u_xmltv","m3uUrl":"viewer:pw@x","epgXmlUrl":"https://x.example.com/g.xml"}`, config.FieldM3UURL, adminCodeURLInvalid},
	}
	for _, tc := range cases {
		for _, action := range []string{"save", "test"} {
			body := strings.Replace(tc.body, "{", `{"action":"`+action+`",`, 1)
			server := newAdminConnectionTestServer(t, func(context.Context, config.ConnectionSettings) error {
				t.Errorf("%s/%s: the probe must not run for invalid input", tc.name, action)
				return nil
			})
			response, got := postAdminConnection(t, server, body)
			if response.GetStatusCode() != http.StatusBadRequest || got.Field != tc.field || got.Code != tc.code || got.Error == "" {
				t.Errorf("%s/%s: status=%d body=%+v, want 400 field=%s code=%s", tc.name, action, response.GetStatusCode(), got, tc.field, tc.code)
			}
		}
	}
}

func TestAdminConnectionTestFailuresMapToFields(t *testing.T) {
	t.Parallel()
	statusError := func(status int) error {
		return httpstatus.New(&http.Response{StatusCode: status}, fmt.Sprintf("unexpected status %d: supersecret-api-key-1234 echoed", status))
	}
	cases := []struct {
		name       string
		mode       string
		body       string
		err        error
		wantStatus int
		wantCode   string
		wantField  string
		wantFields []string
	}{
		{"api key rejected", "api_key", `{"sourceMode":"api_key","baseUrl":"https://d.example.com","apiKey":"supersecret-api-key-1234"}`, statusError(401), 502, adminCodeInvalidCreds, config.FieldAPIKey, nil},
		{"api key forbidden", "api_key", `{"sourceMode":"api_key","baseUrl":"https://d.example.com","apiKey":"supersecret-api-key-1234"}`, statusError(403), 502, adminCodeInvalidCreds, config.FieldAPIKey, nil},
		{"login rejected", "direct", `{"sourceMode":"direct_login","baseUrl":"https://d.example.com","username":"admin","password":"hunter2-password"}`, fmt.Errorf("wrapped: %w", statusError(401)), 502, adminCodeInvalidCreds, config.FieldPassword, []string{config.FieldUsername, config.FieldPassword}},
		{"xtream rejected", "xtream", `{"sourceMode":"xtream","baseUrl":"https://x.example.com","username":"u","password":"hunter2-password"}`, statusError(403), 502, adminCodeInvalidCreds, config.FieldPassword, []string{config.FieldUsername, config.FieldPassword}},
		{"wrong path", "direct", `{"sourceMode":"direct_login","baseUrl":"https://d.example.com/x","username":"a","password":"hunter2-password"}`, statusError(404), 502, adminCodeNotFound, config.FieldBaseURL, nil},
		{"server error", "api_key", `{"sourceMode":"api_key","baseUrl":"https://d.example.com","apiKey":"supersecret-api-key-1234"}`, statusError(503), 502, adminCodeUpstreamError, "", nil},
		{"html page", "api_key", `{"sourceMode":"api_key","baseUrl":"https://d.example.com","apiKey":"supersecret-api-key-1234"}`, &dispatcharr.UnexpectedHTMLError{Endpoint: "/api/x", Snippet: "<html>token=abc123</html>"}, 502, adminCodeNotDispatcharr, config.FieldBaseURL, nil},
		{"timeout", "api_key", `{"sourceMode":"api_key","baseUrl":"https://d.example.com","apiKey":"supersecret-api-key-1234"}`, fmt.Errorf("execute request: %w", context.DeadlineExceeded), 502, adminCodeTimeout, config.FieldBaseURL, nil},
		{"unreachable", "api_key", `{"sourceMode":"api_key","baseUrl":"https://d.example.com","apiKey":"supersecret-api-key-1234"}`, fmt.Errorf("execute request: %w", &netOpError{}), 502, adminCodeUnreachable, config.FieldBaseURL, nil},
		{"unknown failure", "api_key", `{"sourceMode":"api_key","baseUrl":"https://d.example.com","apiKey":"supersecret-api-key-1234"}`, errors.New("boom at https://private.internal.example/x?token=abc123 with supersecret-api-key-1234"), 502, adminCodeTestFailed, "", nil},
		{"playlist rejected", "m3u", `{"sourceMode":"m3u_xmltv","m3uUrl":"https://x.example.com/a.m3u?token=abc123","epgXmlUrl":"https://x.example.com/g.xml"}`, &connectionFieldError{field: config.FieldM3UURL, err: statusError(401)}, 502, adminCodeInvalidCreds, config.FieldM3UURL, nil},
		{"guide missing", "m3u", `{"sourceMode":"m3u_xmltv","m3uUrl":"https://x.example.com/a.m3u","epgXmlUrl":"https://x.example.com/g.xml"}`, &connectionFieldError{field: config.FieldEPGXMLURL, err: statusError(404)}, 502, adminCodeNotFound, config.FieldEPGXMLURL, nil},
	}
	for _, tc := range cases {
		server := newAdminConnectionTestServer(t, func(context.Context, config.ConnectionSettings) error { return tc.err })
		body := strings.Replace(tc.body, "{", `{"action":"test",`, 1)
		response, got := postAdminConnection(t, server, body)
		if response.GetStatusCode() != int32(tc.wantStatus) || got.Code != tc.wantCode || got.Field != tc.wantField || strings.Join(got.Fields, ",") != strings.Join(tc.wantFields, ",") || got.Error == "" {
			t.Errorf("%s: status=%d body=%+v, want %d code=%s field=%q fields=%v", tc.name, response.GetStatusCode(), got, tc.wantStatus, tc.wantCode, tc.wantField, tc.wantFields)
		}
		if got.RetryAfter != 0 {
			t.Errorf("%s: unexpected retryAfter %d", tc.name, got.RetryAfter)
		}
	}
}

// netOpError is a minimal net.Error for the unreachable case.
type netOpError struct{}

func (*netOpError) Error() string   { return "dial tcp private.internal.example: connection refused" }
func (*netOpError) Timeout() bool   { return false }
func (*netOpError) Temporary() bool { return false }

func TestAdminConnectionRateLimitPassesRetryAfterThrough(t *testing.T) {
	t.Parallel()
	body := `{"action":"test","sourceMode":"api_key","baseUrl":"https://d.example.com","apiKey":"supersecret-api-key-1234"}`
	cases := []struct {
		name       string
		retryAfter time.Duration
		want       int
	}{
		{"seconds", 42 * time.Second, 42},
		{"rounds up", 1500 * time.Millisecond, 2},
		{"capped at an hour", 90 * time.Hour, 3600},
		{"absent", 0, 0},
	}
	for _, tc := range cases {
		upstreamErr := httpstatus.New(&http.Response{StatusCode: http.StatusTooManyRequests}, "unexpected status 429: supersecret-api-key-1234")
		upstreamErr.RetryAfter = tc.retryAfter
		server := newAdminConnectionTestServer(t, func(context.Context, config.ConnectionSettings) error { return upstreamErr })
		response, got := postAdminConnection(t, server, body)
		if response.GetStatusCode() != http.StatusTooManyRequests || got.Code != adminCodeRateLimited || got.RetryAfter != tc.want || got.Field != "" {
			t.Errorf("%s: status=%d body=%+v, want 429 rate_limited retryAfter=%d", tc.name, response.GetStatusCode(), got, tc.want)
		}
		header := response.GetHeaders()["retry-after"]
		if (tc.want == 0) != (header == "") || (tc.want != 0 && header != fmt.Sprint(tc.want)) {
			t.Errorf("%s: retry-after header = %q, want %d", tc.name, header, tc.want)
		}
	}
}

func TestAdminConnectionSaveFailuresAreJSONWithoutDetail(t *testing.T) {
	t.Parallel()
	// No storage configured.
	server := NewHTTPRoutesServerWithSettings(cache.NewStore(), nil)
	response, got := postAdminConnection(t, server, `{"sourceMode":"api_key","baseUrl":"https://d.example.com","apiKey":"supersecret-api-key-1234"}`)
	if response.GetStatusCode() != http.StatusServiceUnavailable || got.Code != adminCodeStorageMissing {
		t.Errorf("no storage: status=%d body=%+v", response.GetStatusCode(), got)
	}
	// A body that is not JSON.
	response, got = postAdminConnection(t, server, `not json hunter2-password`)
	if response.GetStatusCode() != http.StatusBadRequest || got.Code != adminCodeInvalidPayload {
		t.Errorf("bad payload: status=%d body=%+v", response.GetStatusCode(), got)
	}
}

func TestRetryAfterSecondsBounds(t *testing.T) {
	t.Parallel()
	for in, want := range map[time.Duration]int{-time.Second: 0, 0: 0, time.Millisecond: 1, time.Second: 1, 1001 * time.Millisecond: 2, 2 * time.Hour: 3600} {
		if got := retryAfterSeconds(in); got != want {
			t.Errorf("retryAfterSeconds(%v) = %d, want %d", in, got, want)
		}
	}
}

func TestValidHTTPURLNeedsAHostName(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]bool{
		"http://:9191":                  false,
		"https://":                      false,
		"ftp://dispatcharr.example":     false,
		"https://dispatcharr.example":   true,
		"http://dispatcharr.example:91": true,
	} {
		if got := validHTTPURL(value); got != want {
			t.Fatalf("validHTTPURL(%q) = %v, want %v", value, got, want)
		}
	}
}
