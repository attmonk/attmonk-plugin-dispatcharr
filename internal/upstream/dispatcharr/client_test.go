package dispatcharr

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestVersionRequestsJSONAndRejectsHTML(t *testing.T) {
	t.Parallel()

	var accepted string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/token/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access":"access-token","refresh":"refresh-token"}`))
		case "/api/core/version/":
			accepted = r.Header.Get("Accept")
			if strings.Contains(accepted, "application/json") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"version":"0.27.1","timestamp":"2026-09-18T00:00:00Z"}`))
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!DOCTYPE html><html><body>Dispatcharr</body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewLoginClient(server.URL, "demo", "secret")
	version, err := client.Version(t.Context())
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	if version.Version.String() != "0.27.1" {
		t.Fatalf("unexpected version: %+v", version)
	}
	if !strings.Contains(accepted, "application/json") {
		t.Fatalf("expected JSON Accept header, got %q", accepted)
	}
}

func TestGetJSONReportsHTMLBody(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/token/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access":"access-token","refresh":"refresh-token"}`))
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<!DOCTYPE html><html><head><title>Silo</title></head><body>App</body></html>`))
		}
	}))
	defer server.Close()

	client := NewLoginClient(server.URL, "demo", "secret")
	_, err := client.Version(t.Context())
	if err == nil {
		t.Fatal("expected HTML version response to fail")
	}
	if !IsUnexpectedHTML(err) {
		t.Fatalf("expected HTML response error, got %v", err)
	}
	if !strings.Contains(err.Error(), "/api/core/version/") || !strings.Contains(err.Error(), "text/html") {
		t.Fatalf("expected endpoint and content-type in error, got %v", err)
	}
}

func TestEndpointPreservesTrailingSlash(t *testing.T) {
	t.Parallel()

	client := NewLoginClient("https://dispatcharr.example.com", "demo", "secret")
	if got := client.endpoint("/api/accounts/token/"); got != "https://dispatcharr.example.com/api/accounts/token/" {
		t.Fatalf("unexpected endpoint: %q", got)
	}
}

func TestEndpointPreservesPaginationQuery(t *testing.T) {
	t.Parallel()

	client := NewLoginClient("https://dispatcharr.example.com", "demo", "secret")
	if got := client.endpoint("/api/channels/channels/?page=2"); got != "https://dispatcharr.example.com/api/channels/channels/?page=2" {
		t.Fatalf("unexpected pagination endpoint: %q", got)
	}
}

func TestCurrentUserReturnsRecordingPermissionLevel(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/token/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access":"access-token","refresh":"refresh-token"}`))
		case "/api/accounts/users/me/":
			if r.Header.Get("Authorization") != "Bearer access-token" {
				http.Error(w, "missing auth", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":7,"username":"viewer","user_level":1}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewLoginClient(server.URL, "viewer", "secret")
	user, err := client.CurrentUser(t.Context())
	if err != nil {
		t.Fatalf("current user: %v", err)
	}
	if user.ID.String() != "7" || user.Username.String() != "viewer" || user.UserLevel != 1 {
		t.Fatalf("unexpected current user: %+v", user)
	}
}

func TestGetListRejectsCrossOriginPaginationWithoutForwardingCredentials(t *testing.T) {
	t.Parallel()

	attackerRequests := 0
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attackerRequests++
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("cross-origin request forwarded authorization header %q", got)
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer attacker.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"next":%q,"results":[]}`, attacker.URL+"/steal")
	}))
	defer upstream.Close()

	client := NewAPIKeyClient(upstream.URL, "top-secret")
	if _, err := client.ChannelGroups(t.Context()); err == nil {
		t.Fatal("expected cross-origin pagination link to be rejected")
	}
	if attackerRequests != 0 {
		t.Fatalf("expected no attacker requests, got %d", attackerRequests)
	}
}

func TestGetRawRelogsInWhenRefreshTokenExpired(t *testing.T) {
	t.Parallel()

	loginCount := 0
	refreshCount := 0
	resourceCount := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/token/":
			loginCount++
			w.Header().Set("Content-Type", "application/json")
			if loginCount == 1 {
				_, _ = w.Write([]byte(`{"access":"expired-access","refresh":"expired-refresh"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access":"fresh-access","refresh":"fresh-refresh"}`))
		case "/api/accounts/token/refresh/":
			refreshCount++
			http.Error(w, "refresh expired", http.StatusUnauthorized)
		case "/api/channels/":
			resourceCount++
			if r.Header.Get("Authorization") != "Bearer fresh-access" {
				http.Error(w, "stale access", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewLoginClient(server.URL, "demo", "secret")
	body, err := client.getRaw(t.Context(), "/api/channels/")
	if err != nil {
		t.Fatalf("get raw: %v", err)
	}
	if string(body) != `[]` {
		t.Fatalf("unexpected body: %s", body)
	}
	if loginCount != 2 {
		t.Fatalf("expected initial login and re-login, got %d", loginCount)
	}
	if refreshCount != 1 {
		t.Fatalf("expected one refresh attempt, got %d", refreshCount)
	}
	if resourceCount != 2 {
		t.Fatalf("expected original request and retry, got %d", resourceCount)
	}
}

func TestRefreshTokenStoresRotatedRefreshToken(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/token/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access":"expired-access","refresh":"old-refresh"}`))
		case "/api/accounts/token/refresh/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access":"fresh-access","refresh":"new-refresh"}`))
		case "/api/channels/":
			if r.Header.Get("Authorization") != "Bearer fresh-access" {
				http.Error(w, "stale access", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewLoginClient(server.URL, "demo", "secret")
	if _, err := client.getRaw(t.Context(), "/api/channels/"); err != nil {
		t.Fatalf("get raw: %v", err)
	}

	client.mu.Lock()
	refresh := client.refresh
	client.mu.Unlock()
	if refresh != "new-refresh" {
		t.Fatalf("expected rotated refresh token, got %q", refresh)
	}
}

func TestSearchProgramsRequestsEnrichedFieldsWithoutStreams(t *testing.T) {
	t.Parallel()

	var gotFields string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/epg/programs/search/" {
			http.NotFound(w, r)
			return
		}
		gotFields = r.URL.Query().Get("fields")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"next":"","results":[{"id":"42","title":"Bluey","sub_title":"Sleepytime","start_time":"2026-12-25T06:05:00Z","end_time":"2026-12-25T06:25:00Z","tvg_id":"kids.us","custom_properties":{"icon":"https://images.example/bluey.jpg","categories":["Kids"],"previously_shown":true},"channels":[{"id":"10"}]}]}`))
	}))
	defer server.Close()

	client := NewAPIKeyClient(server.URL, "api-key")
	start := time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 26, 5, 0, 0, 0, time.UTC)
	results, err := client.SearchPrograms(t.Context(), start, end)
	if err != nil {
		t.Fatalf("SearchPrograms failed: %v", err)
	}
	wantFields := "id,title,sub_title,description,start_time,end_time,tvg_id,custom_properties,channels"
	if gotFields != wantFields {
		t.Fatalf("fields query = %q, want %q", gotFields, wantFields)
	}
	if len(results) != 1 || results[0].CustomProperties.Icon != "https://images.example/bluey.jpg" || !bool(results[0].CustomProperties.PreviouslyShown) {
		t.Fatalf("unexpected search results: %+v", results)
	}
}
