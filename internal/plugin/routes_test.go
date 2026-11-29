package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/app"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/cache"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/config"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/model"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestHTTPRoutesServerStatusRoute(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	source := model.LiveTVSource(model.SourceModeDirectLogin)
	source.ProfileAccess = &model.ProfileAccess{Status: "available", ProfileCount: 2, ChannelMembershipCount: 8}
	store.Replace(cache.Snapshot{
		Catalog: model.CatalogState{
			Source:   source,
			Channels: []model.Channel{{ID: "xtream:1", Name: "News HD"}},
			Programs: []model.Program{{ID: "program:1", ChannelID: "xtream:1", Title: "Morning News", StartUnix: 1700000000}},
		},
		Health: model.SyncHealth{LastSuccessUnix: 123},
	})
	server := NewHTTPRoutesServer(store)

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/status"})
	if err != nil {
		t.Fatalf("handle route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", response.GetStatusCode())
	}

	var payload HealthPayload
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.SourceName != "Live TV" || payload.ChannelCount != 1 {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	if payload.ProfileAccess == nil || payload.ProfileAccess.ProfileCount != 2 || payload.ProfileAccess.ChannelMembershipCount != 8 {
		t.Fatalf("expected profile access summary, got %+v", payload.ProfileAccess)
	}
}

func TestHTTPRoutesServerChannelsAndGuideRoutes(t *testing.T) {
	t.Parallel()

	source := model.LiveTVSource(model.SourceModeXtream)
	source.Profiles = []model.ChannelProfile{{ID: "10", Name: "US Sports", ChannelCount: 12}}
	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		Catalog: model.CatalogState{
			Source: source,
			Channels: []model.Channel{
				{ID: "xtream:1", Name: "News HD"},
			},
			Programs: []model.Program{
				{ID: "program:2", ChannelID: "xtream:1", Title: "Late News", StartUnix: 1700003600},
				{ID: "program:1", ChannelID: "xtream:1", Title: "Morning News", StartUnix: 1700000000},
			},
		},
	})
	server := NewHTTPRoutesServer(store)

	channelsResponse, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/channels"})
	if err != nil {
		t.Fatalf("channels route: %v", err)
	}
	if channelsResponse.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", channelsResponse.GetStatusCode())
	}
	var channelsPayload ChannelsPayload
	if err := json.Unmarshal(channelsResponse.GetBody(), &channelsPayload); err != nil {
		t.Fatalf("unmarshal channels payload: %v", err)
	}
	if len(channelsPayload.Channels) != 1 || channelsPayload.Channels[0].Name != "News HD" {
		t.Fatalf("unexpected channels payload: %+v", channelsPayload)
	}
	if len(channelsPayload.Profiles) != 1 || channelsPayload.Profiles[0].Name != "US Sports" {
		t.Fatalf("expected channels payload to include profile inventory, got %+v", channelsPayload.Profiles)
	}

	query, _ := structpb.NewStruct(map[string]any{"channel_id": "xtream:1"})
	guideResponse, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/guide", Query: query})
	if err != nil {
		t.Fatalf("guide route: %v", err)
	}
	if guideResponse.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", guideResponse.GetStatusCode())
	}
	var guidePayload GuidePayload
	if err := json.Unmarshal(guideResponse.GetBody(), &guidePayload); err != nil {
		t.Fatalf("unmarshal guide payload: %v", err)
	}
	if len(guidePayload.Programs) != 2 || guidePayload.Programs[0].Title != "Morning News" {
		t.Fatalf("unexpected guide payload: %+v", guidePayload)
	}
}

func TestGuideRouteCarriesProgramFlags(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		Catalog: model.CatalogState{
			Source:   model.LiveTVSource(model.SourceModeXtream),
			Channels: []model.Channel{{ID: "xtream:1", Name: "News HD"}},
			Programs: []model.Program{
				{ID: "program:1", ChannelID: "xtream:1", Title: "Flagged", StartUnix: 1700000000, IsNew: true, IsRepeat: true, IsPremiere: true, IsFlaggedLive: true},
				{ID: "program:2", ChannelID: "xtream:1", Title: "Plain", StartUnix: 1700003600},
			},
		},
	})
	server := NewHTTPRoutesServer(store)
	query, _ := structpb.NewStruct(map[string]any{"channel_id": "xtream:1"})
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/guide", Query: query})
	if err != nil || response.GetStatusCode() != 200 {
		t.Fatalf("guide route: %v status=%d", err, response.GetStatusCode())
	}
	var raw struct {
		Programs []map[string]any `json:"programs"`
	}
	if err := json.Unmarshal(response.GetBody(), &raw); err != nil || len(raw.Programs) != 2 {
		t.Fatalf("decode guide payload: %v %+v", err, raw)
	}
	flagged, plain := raw.Programs[0], raw.Programs[1]
	for _, key := range []string{"isNew", "isRepeat", "isPremiere", "isFlaggedLive"} {
		if flagged[key] != true {
			t.Fatalf("guide payload dropped %s: %+v", key, flagged)
		}
		if _, present := plain[key]; present {
			t.Fatalf("guide payload invented %s on a plain programme: %+v", key, plain)
		}
	}
}

func TestPublicChannelsExposeHLSBufferOnlyForHLS(t *testing.T) {
	t.Parallel()

	channels := publicChannels([]model.Channel{
		{ID: "hls:1", Name: "HLS", StreamURL: "https://example.test/live.m3u8"},
		{ID: "ts:1", Name: "MPEG-TS", StreamURL: "https://example.test/live.ts"},
	}, 24)
	if len(channels) != 2 {
		t.Fatalf("expected two public channels, got %d", len(channels))
	}
	if channels[0].StreamFormat != "hls" || channels[0].HLSBufferSeconds != 24 {
		t.Fatalf("expected HLS channel buffer hint, got %+v", channels[0])
	}
	if channels[1].StreamFormat != "mpegts" || channels[1].HLSBufferSeconds != 0 {
		t.Fatalf("expected non-HLS channel to omit buffer hint, got %+v", channels[1])
	}
}

func TestHTTPRoutesServerAppRouteIncludesAppLayerPayload(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		Catalog: model.CatalogState{
			Source: model.LiveTVSource(model.SourceModeXtream),
			Channels: []model.Channel{
				{ID: "xtream:1", Name: "News HD", CategoryID: "10", CategoryName: "News", StreamURL: "https://provider.example/live/demo/secret/1.ts"},
			},
			Programs: []model.Program{
				{ID: "program:1", ChannelID: "xtream:1", Title: "Morning News", StartUnix: 100, EndUnix: 200},
			},
			Content: model.ContentState{
				LiveCategories: []model.Category{{ID: "10", Name: "News", Kind: "live"}},
				VODCategories:  []model.Category{{ID: "movies", Name: "Movies", Kind: "vod"}},
				VODItems:       []model.VODItem{{ID: "vod:2001", Name: "Example Movie", Container: "mp4", StreamURL: "https://provider.example/movie/demo/secret/2001.mp4"}},
				SeriesItems:    []model.SeriesItem{{ID: "series:3001", Name: "Example Series"}},
			},
		},
	})
	server := NewHTTPRoutesServer(store)

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/api/app"})
	if err != nil {
		t.Fatalf("app route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", response.GetStatusCode())
	}
	if !strings.Contains(string(response.GetBody()), `"id":"xtream:1"`) {
		t.Fatalf("expected lower-case JSON field names, got %s", string(response.GetBody()))
	}
	var payload AppPayload
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal app payload: %v", err)
	}
	if !payload.Capabilities.LiveTV || payload.Capabilities.NativeLiveTVExport || payload.Capabilities.Recordings {
		t.Fatalf("unexpected capabilities: %+v", payload.Capabilities)
	}
	if len(payload.Categories) != 1 || len(payload.Channels) != 1 {
		t.Fatalf("unexpected app payload: %+v", payload)
	}
	var topLevel map[string]json.RawMessage
	if err := json.Unmarshal(response.GetBody(), &topLevel); err != nil {
		t.Fatalf("unmarshal app payload fields: %v", err)
	}
	for _, field := range []string{"programs", "vod", "series"} {
		if _, exists := topLevel[field]; exists {
			t.Fatalf("app bootstrap payload must not include supplemental field %q", field)
		}
	}
	if payload.Channels[0].StreamFormat != "mpegts" {
		t.Fatalf("expected a non-secret playback format hint, got %+v", payload.Channels[0])
	}
	if strings.Contains(string(response.GetBody()), "provider.example") || strings.Contains(string(response.GetBody()), "secret") {
		t.Fatalf("app payload exposed provider credentials: %s", string(response.GetBody()))
	}
	if strings.Contains(string(response.GetBody()), `"sessions"`) || strings.Contains(string(response.GetBody()), `"preferences"`) {
		t.Fatalf("app payload must be user-neutral: %s", string(response.GetBody()))
	}
}

func TestCatalogSnapshotMatchesAPIKeyDirectAppMode(t *testing.T) {
	t.Parallel()

	settings := config.Settings{SourceMode: config.SourceModeAPIKey, DispatcharrURL: "https://dispatcharr.example", DispatcharrAPIKey: "secret"}
	snapshot := cache.Snapshot{
		Catalog:   model.CatalogState{Source: model.LiveTVSource(model.SourceModeDirectLogin), Channels: []model.Channel{{ID: "channel:1"}}},
		ConfigKey: config.CatalogCacheKey(settings),
	}
	if !catalogSnapshotMatchesSettings(snapshot, settings) {
		t.Fatal("API key catalog should match the shared Direct app source mode")
	}
}

func TestProfileCatalogNeedsRefreshForUnavailableDispatcharrSnapshot(t *testing.T) {
	t.Parallel()

	snapshot := cache.Snapshot{Catalog: model.CatalogState{Source: model.LiveTVSource(model.SourceModeDirectLogin)}}
	snapshot.Catalog.Source.ProfileAccess = &model.ProfileAccess{Status: "unavailable"}
	apiKeySettings := config.Settings{SourceMode: config.SourceModeAPIKey}
	if !profileCatalogNeedsRefresh(snapshot, apiKeySettings) {
		t.Fatal("expected unavailable API key profile snapshot to need refresh")
	}
	directSettings := config.Settings{SourceMode: config.SourceModeDirectLogin}
	if !profileCatalogNeedsRefresh(snapshot, directSettings) {
		t.Fatal("expected direct-login profile snapshots to self-heal too")
	}
	snapshot.Catalog.Source.ProfileAccess.Status = "available"
	if profileCatalogNeedsRefresh(snapshot, apiKeySettings) {
		t.Fatal("expected available API key profile snapshot to remain warm")
	}
}

func TestPublicStreamFormatUsesUpstreamPathWithoutExposingIt(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"https://dispatcharr.example/proxy/ts/stream/channel-id":  "mpegts",
		"https://provider.example/live/channel.m3u8?token=secret": "hls",
		"https://provider.example/live/channel.ts":                "mpegts",
		"https://provider.example/live/channel":                   "",
	}
	for rawURL, expected := range tests {
		if actual := publicStreamFormat(rawURL); actual != expected {
			t.Fatalf("publicStreamFormat(%q) = %q, want %q", rawURL, actual, expected)
		}
	}
}

func TestHTTPRoutesServerAppPageIncludesVirtualFolderDrilldown(t *testing.T) {
	t.Parallel()

	response, err := NewHTTPRoutesServer(cache.NewStore()).Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: "GET",
		Path:   "/dispatcharr",
		Query:  &structpb.Struct{Fields: map[string]*structpb.Value{"theme": structpb.NewStringValue("midnight-cinema")}},
	})
	if err != nil {
		t.Fatalf("app route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", response.GetStatusCode())
	}
	if response.GetHeaders()["cache-control"] != "no-store" {
		t.Fatalf("expected app shell to disable browser caching, got %q", response.GetHeaders()["cache-control"])
	}
	if !strings.Contains(string(response.GetBody()), `src="dispatcharr/assets/app.js?v=`) || !strings.Contains(string(response.GetBody()), `src="dispatcharr/assets/sports_replays.js?v=`) || !strings.Contains(string(response.GetBody()), `src="dispatcharr/assets/guide.js?v=`) || !strings.Contains(string(response.GetBody()), `src="dispatcharr/assets/player.js?v=`) || strings.Contains(string(response.GetBody()), "__ASSET_VERSION__") {
		t.Fatalf("expected root app shell to reference versioned assets: %s", string(response.GetBody()))
	}
	body := string(response.GetBody()) + "\n" + playerAppJavaScript() + "\n" + playerStylesCSS()
	for _, want := range []string{
		`function sourceVirtualChildCategories(parentPath, includeChannel)`,
		`function featuredChildCategories(parentPath, includeChannel)`,
		`function virtualCategoriesFromPaths(parentPath, includeChannel, includeAllDescendants)`,
		`function featuredCategoriesFromPaths(parentPath, includeChannel, includeAllDescendants)`,
		`function guideFilterCategories()`,
		`featuredCategoriesFromPaths("", includeChannel, true)`,
		`virtualCategoriesFromPaths("", includeChannel, true)`,
		`const categories = guideFilterCategories();`,
		`if (state.category.indexOf("virtual:") === 0 || state.category.indexOf("featured:") === 0)`,
		`const children = (featured ? featuredChildCategories : virtualChildCategories)(path,`,
		`virtualFolderBreadcrumbs(path, featured)`,
		`const rootLabel = featured ? featuredGroupLabel() : virtualGroupLabel()`,
		`function featuredGroupLabel()`,
		`function allGroupLabel()`,
		`data-admin-category-field=\"virtualGroupLabel\"`,
		`const showSourceCategorySettings = !virtualCategoriesActive()`,
		`aria-label="Live TV (Dispatcharr) sections"`,
		`data-admin-identity-field=\"name\"`,
		`<span>Guide</span>`,
		`<span>My TV</span>`,
		`data-view="mytv"`,
		`function renderMyTVPage()`,
		`function myTVSportsPeople()`,
		`Find channels, shows, teams, or events`,
		`My TV will watch future guide updates`,
		`<span>Recordings</span>`,
		`<span>Sports</span>`,
		`<span>Events</span>`,
		`id="settings-menu-button"`,
		`class="settings-dropdown"`,
		`data-view="settings" role="menuitem">Settings</button>`,
		`Refresh guide</button>`,
		`profileSelection: { mode: "all", profileIds: [] }`,
		`function renderProfileSettings()`,
		`function updateSelectedProfile(profileID, enabled)`,
		`function channelMatchesProfileSelection(channel)`,
		`data-profile-selection-id=`,
		`Use all profiles`,
		`.profile-selection-list`,
		`id="sports-topbar-tabs"`,
		`id="app-search-button"`,
		`data-view="search"`,
		`recentSearches: []`,
		`function renderSearchPage()`,
		`function renderSearchResults(query)`,
		`const SEARCH_RESULTS_DELAY_MS = 180;`,
		`function updateSearchPageResults()`,
		`function scheduleSearchResultsUpdate()`,
		`function refreshGuideRowsForQuery()`,
		`function updateLiveSearchFilter()`,
		`id=\"search-page-results\"`,
		`function renderOnLaterPage()`,
		`function groupedUpcomingAirings(programs, query)`,
		`function programIsGuidePlaceholder(program)`,
		`no games? today`,
		`function rememberSearch(value)`,
		`function folderFilterHTML(placeholder, actionsHTML)`,
		`function renderNestedFolderGroupSelect(children)`,
		`data-folder-group`,
		`id=\"folder-filter\"`,
		`onLaterType`,
		`data-search-recent=`,
		`data-search-type=`,
		`data-search-channel=`,
		`data-search-category=`,
		`data-search-program-channel=`,
		`data-keyword-pass-add=`,
		`keywordPasses`,
		`allowRecordingsByDefault`,
		`recordingPrePadMinutes: 0`,
		`recordingCapability: null`,
		`function recordingSchedulingEnabled()`,
		`/dispatcharr/api/recordings/capability`,
		`/dispatcharr/api/recordings/stop`,
		`data-recording-stop=`,
		`data-recording-delete=`,
		`Start padding`,
		`Scheduling requires a Dispatcharr admin account or Admin API Key.`,
		`Channels, shows, teams, fighters, leagues, and events`,
		`function renderSportsPage()`,
		`function renderSportsTopbarTabs()`,
		`state.sportsReplayStandaloneEvents = [];`,
		`function standaloneSportsReplayEvent(item)`,
		`function renderStandaloneSportsReplayFeature(event)`,
		`function renderStandaloneSportsReplayTile(event)`,
		`const windows = matcher.catalogWindows(events);`,
		`loadSportsReplays(force && !preparedOnly);`,
		`const response = await coreFetch(route(url));`,
		`if (!coreAccessToken && coreStoredValue("refresh_token")) {`,
		`error.status = response.status`,
		`Your Silo session expired. Refresh the page or sign in again.`,
		`function compareSportsEventsForTab(left, right)`,
		`return rightRecent - leftRecent;`,
		`sports-channel-logo`,
		`function renderEventsPage()`,
		`/dispatcharr/api/events`,
		`data-event-tab=`,
		`function renderMultiviewPage()`,
		`function addChannelToMultiview(channel)`,
		`function syncMultiviewAudio()`,
		`multiviewQuery`,
		`function multiviewCandidateChannels(limit)`,
		`id=\"multiview-picker\"`,
		`Search channels or programs`,
		`picker.outerHTML = renderMultiviewPicker()`,
		`data-multiview-channel=`,
		`data-player-action=\"add-multiview\"`,
		`/dispatcharr/api/sports`,
		`data-sports-tab=`,
		`sportsFavoriteTeams`,
		`const isAdminRoute = path.endsWith("/dispatcharr/admin")`,
		`if (state.view === "admin" && !isAdminRoute) state.view = defaultBrowseView()`,
		`delimiter: "pipe"`,
		`if (!settings.delimiter) settings.delimiter = "pipe"`,
		`function renderVirtualCategoryGuide(channels)`,
		`function renderVirtualCategoryViewToggle()`,
		`function renderVirtualCategoryChannelList(channels)`,
		`function renderVirtualCategoryContent(channels)`,
		`function setVirtualCategoryView(view)`,
		`renderVirtualCategoryGuide(channels)`,
		`function categoryTileHTML(category, displayName)`,
		`.tile .tile-copy strong { display: -webkit-box;`,
		`-webkit-line-clamp: 2`,
		`data-virtual-category-view=\"guide\"`,
		`data-virtual-category-view=\"list\"`,
		`No channels in this virtual group yet.`,
		`function isRewindableChannel(channel)`,
		`id=\"player-timeshift-controls\"`,
		`data-player-action=\"rewind-30\"`,
		`data-player-action=\"go-live\"`,
		`video.controls = false`,
		`isLive: !rewindable`,
		`data-silo-theme="midnight-cinema"`,
		`key = "dispatcharr-silo-theme"`,
		`url.searchParams.delete("theme")`,
		`--silo-bg`,
		`--fallback-bg: #0a0a0b;`,
		`.brand h1 { margin: 0; font-size: 1.3rem; font-weight: 700;`,
		`.nav button.active { background: var(--text); color: var(--bg); }`,
		`font-size: 1.25rem; line-height: 1.4; font-weight: 600;`,
		`.search-hero h2 { margin: 0; font-size: 1.875rem;`,
		`.search-page { width: 100%; max-width: 100%; min-width: 0; padding: 0.35rem 0 2rem; display: grid; grid-template-columns: minmax(0, 1fr);`,
		`.search-hero { display: grid; grid-template-columns: auto minmax(0, 1fr);`,
		`width: 100%; max-width: 100%; min-width: 0;`,
		`.search-field { width: 100%; min-width: 0;`,
		`.search-category-tile { min-height: 4rem;`,
		`.sports-leagues .chip.active { background: var(--text); color: var(--bg);`,
		`const appCacheKey = "silo.attmonk.dispatcharr.appSnapshot.v1." + localCacheSuffix`,
		`function readLocalAppCache()`,
		`function writeLocalAppCache(payload)`,
		`await hydrateApp(cached, { localCache: true })`,
		`Showing saved guide. Refresh failed.`,
		`function rebuildProgramIndex()`,
		`.overflow-tooltip`,
		`data-overflow-description=\"true\"`,
		`data-overflow-tooltip=\"`,
		`function descriptionOverflows(target)`,
		`function showOverflowTooltip(target, event)`,
		`if (!descriptionOverflows(target)) return;`,
		`.logo-fallback`,
		`function channelLogoFallback(channel)`,
		`data-img-error=\"logo-fallback\"`,
		`<span class=\"epg-channel-title\">`,
		`title=\"" + escapeHTML(channelName) + "\"`,
		`data-channel-name=\"`,
		`content: attr(data-channel-name)`,
		`.epg-channel:hover::after`,
		`.epg-channel:focus-visible::after`,
		`function renderEPGGapCell(channel, startUnix, endUnix, windowInfo)`,
		`class=\"epg-cell program epg-gap\"`,
		`program" + (isLive ? " live" : "")`,
		`function epgProgramTitleParts(title, program)`,
		`class=\"epg-live-marker\" aria-hidden=\"true\"`,
		`.epg-live-marker { margin-left: 0.24rem;`,
		`data-program-detail-channel=`,
		`function renderProgramDetailsModal()`,
		`class=\"program-modal\"`,
		`aria-labelledby=\"program-modal-title\" aria-describedby=\"program-modal-description\"`,
		`.program-modal-art .logo { position: absolute; left: 50%; top: 50%;`,
		`.program-modal-tags span.is-live { border-color: var(--accent); background: var(--accent); color: var(--on-accent);`,
		`.program-modal { position: fixed; left: 50%; top: 50%; z-index: 81; width: min(62rem, calc(100vw - 2rem)); max-height: calc(100vh - 2rem); overflow: auto; transform: translate(-50%, -50%); border: 1px solid color-mix(in srgb, var(--line) 70%, transparent); border-radius: 0.5rem; background: var(--panel); color: var(--text);`,
		`tag === "Live now" ? " class=\"is-live\""`,
		`shell.setAttribute("inert", "")`,
		`function trapProgramModalFocus(event)`,
		`if (start > cursor) cells.push(renderEPGGapCell(channel, cursor, start, windowInfo));`,
		`customGroupChannelID`,
		`role=\"combobox\"`,
		`role=\"listbox\"`,
		`data-custom-group-channel-option=`,
		`function selectCustomGroupChannel(channelID)`,
		`function tickGuideAutoRefresh()`,
		`state.guideAutoTimer = setInterval(tickGuideAutoRefresh, 60000);`,
		`now - state.guideLastAutoFetchAt < 5 * 60 * 1000`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected app page to include virtual folder drilldown marker %q", want)
		}
	}
	if strings.Contains(body, `id=\"custom-group-channel\"><option`) {
		t.Fatalf("expected custom group channel picker not to render a native select")
	}
	if !strings.Contains(body, `data-sports-refresh`) {
		t.Fatalf("expected sports scores to have a dedicated refresh action")
	}
	if strings.Contains(body, `<span>Multiview</span>`) || strings.Contains(body, `sports-channel-multiview`) {
		t.Fatalf("expected multiview controls to be hidden from navigation and sports cards")
	}
	if strings.Contains(body, `autoplay playsinline controls`) || strings.Contains(body, `video.controls = rewindable`) {
		t.Fatalf("expected replay and Live Rewind playback to use only the custom player controls")
	}
	if strings.Contains(body, `postJSON("/dispatcharr/api/sports/favorites"`) {
		t.Fatalf("expected sports favorite teams to save through user profile preferences")
	}
	if strings.Contains(body, `delete state.sports.error;`) {
		t.Fatalf("expected sports provider errors to remain visible instead of rendering as an empty result")
	}
	if strings.Contains(body, `colorClass(`) {
		t.Fatalf("expected guide colors to be semantic, not rotated by position")
	}
	guideRenderStart := strings.Index(body, `function renderGuidePage()`)
	guideRenderEnd := strings.Index(body, `function guideCategoryOptionHTML`)
	guideRender := ""
	if guideRenderStart >= 0 && guideRenderEnd > guideRenderStart {
		guideRender = body[guideRenderStart:guideRenderEnd]
	}
	guideTitleIndex := strings.Index(guideRender, `class="guide-commandbar-title"`)
	guideCategoryIndex := strings.Index(guideRender, `renderGuideCategoryPicker(categories)`)
	guideSearchIndex := strings.Index(guideRender, `+ searchHTML`)
	guideActionIndex := strings.Index(guideRender, `+ actionsHTML`)
	if guideTitleIndex < 0 || guideCategoryIndex < 0 || guideSearchIndex < 0 || guideActionIndex < 0 || !(guideTitleIndex < guideCategoryIndex && guideCategoryIndex < guideSearchIndex && guideSearchIndex < guideActionIndex) {
		t.Fatalf("expected the guide command bar to order title, category, centered search, then Dispatcharr actions")
	}
	if !strings.Contains(body, `id=\"guide-category-search\"`) || !strings.Contains(body, `data-guide-category-toggle=\"true\"`) {
		t.Fatalf("expected the guide category control to use the searchable XC-style picker")
	}
	if !strings.Contains(body, `const recent = recentChannels(5);`) {
		t.Fatalf("expected home guide to be based on up to 5 continue-watching channels")
	}
	if !strings.Contains(body, `return pool.filter(channelHasCurrentGuide).slice(0, 5);`) {
		t.Fatalf("expected home guide preview to be capped at 5 channels")
	}
	if !strings.Contains(body, `const watched = recent.length ? recent : visibleChannels(false).slice(0, 5);`) ||
		!strings.Contains(body, `root.innerHTML = sectionHeader("Recently watched")`) ||
		!strings.Contains(body, `+ renderSavedLineupsHome()`) ||
		!strings.Contains(body, `+ (favorites.length ? sectionHeader("Favorites") + favoriteHomeCards(favorites) : "")`) ||
		!strings.Contains(body, `+ sectionHeaderWithActions("TV Guide", "<button type=\"button\" class=\"section-action\" data-view=\"guide\">Open Full Guide</button>" + guideFreshnessHTML())`) ||
		!strings.Contains(body, `+ renderHomeGuide(homeGuideChannels(watched), "No current guide data for recently watched channels.", { hideFreshness: true, shelf: true })`) ||
		!strings.Contains(body, `+ (channelGroupsInSideMenu() ? "" : categoryGrid());`) {
		t.Fatalf("expected home page order to be continue watching, favorites, guide grid, saved lineups, then optional group sections")
	}
	virtualWorkspaceIndex := strings.Index(body, `const browseOnly = !useGroupSelector && children.length > 0;`)
	virtualHeaderIndex := strings.Index(body, `const folderHeader = virtualFolderHeader(path, featured, !browseOnly)`)
	virtualFilterIndex := strings.Index(body, `+ folderFilterHTML(browseOnly ? "Filter this folder" : (guideWorkspace ? "Filter Guide" : "Filter this folder"), filterActions)`)
	virtualChildrenIndex := strings.Index(body, `const childFolders = browseOnly`)
	virtualBrowseReturnIndex := strings.Index(body, `if (browseOnly) {`)
	virtualContentIndex := strings.Index(body, `renderVirtualCategoryGuide(filteredChannels)`)
	if virtualWorkspaceIndex < 0 || virtualHeaderIndex < 0 || virtualFilterIndex < 0 || virtualChildrenIndex < 0 || virtualBrowseReturnIndex < 0 || virtualContentIndex < 0 {
		t.Fatalf("expected virtual category drilldown to separate browse-only parent folders from terminal channel content")
	}
	if !(virtualWorkspaceIndex < virtualChildrenIndex && virtualChildrenIndex < virtualHeaderIndex && virtualHeaderIndex < virtualFilterIndex && virtualFilterIndex < virtualBrowseReturnIndex && virtualBrowseReturnIndex < virtualContentIndex) {
		t.Fatalf("expected virtual category drilldown to return after parent folders before rendering channel content")
	}
	if !strings.Contains(body, `virtual-folder-actions`) || !strings.Contains(body, `guideFreshnessHTML() + (showViewToggle ? renderVirtualCategoryViewToggle() : "") + renderSaveChannelListButton(categoryID)`) || !strings.Contains(body, `const nestedFolder = path.split(" / ").filter(Boolean).length > 1;`) || !strings.Contains(body, `useGroupSelector ? renderNestedFolderGroupSelect(children)`) {
		t.Fatalf("expected terminal folder view controls and saved-lineup action beside breadcrumbs")
	}
	if !strings.Contains(body, `const filterActions = browseOnly ? ""`) || !strings.Contains(body, `virtualFolderHeader(path, featured, !browseOnly)`) || !strings.Contains(body, `byId("view").innerHTML = folderHeader;`) {
		t.Fatalf("expected parent folders to omit Guide/List controls and the guide itself")
	}
	filterFunctionStart := strings.Index(body, `function folderFilterHTML(placeholder, actionsHTML)`)
	if filterFunctionStart < 0 {
		t.Fatalf("expected folder filter function")
	}
	filterFunctionEnd := strings.Index(body[filterFunctionStart:], `function folderGroupOptionHTML`)
	if filterFunctionEnd < 0 {
		t.Fatalf("expected folder filter function")
	}
	filterFunction := body[filterFunctionStart : filterFunctionStart+filterFunctionEnd]
	if strings.Index(filterFunction, `folder-filter-actions`) > strings.Index(filterFunction, `id=\"folder-filter\"`) {
		t.Fatalf("expected Xtream-style category picker before the folder search")
	}
	for _, want := range []string{`savedLineups: []`, `function renderSavedLineupsHome()`, `Hide final groups`, `renderFolderGroupPicker(children, state.savedLineupGroupCategoryID, "saved")`, `Saved lineup.`} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected saved lineup UI contract %q", want)
		}
	}
	for _, want := range []string{`class=\"folder-category-picker`, `data-folder-group-toggle=\"true\"`, `id=\"folder-category-search\"`, `Find a category`} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected searchable folder category picker contract %q", want)
		}
	}
	if strings.Contains(body, `class=\"folder-group-filter\"`) {
		t.Fatal("expected terminal folders not to use a native category select")
	}
	if strings.Contains(body, `+ (children.length ? sectionHeader("Virtual Groups")`) || strings.Contains(body, `+ (children.length ? sectionHeader("Virtual Categories")`) {
		t.Fatalf("expected virtual child groups to render without a duplicate section heading")
	}
	if strings.Contains(body, "Saved on this device") {
		t.Fatalf("expected profile preferences not to expose local-only save copy")
	}
	if strings.Contains(body, `postJSON("/dispatcharr/api/favorites"`) || strings.Contains(body, `postJSON("/dispatcharr/api/hidden-categories"`) {
		t.Fatalf("expected user preference changes to persist through Silo profile preferences")
	}
	if strings.Contains(body, `data-title=\"" + escapeHTML(programTitle) + "\"`) {
		t.Fatalf("expected guide program cells not to expose hover title popups")
	}
	if strings.Contains(body, `data-tooltip-always=\"true\"`) || strings.Contains(body, `epgProgramTooltip(`) {
		t.Fatalf("expected guide program details to use modal instead of large hover tooltip")
	}
}

func TestManifestDeclaresPublicApplicationRoutesOnly(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest struct {
		HTTPRoutes []struct {
			Method string `json:"method"`
			Path   string `json:"path"`
		} `json:"http_routes"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}

	seen := map[string]bool{}
	for _, route := range manifest.HTTPRoutes {
		seen[route.Method+" "+route.Path] = true
	}
	for _, route := range []string{
		"GET /dispatcharr/api/sports",
		"GET /dispatcharr/api/sports/league-teams",
		"GET /dispatcharr/api/sports/news",
		"GET /dispatcharr/api/sports/team",
		"GET /dispatcharr/api/sports/standings",
		"GET /dispatcharr/assets/sports_hub.js",
		"GET /dispatcharr/api/sports/image",
		"GET /dispatcharr/stream/asset",
		"GET /dispatcharr/api/events",
		"POST /dispatcharr/api/guide/ping",
		"GET /dispatcharr/api/admin-connection",
		"POST /dispatcharr/api/admin-connection",
		"GET /dispatcharr/api/recordings/capability",
		"POST /dispatcharr/api/timeshift/start",
		"GET /dispatcharr/api/timeshift/status",
		"POST /dispatcharr/api/timeshift/heartbeat",
		"POST /dispatcharr/api/timeshift/stop",
		"GET /dispatcharr/api/timeshift/admin-status",
		"POST /dispatcharr/api/timeshift/clear",
		"GET /dispatcharr/timeshift/manifest",
		"GET /dispatcharr/timeshift/segment",
		"GET /dispatcharr/assets/app.js",
		"GET /dispatcharr/assets/lineup.js",
		"GET /dispatcharr/assets/sports_replays.js",
		"GET /dispatcharr/assets/guide.js",
		"GET /dispatcharr/assets/player.js",
		"GET /dispatcharr/assets/app.css",
		"GET /silo-compat/livetv/v1/info",
		"GET /silo-compat/livetv/v1/channels",
		"GET /silo-compat/livetv/v1/programs",
		"GET /silo-compat/livetv/v1/stream",
	} {
		if !seen[route] {
			t.Fatalf("manifest does not declare %s", route)
		}
	}
	for _, route := range []string{
		"POST /dispatcharr/api/sports/favorites",
		"GET /dispatcharr/api/preferences",
		"POST /dispatcharr/api/preferences",
		"POST /dispatcharr/api/favorites",
		"POST /dispatcharr/api/hidden-categories",
		"GET /dispatcharr/api/playback",
		"POST /dispatcharr/api/playback",
		"GET /dispatcharr/api/vod",
		"GET /dispatcharr/api/series",
	} {
		if seen[route] {
			t.Fatalf("manifest must not advertise process-global user state route %s", route)
		}
	}
}

func TestHTTPRoutesServerAdminConnectionFallsBackToSiloSettingsWithoutExposingSecret(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServerWithSettings(cache.NewStore(), func() config.Settings {
		return config.Settings{SourceMode: config.SourceModeDirectLogin, DispatcharrURL: "https://dispatcharr.example.com", DispatcharrUser: "admin", DispatcharrPass: "secret"}
	})
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodGet, Path: "/dispatcharr/api/admin-connection", Headers: map[string]string{"x-silo-user-role": "admin"}})
	if err != nil {
		t.Fatalf("admin connection route: %v", err)
	}
	if response.GetStatusCode() != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", response.GetStatusCode(), response.GetBody())
	}
	var payload adminConnectionPayload
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("decode admin connection: %v", err)
	}
	if payload.Origin != "silo" || payload.BaseURL != "https://dispatcharr.example.com" || payload.Username != "admin" || !payload.SecretConfigured || !payload.Configured {
		t.Fatalf("unexpected admin connection payload: %+v", payload)
	}
	if strings.Contains(string(response.GetBody()), `"password"`) || strings.Contains(string(response.GetBody()), `"apiKey"`) {
		t.Fatalf("connection response exposed password: %s", response.GetBody())
	}
}

func TestHTTPRoutesServerAdminConnectionSavePreservesExistingSecret(t *testing.T) {
	t.Parallel()

	store := config.NewConnectionStore(filepath.Join(t.TempDir(), "connection.json"))
	if err := store.Save(config.ConnectionSettings{SourceMode: config.SourceModeAPIKey, DispatcharrURL: "https://old.example.com", DispatcharrAPIKey: "kept-secret"}); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	server := NewHTTPRoutesServerWithSettings(cache.NewStore(), nil)
	server.connectionStorage = store
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method:  http.MethodPost,
		Path:    "/dispatcharr/api/admin-connection",
		Headers: map[string]string{"x-silo-user-role": "admin"},
		Body:    []byte(`{"sourceMode":"api_key","baseUrl":"https://old.example.com","apiKey":"","channelProfile":"All Profiles"}`),
	})
	if err != nil {
		t.Fatalf("save admin connection: %v", err)
	}
	if response.GetStatusCode() != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", response.GetStatusCode(), response.GetBody())
	}
	saved, ok, err := store.Load()
	if err != nil || !ok {
		t.Fatalf("load saved connection: ok=%v err=%v", ok, err)
	}
	if saved.DispatcharrURL != "https://old.example.com" || saved.DispatcharrAPIKey != "kept-secret" || saved.ChannelProfile != "All Profiles" {
		t.Fatalf("unexpected saved connection: %+v", saved)
	}
	if strings.Contains(string(response.GetBody()), `"password"`) || strings.Contains(string(response.GetBody()), `"apiKey"`) {
		t.Fatalf("save response exposed API key: %s", response.GetBody())
	}
}

func TestHTTPRoutesServerAdminConnectionSavesLineupSelections(t *testing.T) {
	t.Parallel()
	store := config.NewConnectionStore(filepath.Join(t.TempDir(), "connection.json"))
	if err := store.Save(config.ConnectionSettings{SourceMode: config.SourceModeAPIKey, DispatcharrURL: "https://dispatcharr.example.com", DispatcharrAPIKey: "secret"}); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	server := NewHTTPRoutesServerWithSettings(cache.NewStore(), nil)
	server.connectionStorage = store
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: http.MethodPost, Path: "/dispatcharr/api/admin-connection", Headers: map[string]string{"x-silo-user-role": "admin"},
		Body: []byte(`{"sourceMode":"api_key","baseUrl":"https://dispatcharr.example.com","channelProfiles":["10","20"],"channelGroups":["locals"]}`),
	})
	if err != nil || response.GetStatusCode() != http.StatusOK {
		t.Fatalf("save lineup: status=%d err=%v body=%s", response.GetStatusCode(), err, response.GetBody())
	}
	saved, ok, err := store.Load()
	if err != nil || !ok || len(saved.ChannelProfiles) != 2 || len(saved.ChannelGroups) != 1 || saved.ChannelGroups[0] != "locals" {
		t.Fatalf("unexpected saved lineup: ok=%v err=%v connection=%+v", ok, err, saved)
	}
}

func TestConnectionFromAdminPayloadDoesNotReuseSecretAcrossSourceModes(t *testing.T) {
	t.Parallel()

	current := config.ConnectionSettings{
		SourceMode:      config.SourceModeDirectLogin,
		DispatcharrURL:  "https://dispatcharr.example.com",
		DispatcharrUser: "admin",
		DispatcharrPass: "old-password",
	}
	candidate := connectionFromAdminPayload(adminConnectionPayload{
		SourceMode: config.SourceModeAPIKey,
		BaseURL:    "https://dispatcharr.example.com",
	}, current)
	if candidate.DispatcharrPass != "" || candidate.DispatcharrAPIKey != "" {
		t.Fatalf("source mode transition reused a hidden credential: %+v", candidate)
	}
}

func TestConnectionFromAdminPayloadRequiresSecretForChangedEndpoint(t *testing.T) {
	t.Parallel()

	current := config.ConnectionSettings{SourceMode: config.SourceModeAPIKey, DispatcharrURL: "https://old.example.com", DispatcharrAPIKey: "old-key"}
	candidate := connectionFromAdminPayload(adminConnectionPayload{SourceMode: config.SourceModeAPIKey, BaseURL: "https://new.example.com"}, current)
	if candidate.DispatcharrAPIKey != "" {
		t.Fatalf("changed endpoint reused an old API key: %+v", candidate)
	}
}

func TestHTTPRoutesServerAdminConnectionRedactsPlaylistURLs(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServerWithSettings(cache.NewStore(), func() config.Settings {
		return config.Settings{
			SourceMode: config.SourceModeM3UXMLTV,
			M3UURL:     "https://viewer:secret@provider.example.com/playlist.m3u?token=private",
			EPGXMLURL:  "https://provider.example.com/guide.xml?api_key=private",
		}
	})
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodGet, Path: "/dispatcharr/api/admin-connection", Headers: map[string]string{"x-silo-user-role": "admin"}})
	if err != nil {
		t.Fatalf("admin connection route: %v", err)
	}
	var payload adminConnectionPayload
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("decode admin connection: %v", err)
	}
	if !payload.M3UConfigured || !payload.EPGXMLConfigured || payload.M3UURL != "" || payload.EPGXMLURL != "" {
		t.Fatalf("expected configured playlist URLs to be redacted: %+v", payload)
	}
	if strings.Contains(string(response.GetBody()), "viewer:secret") || strings.Contains(string(response.GetBody()), "token=private") || strings.Contains(string(response.GetBody()), "api_key=private") {
		t.Fatalf("connection response exposed playlist credentials: %s", response.GetBody())
	}
}

func TestHTTPRoutesServerAdminConnectionTestDoesNotPersistDraft(t *testing.T) {
	t.Parallel()

	store := config.NewConnectionStore(filepath.Join(t.TempDir(), "connection.json"))
	server := NewHTTPRoutesServerWithSettings(cache.NewStore(), nil)
	server.connectionStorage = store
	tested := config.ConnectionSettings{}
	server.connectionTester = func(_ context.Context, connection config.ConnectionSettings) error {
		tested = connection
		return nil
	}
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method:  http.MethodPost,
		Path:    "/dispatcharr/api/admin-connection",
		Headers: map[string]string{"x-silo-user-role": "admin"},
		Body:    []byte(`{"action":"test","sourceMode":"xtream","baseUrl":"https://provider.example.com","username":"viewer","password":"secret"}`),
	})
	if err != nil {
		t.Fatalf("test admin connection: %v", err)
	}
	if response.GetStatusCode() != http.StatusOK || tested.XtreamBaseURL != "https://provider.example.com" || tested.XtreamUsername != "viewer" || tested.XtreamPassword != "secret" {
		t.Fatalf("unexpected connection test response=%d tested=%+v body=%s", response.GetStatusCode(), tested, response.GetBody())
	}
	if _, ok, err := store.Load(); err != nil || ok {
		t.Fatalf("connection test should not persist draft: ok=%v err=%v", ok, err)
	}
}

func TestHTTPRoutesServerAdminConnectionRequiresSiloAdmin(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServer(cache.NewStore())
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodGet, Path: "/dispatcharr/api/admin-connection"})
	if err != nil {
		t.Fatalf("admin connection route: %v", err)
	}
	if response.GetStatusCode() != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", response.GetStatusCode())
	}
}

func TestHTTPRoutesServerAdminPageIncludesCategoryMapping(t *testing.T) {
	t.Parallel()

	response, err := NewHTTPRoutesServer(cache.NewStore()).Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/admin"})
	if err != nil {
		t.Fatalf("admin route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", response.GetStatusCode())
	}
	body := string(response.GetBody()) + "\n" + playerAppJavaScript() + "\n" + playerStylesCSS()
	for _, want := range []string{
		`<title>Dispatcharr Admin</title>`,
		`<h1>Dispatcharr</h1>`,
		`<span>Back to Admin</span>`,
		`<div class="shell is-admin">`,
		`.shell.is-admin .rail { display: none; }`,
		`grid-template-areas: "sidebar header" "sidebar content"`,
		`.admin-topbar`,
		`<header class="admin-topbar">`,
		`<aside class="admin-sidebar">`,
		`<nav id="admin-tabs" class="admin-sidebar-nav" aria-label="Dispatcharr Admin sections"></nav>`,
		`<div id="admin-actions" class="admin-actions"></div>`,
		`const adminSettingsKey = "adminCategorySettings"`,
		`adminTab: isAdminRoute ? "source" : "settings"`,
		`function loadAdminApp()`,
		`adminConnectionLoadError`,
		`getJSON("/dispatcharr/api/admin-connection").catch`,
		`function reloadAdminConnection()`,
		`data-admin-connection-action=\"retry-load\"`,
		`Connection details could not be loaded`,
		`/dispatcharr/api/admin-connection`,
		`function renderAdminConnectionTab()`,
		`function renderAdminConnectionEditor()`,
		`function openAdminConnectionEditor(create)`,
		`data-admin-tab=\"source\"`,
		`data-admin-connection-field=\"baseUrl\"`,
		`data-admin-connection-action=\"save\"`,
		`data-admin-connection-step=\"connection\"`,
		`data-admin-connection-step=\"lineup\"`,
		`Admin Username and Password`,
		`Admin API Key`,
		`Xtream credentials from Dispatcharr`,
		`Save Connection`,
		`Refresh Catalog`,
		`class=\"source-table\"`,
		`class=\"source-dialog\" role=\"dialog\"`,
		`.source-dialog-backdrop`,
		`.source-dialog-body`,
		`.source-lineup-summary`,
		`function defaultAdminCategorySettings()`,
		`function renderAdminPage()`,
		`class=\"tile-copy\"`,
		`class=\"tile-disclosure\"`,
		`.tile .tile-disclosure`,
		`function renderAdminTopbarTabs()`,
		`function renderAdminTopbarActions()`,
		`function renderAdminSettingsTab(tab)`,
		`function renderAdminIntegrationsTab()`,
		`Connection Status`,
		`function adminStatusPanel()`,
		`function refreshAdminStatus()`,
		`adminStatusItem("Profiles", profileValue, profileDetail)`,
		`Dispatcharr account. Assign profiles in Dispatcharr, then refresh Live TV.`,
		`admin-status-strip`,
		`admin-status-refresh`,
		`data-admin-status-refresh`,
		`Refresh connection status`,
		`Connection status refreshed.`,
		`Presentation overrides`,
		`Profiles &amp; Groups`,
		`data-admin-organization-tab=\"profiles\"`,
		`data-admin-organization-tab=\"groups\"`,
		`data-admin-organization-tab=\"rules\"`,
		`data-admin-organization-filter`,
		`organization-control-row`,
		`organization-bulk-menu`,
		`organization-item-card`,
		`organization-item-status`,
		`organization-rules-card`,
		`data-admin-organization-layer=\"channels\"`,
		`function adminOrganizationDirty()`,
		`function saveAdminOrganizationSettings()`,
		`function discardAdminOrganizationSettings()`,
		`function renderAdminCategoryAliasSettings()`,
		`function loadAdminSourceGroups(force)`,
		`getJSON("/dispatcharr/api/channels")`,
		`Loading source groups...`,
		`Select a source group`,
		`data-admin-alias-action=\"retry\"`,
		`organization-settings-root`,
		`organization-settings`,
		`function renderAdminECMSettings()`,
		`root.innerHTML = adminSaveStatusHTML() + "<div class=\"settings-row ecm-url-row compact-row\"`,
		`function adminECMURL()`,
		`virtualGroupSource: "group"`,
		`ecmEnabled: false`,
		`collapseDuplicateVirtualGroups: true`,
		`flattenRedundantGroupWrappers: true`,
		`inferChannelNameGroups: false`,
		`state.adminCategorySettings.virtualGroupSource = normalizeVirtualGroupSource(state.adminCategorySettings.virtualGroupSource, state.adminCategorySettings.inferChannelNameGroups === true)`,
		`state.adminCategorySettings.ecmEnabled = !!state.adminCategorySettings.ecmURL`,
		`state.adminCategorySettings.inferChannelNameGroups = state.adminCategorySettings.virtualGroupSource !== "group"`,
		`function virtualGroupSourceMode()`,
		`function inferredChannelNameGroupPaths(channel)`,
		`function updateOrganizationLayer(field, target)`,
		`Choose what appears in Live TV, then control how those names become folders.`,
		`Enable all`,
		`Folder rules`,
		`Channel-name folders`,
		`Collapse duplicate names`,
		`return !!adminECMURL();`,
		`virtual-label-control`,
		`placeholder=\"Groups\"`,
		`Alternative group name`,
		`Also show as`,
		`placeholder=\"Category | Subcategory\"`,
		`alias-builder`,
		`alias-table`,
		`alias-table-row`,
		`Keep names as provided`,
		`Split into nested folders`,
		`ECM URL`,
		`ecm-url-row`,
		`.settings-row.ecm-url-row input`,
		`data-admin-tab=\"general\"`,
		`data-admin-tab=\"playback\"`,
		`data-admin-tab=\"organization\"`,
		`data-admin-tab=\"events\"`,
		`data-admin-tab=\"integrations\"`,
		`data-admin-tab=\"manager\"`,
		`data-admin-ecm-field=\"url\"`,
		`content.setAttribute("role", "tabpanel")`,
		`content.innerHTML = state.adminTab === "manager" ? renderExternalChannelManager()`,
		`role=\"tab\"`,
		`aria-selected`,
		`admin-save-status`,
		`data-admin-category-field=\"mode\"`,
		`data-admin-alias-action=\"add\"`,
		`data-admin-alias-action=\"remove\"`,
		`data-admin-settings-action=\"save\"`,
		`data-admin-settings-action=\"discard\"`,
		`Saved plugin settings.`,
		`renderAdminTopbarActions();`,
		`function renderExternalChannelManager()`,
		`classList.toggle("is-admin-manager"`,
		`class=\"external-manager-surface\"`,
		`class=\"external-manager-frame\"`,
		`Unsaved changes.`,
		`Save`,
		`Discard`,
		`function effectiveChannel(channel)`,
		`/dispatcharr/api/admin-settings`,
		`/dispatcharr/api/refresh-channels`,
		`Retry profiles`,
		`data-admin-profile-refresh`,
		`siloCoreURL("/admin/plugins/installations/"`,
		`key: "category_settings"`,
		`state.adminCategorySettings = await loadAdminCategorySettings().catch(function()`,
		`row.keywords.join("\n")`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected admin page to include category mapping marker %q", want)
		}
	}
	if strings.Contains(body, `row.keywords.join("\\n")`) {
		t.Fatal("expected event keyword textareas to render real line breaks, not escaped newline text")
	}
	connectionInputStart := strings.Index(body, `function updateAdminConnectionField(field, target) {`)
	if connectionInputStart < 0 {
		t.Fatal("expected admin connection input handler")
	}
	connectionInputEnd := strings.Index(body[connectionInputStart:], `function adminLineupInventory(kind) {`)
	if connectionInputEnd < 0 {
		t.Fatal("expected admin connection payload after input handler")
	}
	connectionInputBody := body[connectionInputStart : connectionInputStart+connectionInputEnd]
	if strings.Count(connectionInputBody, `renderAdminPage();`) != 1 || !strings.Contains(connectionInputBody, `if (field === "sourceMode")`) || !strings.Contains(connectionInputBody, `renderAdminTopbarActions();`) {
		t.Fatal("connection text input must preserve focus while source mode changes may rebuild the form")
	}
	for _, want := range []string{`data-admin-lineup-kind`, `data-admin-lineup-id`, `data-admin-lineup-filter`, `channelProfiles: connection.channelProfiles`, `channelGroups: connection.channelGroups`} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected admin lineup selector marker %q", want)
		}
	}
	if strings.Contains(body, "dispatcharr-admin-token") {
		t.Fatal("expected admin page to rely on Silo route authorization, not a custom browser token")
	}
	if strings.Contains(body, `class="admin-tabs"`) || strings.Contains(body, `function renderAdminSidebarTabs()`) {
		t.Fatal("expected admin navigation to use the Silo-style sidebar")
	}
	if strings.Contains(body, `<div class=\"settings-card\"><div class=\"external-manager-head\"`) {
		t.Fatal("expected ECM iframe to render as a full action-area surface, not inside a settings card")
	}
	if strings.Contains(body, `external-manager-toolbar`) || strings.Contains(body, `Open in new window`) {
		t.Fatal("expected ECM iframe to render without a floating open-in-new-window overlay")
	}
	if strings.Contains(body, `https://`+`ecm.example.invalid`) {
		t.Fatal("expected admin page not to include a hardcoded ECM URL")
	}
	for _, removed := range []string{
		`Admin-only status panel. No usernames, passwords, or API keys are shown.`,
		`data-admin-connection-step=\"type\"`,
		`This source is loaded from legacy Silo plugin settings.`,
		`["m3u_xmltv", "M3U + XMLTV", "Playlist and guide URLs"]`,
		`<div class=\"settings-card\"><h2>Preview</h2>`,
		`function adminCategoryPreview()`,
		`Group Renames`,
		`data-admin-rename-action`,
		`data-admin-rename-field`,
		`function renderAdminCategoryRenameSettings()`,
	} {
		if strings.Contains(body, removed) {
			t.Fatalf("expected admin page to omit removed settings clutter %q", removed)
		}
	}
	for _, hidden := range []string{`<span>Home</span>`, `<span>Favorites</span>`, `<span>Guide</span>`, `aria-label="Live TV sections"`} {
		if strings.Contains(body, hidden) {
			t.Fatalf("expected admin page shell to hide user nav marker %q", hidden)
		}
	}
}

func TestDelimiterVirtualFoldersApplyToSourceGroups(t *testing.T) {
	t.Parallel()

	script := extractPlayerScript(t)
	context := map[string]any{
		"state": map[string]any{
			"app": map[string]any{
				"channels": []map[string]any{
					{"id": "channel:world-cup", "name": "World Cup Feed", "categoryId": "cat:world-cup", "categoryName": "* World Cup"},
					{"id": "channel:admin-favorites", "name": "Admin Favorite", "categoryId": "cat:admin-favorites", "categoryName": "* Admin Favorites"},
					{"id": "channel:argentina-sports", "name": "Argentina Sports", "categoryId": "cat:argentina-sports", "categoryName": "* International | Argentina | Sports"},
					{"id": "channel:world-cup-replay", "name": "World Cup Replay", "categoryId": "cat:world-cup-replays", "categoryName": "World Cup Replays"},
					{"id": "channel:ny-local", "name": "NY | New York City | FOX 5 WNYW", "categoryId": "cat:locals", "categoryName": "Locals", "profileIds": []string{"profile-ny", "profile-us-tv"}},
					{"id": "channel:profile-us-tv-dup", "name": "Demo Channel", "categoryId": "cat:us-tv", "categoryName": "US TV", "profileIds": []string{"profile-us-tv"}},
					{"id": "channel:us-tv-dup", "name": "TV | Demo Channel", "categoryId": "cat:us-tv-pipe", "categoryName": "US | TV"},
					{"id": "channel:argentina-city", "name": "Argentina | Buenos Aires | Sports 1", "categoryId": "cat:intl-sports", "categoryName": "International Sports"},
					{"id": "channel:us-sports-mlb", "name": "MLB Teams Network", "categoryId": "cat:us-sports-mlb", "categoryName": "US | Sports | MLB Teams", "profileIds": []string{"profile-ny"}},
					{"id": "channel:ny-news-sports", "name": "NY Sports News", "categoryId": "cat:news-sports", "categoryName": "News | Sports | Regional", "profileIds": []string{"profile-ny"}},
					{"id": "channel:ny-us-news", "name": "NY News", "categoryId": "cat:us-tv-news", "categoryName": "US TV | News", "profileIds": []string{"profile-ny"}},
					{"id": "channel:md-afn", "name": "AFN", "categoryId": "cat:us-tv-afn", "categoryName": "US TV | AFN", "profileIds": []string{"profile-md"}},
					{"id": "channel:kids-ca", "name": "Kids Canada", "categoryId": "cat:intl-tv-ca", "categoryName": "International TV | CA", "profileIds": []string{"profile-kids", "profile-mixed"}},
					{"id": "channel:kids-uk", "name": "Kids UK", "categoryId": "cat:intl-tv-uk", "categoryName": "International TV | UK", "profileIds": []string{"profile-kids"}},
					{"id": "channel:mixed-news", "name": "Mixed News", "categoryId": "cat:intl-news", "categoryName": "International News | World", "profileIds": []string{"profile-mixed"}},
				},
				"categories": []map[string]any{
					{"id": "cat:world-cup", "name": "* World Cup"},
					{"id": "cat:admin-favorites", "name": "* Admin Favorites"},
					{"id": "cat:argentina-sports", "name": "* International | Argentina | Sports"},
					{"id": "cat:world-cup-replays", "name": "World Cup Replays"},
					{"id": "cat:locals", "name": "Locals"},
					{"id": "cat:us-tv", "name": "US TV"},
					{"id": "cat:us-tv-pipe", "name": "US | TV"},
					{"id": "cat:intl-sports", "name": "International Sports"},
					{"id": "cat:us-sports-mlb", "name": "US | Sports | MLB Teams"},
					{"id": "cat:news-sports", "name": "News | Sports | Regional"},
					{"id": "cat:us-tv-news", "name": "US TV | News"},
					{"id": "cat:us-tv-afn", "name": "US TV | AFN"},
					{"id": "cat:intl-tv-ca", "name": "International TV | CA"},
					{"id": "cat:intl-tv-uk", "name": "International TV | UK"},
					{"id": "cat:intl-news", "name": "International News | World"},
				},
				"source": map[string]any{
					"profiles": []map[string]any{
						{"id": "profile-ny", "name": "US TV | NY", "channelCount": 3},
						{"id": "profile-us-tv", "name": "US TV", "channelCount": 1},
						{"id": "profile-md", "name": "US TV | MD", "channelCount": 1},
						{"id": "profile-kids", "name": "International Kids", "channelCount": 2},
						{"id": "profile-mixed", "name": "Mixed Profile", "channelCount": 2},
					},
				},
			},
			"adminCategorySettings": map[string]any{
				"mode":                   "delimiter",
				"delimiter":              "pipe",
				"virtualGroupSource":     "group_channel",
				"inferChannelNameGroups": true,
				"categoryAliases": []map[string]any{
					{"sourcePath": "International | Argentina | Sports", "aliasPath": "Sports | Argentina"},
					{"sourcePath": "International | Argentina | Sports", "aliasPath": "World Cup | Argentina"},
					{"sourcePath": "US | Sports", "aliasPath": "Sports | US"},
					{"sourcePath": "News | Sports", "aliasPath": "Information | Athletics"},
					{"sourcePath": "US TV | News", "aliasPath": "US News"},
				},
			},
		},
	}

	result := runVirtualAliasScript(t, script, context)
	if !result.SourcePath {
		t.Fatalf("expected source path to remain visible: %+v", result)
	}
	if !result.ProfileGroupPath || !result.ProfileGroupRoot {
		t.Fatalf("expected profile plus channel group virtual paths to be present: %+v", result)
	}
	if !result.ProfileNestedGroupPath {
		t.Fatalf("expected every nested channel group segment beneath the profile path: %+v", result)
	}
	if !result.ProfileOverridePath {
		t.Fatalf("expected presentation overrides to remain scoped beneath each profile path: %+v", result)
	}
	if !result.ProfileSingleFolderOverridePath {
		t.Fatalf("expected presentation overrides to support a single destination folder: %+v", result)
	}
	if !result.ProfileAbsoluteOverridePath || !result.ProfileAbsolutePrefixOverridePath {
		t.Fatalf("expected presentation overrides to add absolute top-level paths in profile mode: %+v", result)
	}
	if !result.AdminSourcePrefixAvailable {
		t.Fatalf("expected parent source paths to be selectable for presentation overrides: %+v", result)
	}
	if !result.ProfileSelectionDefaultsAll || !result.ProfileSelectionFiltersChannels || !result.ProfileSelectionFiltersPaths || !result.ProfileSelectionFiltersPrograms || !result.ProfileSelectionFiltersEventChannels || !result.ProfileSelectionDropsStaleIDs {
		t.Fatalf("expected per-user profile selection to filter every Live TV discovery surface: %+v", result)
	}
	if result.ProfileOrganizationMode != "delimiter" {
		t.Fatalf("expected profile organization to require delimiter mode: %+v", result)
	}
	if !result.ProfileOnlyPath {
		t.Fatalf("expected profile-only organization to omit Dispatcharr group folders: %+v", result)
	}
	if !result.ProfileLocalMarketPath {
		t.Fatalf("expected profile locals to include inferred market path: %+v", result)
	}
	if !result.SelectedProfileScoped {
		t.Fatalf("expected an explicitly selected profile to hide other profile memberships: %+v", result)
	}
	if !result.RedundantWrapperFlattened || !result.RedundantWrapperExpanded || !result.MixedWrapperPreserved {
		t.Fatalf("expected redundant shared wrappers to flatten by default, remain configurable, and preserve mixed roots: %+v", result)
	}
	if !result.DuplicateProfileCollapsed || !result.DuplicateProfileExpanded || !result.SharedRootProfileCollapsed || !result.SharedRootProfileExpanded || !result.DuplicateGroupCollapsed || !result.DuplicateGroupExpanded {
		t.Fatalf("expected duplicate virtual group labels to collapse by default and expand when disabled: %+v", result)
	}
	if !result.SearchClearsMainHorizontalScroll {
		t.Fatalf("expected search rendering to clear stale main horizontal scroll: %+v", result)
	}
	if !result.AliasPath || !result.SecondAliasPath {
		t.Fatalf("expected Silo admin alias paths to be present: %+v", result)
	}
	if result.SourceCount != 1 || result.AliasCount != 1 || result.SecondAliasCount != 1 {
		t.Fatalf("expected source and alias counts to point at the same channel: %+v", result)
	}
	if !result.PrefixAliasPath || result.PrefixAliasCount != 1 {
		t.Fatalf("expected prefix alias subtree to include one channel: %+v", result)
	}
	if !result.InferredLocalGroup || !result.InferredLocalCityGroup || !result.InferredCountryGroup || !result.InferredCountryCityGroup {
		t.Fatalf("expected channel-name inference to add local and international city/country virtual groups: %+v", result)
	}
	if !result.ChannelOnlySourceHidden || !result.ChannelOnlyInferredShown {
		t.Fatalf("expected channel-pipe source mode to hide source group paths while preserving channel-name groups: %+v", result)
	}
	if result.ObjectParsedMode != "delimiter" {
		t.Fatalf("expected admin settings JSON object to preserve mode: %+v", result)
	}
	if result.StringParsedMode != "delimiter" {
		t.Fatalf("expected admin settings JSON string to preserve mode: %+v", result)
	}
	if !result.FeaturedSection || !result.FeaturedCategory {
		t.Fatalf("expected starred source category to render in featured section: %+v", result)
	}
	if !result.FeaturedRenamedSection {
		t.Fatalf("expected featured section label to use the configured group label: %+v", result)
	}
	if !result.ListingRenamedSection {
		t.Fatalf("expected channel listing section label to use the configured group label: %+v", result)
	}
	if !result.GuideRenamedAllOption {
		t.Fatalf("expected guide filter all option to use the configured group label: %+v", result)
	}
	if !result.VirtualRenamedBreadcrumb {
		t.Fatalf("expected virtual folder breadcrumbs to use the configured group label: %+v", result)
	}
	if !result.FeaturedAlphabetical {
		t.Fatalf("expected featured categories to render alphabetically by display name: %+v", result)
	}
	if result.FeaturedMarkerVisible {
		t.Fatalf("expected starred source category marker to be hidden: %+v", result)
	}
	if !result.FeaturedVirtualCategory {
		t.Fatalf("expected starred delimiter category to open the featured breadcrumb view: %+v", result)
	}
	if result.FeaturedSourceCategory {
		t.Fatalf("expected starred delimiter category to stop linking to the source-card view: %+v", result)
	}
	if !result.FeaturedBreadcrumbRoot || !result.FeaturedBreadcrumbPath || !result.FeaturedGuide {
		t.Fatalf("expected starred delimiter category to render featured breadcrumbs and guide: %+v", result)
	}
	if result.FeaturedGuideHeading || result.VirtualGuideHeading {
		t.Fatalf("expected virtual drilldown guide views to omit the redundant TV Guide heading: %+v", result)
	}
	if !result.FeaturedViewToggle || !result.FeaturedListView {
		t.Fatalf("expected featured virtual category to toggle between guide and channel list views: %+v", result)
	}
	if !result.SimpleFeaturedCategory || !result.SimpleFeaturedGuide || !result.SimpleFeaturedViewToggle || result.SimpleFeaturedSourcePage {
		t.Fatalf("expected simple starred groups to use the featured drilldown guide/list view: %+v", result)
	}
	if !result.VirtualBreadcrumbRoot {
		t.Fatalf("expected normal virtual group breadcrumb root to use the default configured label: %+v", result)
	}
	if !result.VirtualParentBrowseOnly || !result.VirtualParentSearchFirst {
		t.Fatalf("expected parent virtual folders to render folder cards and a search-first toolbar without loading a guide: %+v", result)
	}
	if result.FeaturedBackButton || result.VirtualBackButton {
		t.Fatalf("expected virtual drilldowns to omit the redundant Back button: %+v", result)
	}
	if result.ChannelCategoryName != "International | Argentina | Sports" {
		t.Fatalf("expected channel category display name to hide marker: %+v", result)
	}
	if !result.ReplayRewindable || result.NormalRewindable {
		t.Fatalf("expected only World Cup Replays channels to be rewindable: %+v", result)
	}
	if !result.ReplayPlayerClass || !result.ReplayPlayerNativeControlsAbsent || !result.ReplayPlayerTag {
		t.Fatalf("expected World Cup Replays player to use custom replay controls only: %+v", result)
	}
	if !result.EPGOverlapResolved {
		t.Fatalf("expected overlapping EPG programs to render without overlapping cells: %+v", result)
	}
	if !result.EPGLiveTitleMarker {
		t.Fatalf("expected EPG live title suffixes to render as dedicated accessible status markers: %+v", result)
	}
	if !result.GuideStartsAtCurrentSlot {
		t.Fatalf("expected guide window to start at the current half-hour slot: %+v", result)
	}
	if !result.ProgramSearchMatchesEPG {
		t.Fatalf("expected global search to match channels by EPG program title: %+v", result)
	}
	if !result.GuideWindowBounded {
		t.Fatalf("expected guide windowing to stay within the 60-row DOM bound: %+v", result)
	}
	if !result.DetailsFirstProgramClick {
		t.Fatalf("expected Search and On Later program clicks to open explicit Watch Now details: %+v", result)
	}
	if !result.DetailsLiveTag {
		t.Fatalf("expected live program details to render a dedicated live-status tag: %+v", result)
	}
	if !result.RecordingDeniedHidden || !result.RecordingAdminShown {
		t.Fatalf("expected recording controls to follow verified Dispatcharr permissions: %+v", result)
	}
	if !result.PlayerReturnContextRestored {
		t.Fatalf("expected player exit to restore browse and scroll context: %+v", result)
	}
	if !result.OnLaterDistinctAiringsPreserved || !result.OnLaterRepeatAiringsPreserved {
		t.Fatalf("expected On Later to preserve distinct and grouped repeat airings: %+v", result)
	}
	if !result.OnLaterShelfIncremental || !result.OnLaterAllGuidePicksExhaustive {
		t.Fatalf("expected On Later shelves to expose every guide entry incrementally: %+v", result)
	}
	if !result.OnLaterMalformedArtworkRejected {
		t.Fatalf("expected On Later cards to reject unsafe artwork URLs: %+v", result)
	}
}

func TestHTTPRoutesServerAppPageIncludesOrderedFavorites(t *testing.T) {
	t.Parallel()

	response, err := NewHTTPRoutesServer(cache.NewStore()).Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr"})
	if err != nil {
		t.Fatalf("app route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", response.GetStatusCode())
	}
	body := string(response.GetBody()) + "\n" + playerAppJavaScript() + "\n" + playerStylesCSS()
	for _, want := range []string{
		`favoriteOrder: []`,
		`function orderedFavoriteChannels(`,
		`function moveFavorite(channelID, direction)`,
		`function setChannelFavorite(channelID, enabled)`,
		`const isFavorite = setChannelFavorite(id, !favoriteMap()[id]);`,
		`data-favorite-move=\"up\"`,
		`data-favorite-move=\"down\"`,
		`clip-path: inset(0);`,
		`.epg-cell .epg-play { position: absolute; inset: 0;`,
		`max-width: 100%; overflow: hidden; white-space: nowrap;`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected app page to include UI marker %q", want)
		}
	}
	helperIndex := strings.Index(body, `function setChannelFavorite(channelID, enabled)`)
	if helperIndex == -1 {
		t.Fatalf("expected app page to include channel favorite helper")
	}
	helperBody := body[helperIndex:]
	saveIndex := strings.Index(helperBody, `savePrefs();`)
	if saveIndex == -1 {
		t.Fatalf("expected channel favorite helper to save Silo profile preferences")
	}
	if strings.Contains(helperBody[:strings.Index(helperBody, `function channelMatchesQuery(channel)`)], `postJSON("/dispatcharr/api/favorites"`) {
		t.Fatalf("expected channel favorite helper not to use the local plugin favorite cache endpoint")
	}
}

type virtualAliasResult struct {
	SourcePath                           bool   `json:"sourcePath"`
	ProfileGroupPath                     bool   `json:"profileGroupPath"`
	ProfileGroupRoot                     bool   `json:"profileGroupRoot"`
	ProfileNestedGroupPath               bool   `json:"profileNestedGroupPath"`
	ProfileOverridePath                  bool   `json:"profileOverridePath"`
	ProfileSingleFolderOverridePath      bool   `json:"profileSingleFolderOverridePath"`
	ProfileAbsoluteOverridePath          bool   `json:"profileAbsoluteOverridePath"`
	ProfileAbsolutePrefixOverridePath    bool   `json:"profileAbsolutePrefixOverridePath"`
	AdminSourcePrefixAvailable           bool   `json:"adminSourcePrefixAvailable"`
	ProfileSelectionDefaultsAll          bool   `json:"profileSelectionDefaultsAll"`
	ProfileSelectionFiltersChannels      bool   `json:"profileSelectionFiltersChannels"`
	ProfileSelectionFiltersPaths         bool   `json:"profileSelectionFiltersPaths"`
	ProfileSelectionFiltersPrograms      bool   `json:"profileSelectionFiltersPrograms"`
	ProfileSelectionFiltersEventChannels bool   `json:"profileSelectionFiltersEventChannels"`
	ProfileSelectionDropsStaleIDs        bool   `json:"profileSelectionDropsStaleIds"`
	ProfileOrganizationMode              string `json:"profileOrganizationMode"`
	ProfileOnlyPath                      bool   `json:"profileOnlyPath"`
	ProfileLocalMarketPath               bool   `json:"profileLocalMarketPath"`
	SelectedProfileScoped                bool   `json:"selectedProfileScoped"`
	RedundantWrapperFlattened            bool   `json:"redundantWrapperFlattened"`
	RedundantWrapperExpanded             bool   `json:"redundantWrapperExpanded"`
	MixedWrapperPreserved                bool   `json:"mixedWrapperPreserved"`
	DuplicateProfileCollapsed            bool   `json:"duplicateProfileCollapsed"`
	DuplicateProfileExpanded             bool   `json:"duplicateProfileExpanded"`
	SharedRootProfileCollapsed           bool   `json:"sharedRootProfileCollapsed"`
	SharedRootProfileExpanded            bool   `json:"sharedRootProfileExpanded"`
	SearchClearsMainHorizontalScroll     bool   `json:"searchClearsMainHorizontalScroll"`
	DuplicateGroupCollapsed              bool   `json:"duplicateGroupCollapsed"`
	DuplicateGroupExpanded               bool   `json:"duplicateGroupExpanded"`
	AliasPath                            bool   `json:"aliasPath"`
	SecondAliasPath                      bool   `json:"secondAliasPath"`
	PrefixAliasPath                      bool   `json:"prefixAliasPath"`
	SourceCount                          int    `json:"sourceCount"`
	AliasCount                           int    `json:"aliasCount"`
	SecondAliasCount                     int    `json:"secondAliasCount"`
	PrefixAliasCount                     int    `json:"prefixAliasCount"`
	InferredLocalGroup                   bool   `json:"inferredLocalGroup"`
	InferredLocalCityGroup               bool   `json:"inferredLocalCityGroup"`
	InferredCountryGroup                 bool   `json:"inferredCountryGroup"`
	InferredCountryCityGroup             bool   `json:"inferredCountryCityGroup"`
	ChannelOnlySourceHidden              bool   `json:"channelOnlySourceHidden"`
	ChannelOnlyInferredShown             bool   `json:"channelOnlyInferredShown"`
	ObjectParsedMode                     string `json:"objectParsedMode"`
	StringParsedMode                     string `json:"stringParsedMode"`
	FeaturedSection                      bool   `json:"featuredSection"`
	FeaturedRenamedSection               bool   `json:"featuredRenamedSection"`
	ListingRenamedSection                bool   `json:"listingRenamedSection"`
	GuideRenamedAllOption                bool   `json:"guideRenamedAllOption"`
	VirtualRenamedBreadcrumb             bool   `json:"virtualRenamedBreadcrumb"`
	FeaturedCategory                     bool   `json:"featuredCategory"`
	FeaturedAlphabetical                 bool   `json:"featuredAlphabetical"`
	FeaturedVirtualCategory              bool   `json:"featuredVirtualCategory"`
	FeaturedSourceCategory               bool   `json:"featuredSourceCategory"`
	FeaturedMarkerVisible                bool   `json:"featuredMarkerVisible"`
	FeaturedBreadcrumbRoot               bool   `json:"featuredBreadcrumbRoot"`
	FeaturedBreadcrumbPath               bool   `json:"featuredBreadcrumbPath"`
	FeaturedGuide                        bool   `json:"featuredGuide"`
	FeaturedGuideHeading                 bool   `json:"featuredGuideHeading"`
	FeaturedViewToggle                   bool   `json:"featuredViewToggle"`
	FeaturedListView                     bool   `json:"featuredListView"`
	FeaturedBackButton                   bool   `json:"featuredBackButton"`
	SimpleFeaturedCategory               bool   `json:"simpleFeaturedCategory"`
	SimpleFeaturedGuide                  bool   `json:"simpleFeaturedGuide"`
	SimpleFeaturedViewToggle             bool   `json:"simpleFeaturedViewToggle"`
	SimpleFeaturedSourcePage             bool   `json:"simpleFeaturedSourcePage"`
	VirtualBreadcrumbRoot                bool   `json:"virtualBreadcrumbRoot"`
	VirtualParentBrowseOnly              bool   `json:"virtualParentBrowseOnly"`
	VirtualParentSearchFirst             bool   `json:"virtualParentSearchFirst"`
	VirtualGuideHeading                  bool   `json:"virtualGuideHeading"`
	VirtualBackButton                    bool   `json:"virtualBackButton"`
	ChannelCategoryName                  string `json:"channelCategoryName"`
	ReplayRewindable                     bool   `json:"replayRewindable"`
	NormalRewindable                     bool   `json:"normalRewindable"`
	ReplayPlayerClass                    bool   `json:"replayPlayerClass"`
	ReplayPlayerNativeControlsAbsent     bool   `json:"replayPlayerNativeControlsAbsent"`
	ReplayPlayerTag                      bool   `json:"replayPlayerTag"`
	EPGOverlapResolved                   bool   `json:"epgOverlapResolved"`
	EPGLiveTitleMarker                   bool   `json:"epgLiveTitleMarker"`
	GuideStartsAtCurrentSlot             bool   `json:"guideStartsAtCurrentSlot"`
	ProgramSearchMatchesEPG              bool   `json:"programSearchMatchesEpg"`
	GuideWindowBounded                   bool   `json:"guideWindowBounded"`
	DetailsFirstProgramClick             bool   `json:"detailsFirstProgramClick"`
	DetailsLiveTag                       bool   `json:"detailsLiveTag"`
	RecordingDeniedHidden                bool   `json:"recordingDeniedHidden"`
	RecordingAdminShown                  bool   `json:"recordingAdminShown"`
	PlayerReturnContextRestored          bool   `json:"playerReturnContextRestored"`
	OnLaterDistinctAiringsPreserved      bool   `json:"onLaterDistinctAiringsPreserved"`
	OnLaterShelfIncremental              bool   `json:"onLaterShelfIncremental"`
	OnLaterAllGuidePicksExhaustive       bool   `json:"onLaterAllGuidePicksExhaustive"`
	OnLaterMalformedArtworkRejected      bool   `json:"onLaterMalformedArtworkRejected"`
	OnLaterRepeatAiringsPreserved        bool   `json:"onLaterRepeatAiringsPreserved"`
}

func extractPlayerScript(t *testing.T) string {
	t.Helper()

	script := playerAppJavaScript()
	if script == "" {
		t.Fatal("expected embedded app script")
	}
	return script
}

func TestPlayerAppCoreRequestRefreshesExpiredSiloSession(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	appScriptPath := filepath.Join(dir, "app.js")
	runnerPath := filepath.Join(dir, "runner.js")
	if err := os.WriteFile(appScriptPath, []byte(extractPlayerScript(t)), 0o600); err != nil {
		t.Fatalf("write app script: %v", err)
	}
	nodeScript := fmt.Sprintf(`
const fs = require("fs");
const vm = require("vm");
const source = fs.readFileSync(%q, "utf8").replace(/startGuideAutoRefresh\(\);[\s\S]*$/, "");
const stored = { refresh_token: "stale-refresh" };
const calls = [];
function response(status, body) {
  return { ok: status >= 200 && status < 300, status, text: async () => body ? JSON.stringify(body) : "", json: async () => body || {} };
}
const sandbox = {
  window: { location: { pathname: "/api/v1/plugins/14/dispatcharr/admin", search: "" }, addEventListener: () => {}, innerHeight: 800, scrollY: 0 },
  document: { documentElement: { dataset: {} }, body: {}, querySelectorAll: () => [], querySelector: () => null, getElementById: () => null, addEventListener: () => {}, contains: () => true },
  localStorage: { getItem: (key) => stored[key] || null, setItem: (key, value) => { stored[key] = String(value); } },
  sessionStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
  navigator: { sendBeacon: () => true },
  console,
  URLSearchParams,
  requestAnimationFrame: (callback) => { callback(); return 1; },
  cancelAnimationFrame: () => {},
  getComputedStyle: () => ({ getPropertyValue: () => "", fontSize: "16px" }),
  setTimeout,
  clearTimeout,
  setInterval,
  clearInterval,
  fetch: async (url, options = {}) => {
    const auth = options.headers && (options.headers.Authorization || options.headers.authorization) || "";
    calls.push({ url: String(url), auth });
    if (String(url) === "/api/v1/auth/refresh") return response(200, { access_token: "fresh-access", refresh_token: "fresh-refresh" });
    if (!auth) return response(401, { error: "unauthorized" });
    return response(204);
  },
};
vm.createContext(sandbox);
vm.runInContext(source, sandbox);
(async () => {
  await vm.runInContext('corePutNoContent("/api/v1/admin/plugins/installations/14/config", { key: "category_settings", value: {} })', sandbox);
  process.stdout.write(JSON.stringify({ calls, refreshToken: stored.refresh_token }));
})().catch((error) => { console.error(error); process.exit(1); });
`, appScriptPath)
	if err := os.WriteFile(runnerPath, []byte(nodeScript), 0o600); err != nil {
		t.Fatalf("write node runner: %v", err)
	}
	output, err := exec.Command("node", runnerPath).CombinedOutput()
	if err != nil {
		t.Fatalf("run core auth regression: %v\n%s", err, output)
	}
	var result struct {
		Calls []struct {
			URL  string `json:"url"`
			Auth string `json:"auth"`
		} `json:"calls"`
		RefreshToken string `json:"refreshToken"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode core auth regression: %v\n%s", err, output)
	}
	if len(result.Calls) != 2 || result.Calls[0].URL != "/api/v1/auth/refresh" || result.Calls[1].Auth != "Bearer fresh-access" {
		t.Fatalf("expected proactive token refresh followed by an authorized request; got %+v", result.Calls)
	}
	if result.RefreshToken != "fresh-refresh" {
		t.Fatalf("expected rotated refresh token to be stored, got %q", result.RefreshToken)
	}
}

func TestPlayerAppCoreRequestRefreshesExpiredSiloSessionOnAPIV2(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	appScriptPath := filepath.Join(dir, "app.js")
	runnerPath := filepath.Join(dir, "runner.js")
	if err := os.WriteFile(appScriptPath, []byte(extractPlayerScript(t)), 0o600); err != nil {
		t.Fatalf("write app script: %v", err)
	}
	nodeScript := fmt.Sprintf(`
const fs = require("fs");
const vm = require("vm");
const source = fs.readFileSync(%q, "utf8").replace(/startGuideAutoRefresh\(\);[\s\S]*$/, "");
const stored = { refresh_token: "stale-refresh" };
const calls = [];
function response(status, body) {
  return { ok: status >= 200 && status < 300, status, text: async () => body ? JSON.stringify(body) : "", json: async () => body || {} };
}
const sandbox = {
  window: { location: { pathname: "/api/v2/plugins/14/dispatcharr/admin", search: "" }, addEventListener: () => {}, innerHeight: 800, scrollY: 0 },
  document: { documentElement: { dataset: {} }, body: {}, querySelectorAll: () => [], querySelector: () => null, getElementById: () => null, addEventListener: () => {}, contains: () => true },
  localStorage: { getItem: (key) => stored[key] || null, setItem: (key, value) => { stored[key] = String(value); } },
  sessionStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
  navigator: { sendBeacon: () => true },
  console,
  URLSearchParams,
  requestAnimationFrame: (callback) => { callback(); return 1; },
  cancelAnimationFrame: () => {},
  getComputedStyle: () => ({ getPropertyValue: () => "", fontSize: "16px" }),
  setTimeout,
  clearTimeout,
  setInterval,
  clearInterval,
  fetch: async (url, options = {}) => {
    const auth = options.headers && (options.headers.Authorization || options.headers.authorization) || "";
    calls.push({ url: String(url), auth });
    if (String(url) === "/api/v2/auth/refresh") return response(200, { access_token: "fresh-access", refresh_token: "fresh-refresh" });
    if (!auth) return response(401, { error: "unauthorized" });
    return response(204);
  },
};
vm.createContext(sandbox);
vm.runInContext(source, sandbox);
(async () => {
  await vm.runInContext('corePutNoContent(siloCoreURL("/admin/plugins/installations/14/config"), { key: "category_settings", value: {} })', sandbox);
  process.stdout.write(JSON.stringify({ calls, refreshToken: stored.refresh_token }));
})().catch((error) => { console.error(error); process.exit(1); });
`, appScriptPath)
	if err := os.WriteFile(runnerPath, []byte(nodeScript), 0o600); err != nil {
		t.Fatalf("write node runner: %v", err)
	}
	output, err := exec.Command("node", runnerPath).CombinedOutput()
	if err != nil {
		t.Fatalf("run core auth v2 regression: %v\n%s", err, output)
	}
	var result struct {
		Calls []struct {
			URL  string `json:"url"`
			Auth string `json:"auth"`
		} `json:"calls"`
		RefreshToken string `json:"refreshToken"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode core auth v2 regression: %v\n%s", err, output)
	}
	if len(result.Calls) != 2 || result.Calls[0].URL != "/api/v2/auth/refresh" || result.Calls[1].URL != "/api/v2/admin/plugins/installations/14/config" || result.Calls[1].Auth != "Bearer fresh-access" {
		t.Fatalf("expected v2 token refresh followed by an authorized v2 request; got %+v", result.Calls)
	}
	if result.RefreshToken != "fresh-refresh" {
		t.Fatalf("expected rotated refresh token to be stored, got %q", result.RefreshToken)
	}
}

func TestPlayerSportsReplayWarningStaysInlineDuringRefresh(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	appScriptPath := filepath.Join(dir, "app.js")
	runnerPath := filepath.Join(dir, "runner.js")
	if err := os.WriteFile(appScriptPath, []byte(extractPlayerScript(t)), 0o600); err != nil {
		t.Fatalf("write app script: %v", err)
	}
	nodeScript := fmt.Sprintf(`
const fs = require("fs");
const vm = require("vm");
const source = fs.readFileSync(%q, "utf8").replace(/startGuideAutoRefresh\(\);[\s\S]*$/, "");
function makeElement() {
  return {
    innerHTML: "", textContent: "", style: {}, dataset: {},
    remove: () => {},
    classList: { add: () => {}, remove: () => {}, toggle: () => {} },
    setAttribute: () => {}, removeAttribute: () => {}, querySelector: () => null,
    querySelectorAll: () => [], addEventListener: () => {}, focus: () => {}
  };
}
const elements = {};
const sandbox = {
  window: { location: { pathname: "/api/v1/plugins/14/dispatcharr", search: "" }, addEventListener: () => {}, innerHeight: 800, scrollY: 0 },
  document: { documentElement: { dataset: {} }, body: makeElement(), activeElement: null, hidden: false, querySelectorAll: () => [], querySelector: () => makeElement(), getElementById: (id) => elements[id] = elements[id] || makeElement(), addEventListener: () => {}, contains: () => true },
  localStorage: { getItem: () => null, setItem: () => {} },
  sessionStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
  navigator: { sendBeacon: () => true }, console, URLSearchParams,
  requestAnimationFrame: (callback) => { callback(); return 1; }, cancelAnimationFrame: () => {},
  getComputedStyle: () => ({ getPropertyValue: () => "", fontSize: "16px" }),
  setTimeout, clearTimeout, setInterval, clearInterval, fetch: async () => ({ ok: true, status: 200, text: async () => "{}", json: async () => ({}) })
};
vm.createContext(sandbox);
const testSource = source + "\n" + [
  'state.app = { preferences: {}, source: {}, channels: [], categories: [] };',
  'state.adminCategorySettings = Object.assign(defaultAdminCategorySettings(), { sportsLibraryIds: [1] });',
  'state.sports = { events: [], leagues: [], source: "sportarr + EPG" };',
  'state.sportsReplayKey = "loaded";',
  'state.sportsReplaysError = "1 replay library is temporarily unavailable.";',
  'renderSportsBrowse = function(payload) { return renderSportsTabFilters(payload); };',
  'renderSportsPage();',
  'const rendered = document.getElementById("view").innerHTML;',
  'const standaloneWarning = rendered.indexOf("class=\\"sports-error\\"") !== -1;',
  'const warningSharesSourceLine = rendered.indexOf("Data by Sportarr + EPG <span class=\\"sports-replay-status\\">· Replays temporarily unavailable</span>") !== -1;',
  'state.sportsReplayKey = "";',
  'state.sportsReplaysError = "1 replay library is temporarily unavailable.";',
  'loadSportsLibraries = function() { return new Promise(function() {}); };',
  'loadSportsReplays(true);',
  'const errorPreservedDuringRefresh = state.sportsReplaysError !== "";',
  'state.sportsLibraries = null;',
  'state.sportsLibrariesError = "Sports libraries are temporarily unavailable.";',
  'coreGetJSON = function() { return new Promise(function() {}); };',
  'loadSportsLibraries(true);',
  'globalThis.__result = { standaloneWarning, warningSharesSourceLine, errorPreservedDuringRefresh, libraryErrorPreservedDuringRefresh: state.sportsLibrariesError !== "" };'
].join("\n");
vm.runInContext(testSource, sandbox);
process.stdout.write(JSON.stringify(sandbox.__result));
`, appScriptPath)
	if err := os.WriteFile(runnerPath, []byte(nodeScript), 0o600); err != nil {
		t.Fatalf("write sports replay warning runner: %v", err)
	}
	output, err := exec.Command("node", runnerPath).CombinedOutput()
	if err != nil {
		t.Fatalf("run sports replay warning regression: %v\n%s", err, output)
	}
	var result struct {
		StandaloneWarning           bool `json:"standaloneWarning"`
		WarningSharesSourceLine     bool `json:"warningSharesSourceLine"`
		ErrorPreservedDuringRefresh bool `json:"errorPreservedDuringRefresh"`
		LibraryErrorPreserved       bool `json:"libraryErrorPreservedDuringRefresh"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode sports replay warning regression: %v\n%s", err, output)
	}
	if result.StandaloneWarning || !result.WarningSharesSourceLine || !result.ErrorPreservedDuringRefresh || !result.LibraryErrorPreserved {
		t.Fatalf("expected replay warning to remain stable inside the sports source line, got %+v", result)
	}
}

func runVirtualAliasScript(t *testing.T, script string, context map[string]any) virtualAliasResult {
	t.Helper()

	payload, err := json.Marshal(context)
	if err != nil {
		t.Fatalf("marshal context: %v", err)
	}
	dir := t.TempDir()
	appScriptPath := filepath.Join(dir, "app.js")
	runnerPath := filepath.Join(dir, "runner.js")
	if err := os.WriteFile(appScriptPath, []byte(script), 0o600); err != nil {
		t.Fatalf("write app script: %v", err)
	}
	nodeScript := fmt.Sprintf(`
const fs = require("fs");
const vm = require("vm");
const input = %s;
const script = fs.readFileSync(%q, "utf8");
function makeElement() {
  const attributes = {};
  return {
    innerHTML: "",
    textContent: "",
    value: "",
    style: {},
    remove: () => {},
    classList: { add: () => {}, remove: () => {}, toggle: () => {} },
    setAttribute: (name, value) => { attributes[name] = String(value); },
    getAttribute: (name) => attributes[name] || null,
    removeAttribute: (name) => { delete attributes[name]; },
    focus: () => {},
    setSelectionRange: () => {},
    querySelector: () => null,
    querySelectorAll: () => [],
    closest: () => null,
    addEventListener: () => {},
    play: () => Promise.resolve(),
    pause: () => {},
    load: () => {},
  };
}
const mainElement = makeElement();
const documentListeners = {};
const sandbox = {
  window: { location: { pathname: "/api/v1/plugins/14/dispatcharr/admin", search: "" }, innerHeight: 800, scrollY: 0, scrollTo: function(x, y) { this.lastScroll = [x, y]; }, addEventListener: () => {} },
  document: { documentElement: { dataset: {} }, body: makeElement(), elements: {}, fullscreenElement: null, activeElement: null, querySelectorAll: () => [], querySelector: (selector) => selector === ".main" ? mainElement : makeElement(), getElementById: function(id) { this.elements[id] = this.elements[id] || makeElement(); return this.elements[id]; }, addEventListener: function(name, handler) { this.listeners[name] = this.listeners[name] || []; this.listeners[name].push(handler); }, listeners: documentListeners, contains: () => true },
  localStorage: { getItem: () => null, setItem: () => {} },
  navigator: { sendBeacon: () => true },
  console: { log: () => {}, warn: () => {}, error: () => {} },
  URLSearchParams,
  getComputedStyle: () => ({ getPropertyValue: () => "", fontSize: "16px" }),
  requestAnimationFrame: (callback) => { callback(); return 1; },
  setTimeout,
  clearTimeout,
};
sandbox.input = input;
vm.createContext(sandbox);
vm.runInContext(script, sandbox);
const result = vm.runInContext(`+"`"+`
Object.assign(state, input.state);
const epgWindow = guideWindow();
state.app.programs = [
  { id: "overlap-a", channelId: "channel:argentina-sports", title: "First overlapping program with a very long title \u1d38\u1da6\u1d5b\u1d49", startUnix: epgWindow.start, endUnix: epgWindow.start + 3600 },
  { id: "overlap-b", channelId: "channel:argentina-sports", title: "Second overlapping program", startUnix: epgWindow.start + 1800, endUnix: epgWindow.start + 5400 }
];
rebuildProgramIndex();
JSON.stringify((function() {
  const all = virtualCategoriesFromPaths("", function() { return true; }, true);
  state.adminCategorySettings.virtualGroupSource = "profile_group";
  normalizeAdminCategorySettings();
  const profileOrganizationMode = state.adminCategorySettings.mode;
  const profileAll = virtualCategoriesFromPaths("", function() { return true; }, true);
	  const nyLocalProfilePaths = virtualPathsForChannel(channelByID("channel:ny-local"));
	  const nestedProfileGroupPaths = virtualPathsForChannel(channelByID("channel:ny-news-sports"));
	  const singleFolderProfilePaths = virtualPathsForChannel(channelByID("channel:ny-us-news"));
	  const flattenedWrapperPaths = virtualPathsForChannel(channelByID("channel:kids-ca"));
	  const mixedWrapperPaths = virtualPathsForChannel(channelByID("channel:mixed-news"));
	  state.adminCategorySettings.flattenRedundantGroupWrappers = false;
	  normalizeAdminCategorySettings();
	  const expandedWrapperPaths = virtualPathsForChannel(channelByID("channel:kids-ca"));
	  state.adminCategorySettings.flattenRedundantGroupWrappers = true;
	  normalizeAdminCategorySettings();
	  state.adminCategorySettings.virtualGroupSource = "profile";
	  normalizeAdminCategorySettings();
	  const profileOnlyPaths = virtualPathsForChannel(channelByID("channel:ny-news-sports"));
	  const profileOnlyPath = profileOnlyPaths.length === 1 && profileOnlyPaths[0] === "US TV / NY";
	  state.adminCategorySettings.virtualGroupSource = "profile_group";
	  normalizeAdminCategorySettings();
  const profileOverride = profileAll.find(function(item) { return item.name === "US TV / NY / Information / Athletics / Regional"; });
  state.app.source.channelProfile = { id: "profile-ny", name: "US TV | NY" };
  const selectedProfilePaths = profilePathsForChannel(channelByID("channel:ny-local"));
  delete state.app.source.channelProfile;
  const duplicateProfilePaths = virtualPathsForChannel(channelByID("channel:profile-us-tv-dup"));
  const sharedRootProfilePaths = virtualPathsForChannel(channelByID("channel:md-afn"));
  state.adminCategorySettings.collapseDuplicateVirtualGroups = false;
  normalizeAdminCategorySettings();
  const duplicateProfileExpandedPaths = virtualPathsForChannel(channelByID("channel:profile-us-tv-dup"));
  const sharedRootProfileExpandedPaths = virtualPathsForChannel(channelByID("channel:md-afn"));
  state.adminCategorySettings.collapseDuplicateVirtualGroups = true;
  normalizeAdminCategorySettings();
  state.adminCategorySettings.virtualGroupSource = "group_channel";
  normalizeAdminCategorySettings();
  const usTVDuplicateGroupPaths = virtualPathsForChannel(channelByID("channel:us-tv-dup"));
  state.adminCategorySettings.collapseDuplicateVirtualGroups = false;
  normalizeAdminCategorySettings();
  const usTVDuplicateGroupExpandedPaths = virtualPathsForChannel(channelByID("channel:us-tv-dup"));
  state.adminCategorySettings.collapseDuplicateVirtualGroups = true;
  normalizeAdminCategorySettings();
  const source = all.find(function(item) { return item.name === "International / Argentina / Sports"; });
  const profileGroup = profileAll.find(function(item) { return item.name === "US TV / NY / Locals"; });
  const profileRoot = profileAll.find(function(item) { return item.name === "US TV"; });
  const alias = all.find(function(item) { return item.name === "Sports / Argentina"; });
  const secondAlias = all.find(function(item) { return item.name === "World Cup / Argentina"; });
  const prefixAlias = all.find(function(item) { return item.name === "Sports / US / MLB Teams"; });
  const channelsInSource = effectiveChannels(false).filter(function(channel) {
    return virtualPathsForChannel(channel).indexOf("International / Argentina / Sports") !== -1;
  });
  const channelsInAlias = effectiveChannels(false).filter(function(channel) {
    return virtualPathsForChannel(channel).indexOf("Sports / Argentina") !== -1;
  });
  const channelsInSecondAlias = effectiveChannels(false).filter(function(channel) {
    return virtualPathsForChannel(channel).indexOf("World Cup / Argentina") !== -1;
  });
  const channelsInPrefixAlias = effectiveChannels(false).filter(function(channel) {
    return virtualPathsForChannel(channel).indexOf("Sports / US / MLB Teams") !== -1;
  });
  const nyLocal = channelByID("channel:ny-local");
  const argentinaCity = channelByID("channel:argentina-city");
  const nyPaths = virtualPathsForChannel(nyLocal);
  const argentinaPaths = virtualPathsForChannel(argentinaCity);
  state.adminCategorySettings.virtualGroupSource = "channel";
  normalizeAdminCategorySettings();
  const channelOnlyArgentinaPaths = virtualPathsForChannel(argentinaCity);
  const channelOnlySourceHidden = channelOnlyArgentinaPaths.indexOf("International Sports") === -1;
  const channelOnlyInferredShown = channelOnlyArgentinaPaths.indexOf("International Sports / Argentina") !== -1;
  state.adminCategorySettings.virtualGroupSource = "group_channel";
  normalizeAdminCategorySettings();
  const grid = categoryGrid();
  state.adminCategorySettings.virtualGroupLabel = "Things";
  const renamedGrid = categoryGrid();
  renderGuidePage();
  const renamedGuideView = document.elements.view ? document.elements.view.innerHTML : "";
  state.category = "virtual:International / Argentina / Sports";
  renderLivePage();
  const renamedVirtualView = document.elements.view ? document.elements.view.innerHTML : "";
  state.category = "";
  state.adminCategorySettings.virtualGroupLabel = "Groups";
  const channel = channelByID("channel:argentina-sports");
  state.category = "featured:International / Argentina / Sports";
  renderLivePage();
  const featuredView = document.elements.view ? document.elements.view.innerHTML : "";
  state.category = "featured:Admin Favorites";
  renderLivePage();
  const simpleFeaturedView = document.elements.view ? document.elements.view.innerHTML : "";
  state.category = "featured:International / Argentina / Sports";
  state.virtualCategoryView = "list";
  renderLivePage();
  const featuredListView = document.elements.view ? document.elements.view.innerHTML : "";
  state.virtualCategoryView = "guide";
  state.category = "virtual:International / Argentina / Sports";
  renderLivePage();
  const virtualView = document.elements.view ? document.elements.view.innerHTML : "";
  const originalVirtualGroupSource = state.adminCategorySettings.virtualGroupSource;
  state.adminCategorySettings.virtualGroupSource = "profile_group";
  normalizeAdminCategorySettings();
  state.category = "virtual:US TV";
  renderLivePage();
  const virtualParentView = document.elements.view ? document.elements.view.innerHTML : "";
  const virtualParentBrowseOnly = virtualParentView.indexOf('data-category="virtual:US TV / NY"') !== -1
    && virtualParentView.indexOf('data-virtual-category-view="guide"') === -1
    && virtualParentView.indexOf('class="home-guide guide-scroll"') === -1;
  const virtualParentSearchFirst = virtualParentView.indexOf('id="folder-filter"') !== -1
    && (virtualParentView.indexOf('folder-filter-actions') === -1 || virtualParentView.indexOf('id="folder-filter"') < virtualParentView.indexOf('folder-filter-actions'));
  state.adminCategorySettings.virtualGroupSource = originalVirtualGroupSource;
  normalizeAdminCategorySettings();
  const replayChannel = channelByID("channel:world-cup-replay");
  state.currentChannel = replayChannel;
  renderPlayerPage();
	const replayPlayerView = document.elements.view ? document.elements.view.innerHTML : "";
	const epgHTML = renderEPGCells(channel, 0);
	const epgProgramCells = epgHTML.split('style="left: calc(').slice(1).map(function(part) {
		const pieces = part.split(' * var(--epg-slot)); width: calc(');
		const widthPart = pieces[1] ? pieces[1].split(' * var(--epg-slot) - 0.0625rem);')[0] : "";
		return { left: Number(pieces[0]), width: Number(widthPart) };
	});
	const epgOverlapResolved = epgProgramCells.length >= 2 && epgProgramCells[1].left + 0.001 >= epgProgramCells[0].left + epgProgramCells[0].width;
	const epgLiveTitleMarker = epgHTML.indexOf('class="epg-live-marker" aria-hidden="true"') !== -1 && epgHTML.indexOf('First overlapping program with a very long title (Live)"') !== -1;
const guideStartsAtCurrentSlot = guideWindow().start === Math.floor(Math.floor(Date.now() / 1000) / 1800) * 1800;
	const sameTitlePrograms = [
		{ id: "same-a", channelId: "channel:argentina-sports", title: "Local News", startUnix: epgWindow.start + 7200, endUnix: epgWindow.start + 10800 },
		{ id: "same-b", channelId: "channel:argentina-sports", title: "Local News", startUnix: epgWindow.start + 10800, endUnix: epgWindow.start + 14400 }
	];
	const onLaterDistinctAiringsPreserved = distinctOnLaterPrograms(sameTitlePrograms).length === 2;
	const shelfPrograms = Array.from({ length: 20 }, function(_, index) { return { id: "shelf-" + index, channelId: "channel:argentina-sports", title: "Program " + index, startUnix: epgWindow.start + 7200 + index * 1800, endUnix: epgWindow.start + 9000 + index * 1800 }; });
	state.onLaterShelfLimits = {};
	const limitedShelf = onLaterShelfHTML("Test Shelf", shelfPrograms);
	state.onLaterShelfLimits[onLaterShelfKey("Test Shelf")] = 36;
	const expandedShelf = onLaterShelfHTML("Test Shelf", shelfPrograms);
	let restoredShelfFocus = false;
	const restoredCard = { offsetLeft: 640, querySelector: function() { return { focus: function() { restoredShelfFocus = true; } }; } };
	const restoredRail = { scrollLeft: 0, querySelectorAll: function() { return Array.from({ length: 19 }, function(_, index) { return index === 18 ? restoredCard : {}; }); } };
	const restoredShelf = { querySelector: function() { return restoredRail; } };
	const restoreView = document.getElementById("view");
	const originalRestoreQuery = restoreView.querySelector;
	restoreView.querySelector = function(selector) { return selector === '[data-onlater-shelf="test-shelf"]' ? restoredShelf : null; };
	const shelfPositionRestored = restoreOnLaterShelfPosition("test-shelf", 18, 240);
	restoreView.querySelector = originalRestoreQuery;
	const onLaterShelfIncremental = limitedShelf.indexOf('data-onlater-more="test-shelf"') !== -1
		&& expandedShelf.indexOf('data-onlater-more="test-shelf"') === -1
		&& shelfPositionRestored && restoredShelfFocus && restoredRail.scrollLeft === 624;
	const farFuture = Math.floor(Date.now() / 1000) + 12 * 86400;
	const farProgram = { id: "far-guide", channelId: "channel:argentina-sports", title: "Far Future Drama", startUnix: farFuture, endUnix: farFuture + 3600 };
	const defaultShelves = onLaterShelves([farProgram], "all", "all");
	const allGuideShelf = defaultShelves.find(function(shelf) { return shelf.title === "All Guide Picks"; });
	const onLaterAllGuidePicksExhaustive = !!allGuideShelf && allGuideShelf.programs.some(function(program) { return program.id === "far-guide"; });
	const malformedArtworkCard = renderProgramDiscoveryCard({ id: "unsafe-art", channelId: "channel:argentina-sports", title: "Unsafe Art", imageUrl: "javascript:alert(1)", startUnix: farFuture, endUnix: farFuture + 3600 });
	const onLaterMalformedArtworkRejected = malformedArtworkCard.indexOf('javascript:alert') === -1 && malformedArtworkCard.indexOf('on-later-card-fallback') !== -1;
	const repeatAiringCard = renderOnLaterAiringCard({ key: "Local News", title: "Local News", programs: sameTitlePrograms });
	const singleAiringCard = renderOnLaterAiringCard({ key: "Local News", title: "Local News", programs: [sameTitlePrograms[0]] });
	const sameTitleDifferentChannel = Object.assign({}, sameTitlePrograms[0], { id: "same-other-channel", channelId: "channel:argentina-city" });
	const otherChannelAiringCard = renderOnLaterAiringCard({ key: "Local News", title: "Local News", programs: [sameTitleDifferentChannel] });
	const groupedSameChannel = groupedUpcomingAirings(sameTitlePrograms, "");
	const groupedSameChannelDifferentCategories = groupedUpcomingAirings([
		Object.assign({}, sameTitlePrograms[0], { categories: ["News"] }),
		Object.assign({}, sameTitlePrograms[1], { categories: ["Special"] }),
	], "");
	const groupedDifferentChannels = groupedUpcomingAirings([sameTitlePrograms[0], sameTitleDifferentChannel], "");
	const originalOnLaterPrograms = state.app.programs;
	state.app.programs = originalOnLaterPrograms.concat(sameTitlePrograms, [sameTitleDifferentChannel]);
	rebuildProgramIndex();
	state.searchType = "programs";
	state.searchAiringChannel = "channel:argentina-city";
	const scopedSearchSections = searchResultSections("local news");
	const scopedGuidePrograms = scopedSearchSections.find(function(section) { return section.id === "programs"; });
	const scopedAiringResults = !!scopedGuidePrograms && scopedGuidePrograms.rows.length === 1
		&& scopedGuidePrograms.rows[0].attrs.indexOf('data-search-program-channel="channel:argentina-city"') !== -1;
	state.app.programs = originalOnLaterPrograms;
	rebuildProgramIndex();
	state.searchAiringChannel = "";
	const onLaterRepeatAiringsPreserved = repeatAiringCard.indexOf('data-search-airing="Local News"') !== -1
		&& repeatAiringCard.indexOf('data-search-airing-channel="channel:argentina-sports"') !== -1
		&& repeatAiringCard.indexOf('2 airings') !== -1
		&& singleAiringCard.indexOf('data-search-airing="Local News"') !== -1
		&& singleAiringCard.indexOf('1 airing') !== -1
		&& otherChannelAiringCard.indexOf('data-search-airing-channel="channel:argentina-city"') !== -1
		&& groupedSameChannel.length === 1 && groupedSameChannelDifferentCategories.length === 1
		&& groupedDifferentChannels.length === 2 && scopedAiringResults;
	state.view = "home";
	state.category = "";
	state.query = "Second overlapping";
	const programSearchMatchesEPG = visibleChannels(false).some(function(item) { return item.id === "channel:argentina-sports"; });
	state.currentChannel = null;
	state.view = "search";
	state.searchQuery = "overlap";
	const searchProgramTarget = {
		closest: function(selector) { return selector === "[data-search-program-channel]" ? this : null; },
		getAttribute: function(name) { return name === "data-search-program-channel" ? "channel:argentina-sports" : (name === "data-search-program" ? "overlap-a" : ""); }
	};
	(document.listeners.click || []).forEach(function(handler) {
		handler({ target: searchProgramTarget, preventDefault: function() {} });
	});
	const programModal = document.getElementById("program-details-root");
	const detailsFirstProgramClick = !!state.programDetails && state.programDetails.programID === "overlap-a" && programModal.innerHTML.indexOf("Watch Now") !== -1 && state.currentChannel === null && state.view === "search";
	const detailsLiveTag = programModal.innerHTML.indexOf('<span class="is-live">Live now</span>') !== -1;
	const originalSource = state.app.source;
	const originalCapabilities = state.app.capabilities;
	const originalRecordingCapability = state.recordingCapability;
	state.app.source = { mode: "direct_login" };
	state.app.capabilities = { recordings: true };
	state.recordingCapability = { available: true, canSchedule: false, reason: "Scheduling requires a Dispatcharr admin account or Admin API Key." };
	renderProgramDetailsModal();
	const recordingDeniedControlsHidden = programModal.innerHTML.indexOf("data-program-detail-schedule") === -1 && !recordingSchedulingEnabled();
	state.recordingCapability = { available: true, canSchedule: true };
	renderProgramDetailsModal();
	const recordingAdminControlsShown = programModal.innerHTML.indexOf("data-program-detail-schedule") !== -1 && recordingSchedulingEnabled();
	state.app.source = originalSource;
	state.app.capabilities = originalCapabilities;
	state.recordingCapability = originalRecordingCapability;
	state.programDetails = null;
	renderProgramDetailsModal();

	state.view = "player";
	state.playerReturnContext = { view: "guide", category: "source:cat:argentina-sports", query: "sports", folderQuery: "Argentina", scrollY: 47, mainScrollTop: 63, guideScrollLeft: 91, guideScrollTop: 117 };
	returnFromPlayer();
	const restoredGuideScroll = document.getElementById("guide-scroll");
	const playerReturnContextRestored = state.view === "guide" && state.category === "source:cat:argentina-sports" && state.query === "sports" && state.folderQuery === "Argentina" && state.playerReturnContext === null && window.lastScroll[1] === 47 && document.querySelector(".main").scrollTop === 63 && restoredGuideScroll.scrollLeft === 91 && restoredGuideScroll.scrollTop === 117;

	state.guideChannels = Array.from({ length: 2521 }, function(_, index) { return { id: "window-channel-" + index, name: "Channel " + index, categoryId: "" }; });
	state.view = "guide";
	state.guideLoading = false;
	state.guideWindowStart = -1;
	state.guideWindowEnd = -1;
	restoredGuideScroll.scrollTop = 90000;
	restoredGuideScroll.clientHeight = 700;
	restoredGuideScroll.querySelector = function(selector) { return selector === ".time-head" ? { offsetHeight: 32 } : null; };
	renderGuideWindow(true);
	const renderedGuideRows = (document.getElementById("epg").innerHTML.match(/class="epg-row"/g) || []).length;
	const guideWindowBounded = state.guideWindowStart > 0 && renderedGuideRows > 0 && renderedGuideRows <= 40 && renderedGuideRows === state.guideWindowEnd - state.guideWindowStart;
	const originalPreferences = state.app.preferences;
	const originalPrograms = state.app.programs;
	state.app.preferences = defaultPrefs();
	normalizePreferences();
	const defaultProfileChannelIDs = effectiveChannels(false).map(function(channel) { return channel.id; });
	const profileSelectionDefaultsAll = defaultProfileChannelIDs.indexOf("channel:ny-local") !== -1 && defaultProfileChannelIDs.indexOf("channel:profile-us-tv-dup") !== -1;
	state.app.preferences.profileSelection = { mode: "selected", profileIds: ["profile-ny", "profile-stale"] };
	normalizePreferences();
	state.app.programs = [
	  { id: "program-profile-ny", channelId: "channel:ny-local", title: "NY News", startUnix: epgWindow.start, endUnix: epgWindow.end },
	  { id: "program-profile-us", channelId: "channel:profile-us-tv-dup", title: "US News", startUnix: epgWindow.start, endUnix: epgWindow.end }
	];
	rebuildProgramIndex();
	const selectedProfileChannelIDs = effectiveChannels(false).map(function(channel) { return channel.id; });
	const userSelectedProfilePaths = profilePathsForChannel(channelByID("channel:ny-local"));
	const selectedProgramIDs = programsFor("").map(function(program) { return program.id; });
	const selectedEventChannels = uniqueEventChannels([channelByID("channel:ny-local"), channelByID("channel:profile-us-tv-dup")]);
	const profileSelectionFiltersChannels = selectedProfileChannelIDs.indexOf("channel:ny-local") !== -1 && selectedProfileChannelIDs.indexOf("channel:profile-us-tv-dup") === -1;
	const profileSelectionFiltersPaths = userSelectedProfilePaths.length === 1 && userSelectedProfilePaths[0] === "US TV / NY";
	const profileSelectionFiltersPrograms = selectedProgramIDs.length === 1 && selectedProgramIDs[0] === "program-profile-ny";
	const profileSelectionFiltersEventChannels = selectedEventChannels.length === 1 && selectedEventChannels[0].id === "channel:ny-local";
	const profileSelectionDropsStaleIDs = profileSelection().profileIds.length === 1 && profileSelection().profileIds[0] === "profile-ny";
	state.app.preferences = originalPreferences;
	state.app.programs = originalPrograms;
	normalizePreferences();
	rebuildProgramIndex();
	document.querySelector(".main").scrollLeft = 103;
	state.view = "search";
	render();
	const searchClearsMainHorizontalScroll = document.querySelector(".main").scrollLeft === 0;
	return {
    sourcePath: !!source,
    profileGroupPath: !!profileGroup,
    profileGroupRoot: !!profileRoot,
	    profileNestedGroupPath: nestedProfileGroupPaths.indexOf("US TV / NY / News / Sports / Regional") !== -1,
	    profileOverridePath: !!profileOverride && nestedProfileGroupPaths.indexOf("US TV / NY / Information / Athletics / Regional") !== -1,
	    profileSingleFolderOverridePath: singleFolderProfilePaths.indexOf("US TV / NY / US News") !== -1,
	    profileAbsoluteOverridePath: singleFolderProfilePaths.indexOf("US News") !== -1,
	    profileAbsolutePrefixOverridePath: nestedProfileGroupPaths.indexOf("Information / Athletics / Regional") !== -1,
	    adminSourcePrefixAvailable: adminSourceGroups().some(function(group) { return group.sourcePath === "News" && group.count > 0; }),
    profileSelectionDefaultsAll: profileSelectionDefaultsAll,
    profileSelectionFiltersChannels: profileSelectionFiltersChannels,
    profileSelectionFiltersPaths: profileSelectionFiltersPaths,
    profileSelectionFiltersPrograms: profileSelectionFiltersPrograms,
    profileSelectionFiltersEventChannels: profileSelectionFiltersEventChannels,
    profileSelectionDropsStaleIds: profileSelectionDropsStaleIDs,
    profileOrganizationMode: profileOrganizationMode,
	profileOnlyPath: profileOnlyPath,
    profileLocalMarketPath: nyLocalProfilePaths.indexOf("US TV / NY / Locals / New York City") !== -1,
    selectedProfileScoped: selectedProfilePaths.length === 1 && selectedProfilePaths[0] === "US TV / NY",
    redundantWrapperFlattened: flattenedWrapperPaths.indexOf("International Kids / CA") !== -1 && flattenedWrapperPaths.indexOf("International Kids / International TV / CA") === -1,
    redundantWrapperExpanded: expandedWrapperPaths.indexOf("International Kids / International TV / CA") !== -1,
    mixedWrapperPreserved: mixedWrapperPaths.indexOf("Mixed Profile / International News / World") !== -1 && mixedWrapperPaths.indexOf("Mixed Profile / World") === -1,
    duplicateProfileCollapsed: duplicateProfilePaths.indexOf("US TV") !== -1 && duplicateProfilePaths.indexOf("US TV / US TV") === -1,
    duplicateProfileExpanded: duplicateProfileExpandedPaths.indexOf("US TV / US TV") !== -1,
    sharedRootProfileCollapsed: sharedRootProfilePaths.indexOf("US TV / MD / AFN") !== -1 && sharedRootProfilePaths.indexOf("US TV / MD / US TV / AFN") === -1,
    sharedRootProfileExpanded: sharedRootProfileExpandedPaths.indexOf("US TV / MD / US TV / AFN") !== -1,
    searchClearsMainHorizontalScroll: searchClearsMainHorizontalScroll,
    duplicateGroupCollapsed: usTVDuplicateGroupPaths.indexOf("US / TV") !== -1 && usTVDuplicateGroupPaths.indexOf("US / TV / TV") === -1,
    duplicateGroupExpanded: usTVDuplicateGroupExpandedPaths.indexOf("US / TV / TV") !== -1,
    aliasPath: !!alias,
    secondAliasPath: !!secondAlias,
    prefixAliasPath: !!prefixAlias,
    sourceCount: channelsInSource.length,
    aliasCount: channelsInAlias.length,
    secondAliasCount: channelsInSecondAlias.length,
    prefixAliasCount: channelsInPrefixAlias.length,
    inferredLocalGroup: nyPaths.indexOf("US TV / Locals / NY") !== -1,
    inferredLocalCityGroup: nyPaths.indexOf("US TV / Locals / NY / New York City") !== -1,
    inferredCountryGroup: argentinaPaths.indexOf("International Sports / Argentina") !== -1,
    inferredCountryCityGroup: argentinaPaths.indexOf("International Sports / Argentina / Buenos Aires") !== -1,
    channelOnlySourceHidden: channelOnlySourceHidden,
    channelOnlyInferredShown: channelOnlyInferredShown,
    objectParsedMode: readAdminSettingsValue({ mode: "delimiter", delimiter: "pipe" }).mode,
    stringParsedMode: readAdminSettingsValue(JSON.stringify({ mode: "delimiter", delimiter: "pipe" })).mode,
    featuredSection: grid.indexOf(">Featured Groups<") !== -1,
    featuredRenamedSection: renamedGrid.indexOf(">Featured Things<") !== -1 && renamedGrid.indexOf(">Featured Groups<") === -1,
    listingRenamedSection: renamedGrid.indexOf(">Things<") !== -1 && renamedGrid.indexOf(">Channel Groups<") === -1,
    guideRenamedAllOption: renamedGuideView.indexOf(">All things</strong>") !== -1 && renamedGuideView.indexOf(">All channel groups</strong>") === -1,
    virtualRenamedBreadcrumb: renamedVirtualView.indexOf(">Things</button>") !== -1 && renamedVirtualView.indexOf(">Channel Groups</button>") === -1,
    featuredCategory: grid.indexOf("International | Argentina | Sports") !== -1,
    featuredAlphabetical: grid.indexOf(">Admin Favorites</strong>") !== -1 && grid.indexOf(">World Cup</strong>") !== -1 && grid.indexOf(">Admin Favorites</strong>") < grid.indexOf(">World Cup</strong>"),
    featuredVirtualCategory: grid.indexOf('data-category="featured:International / Argentina / Sports"') !== -1,
    featuredSourceCategory: grid.indexOf('data-category="source:cat:argentina-sports"') !== -1,
    featuredMarkerVisible: grid.indexOf("* International") !== -1,
    featuredBreadcrumbRoot: featuredView.indexOf(">Featured Groups</button>") !== -1,
    featuredBreadcrumbPath: featuredView.indexOf(">International</button>") !== -1 && featuredView.indexOf(">Argentina</button>") !== -1 && featuredView.indexOf(">Sports</button>") !== -1,
    featuredGuide: featuredView.indexOf('data-channel="channel:argentina-sports"') !== -1,
    featuredGuideHeading: featuredView.indexOf(">TV Guide<") !== -1,
    featuredViewToggle: featuredView.indexOf('data-virtual-category-view="guide"') !== -1 && featuredView.indexOf('data-virtual-category-view="list"') !== -1,
    featuredListView: featuredListView.indexOf(">Channels<") !== -1 && featuredListView.indexOf('class="virtual-channel-button" data-channel="channel:argentina-sports"') !== -1 && featuredListView.indexOf(">TV Guide<") === -1,
    featuredBackButton: featuredView.indexOf(">Back</button>") !== -1,
    simpleFeaturedCategory: grid.indexOf('data-category="featured:Admin Favorites"') !== -1,
    simpleFeaturedGuide: simpleFeaturedView.indexOf(">Featured Groups</button>") !== -1 && simpleFeaturedView.indexOf(">Admin Favorites</button>") !== -1 && simpleFeaturedView.indexOf('data-channel="channel:admin-favorites"') !== -1,
    simpleFeaturedViewToggle: simpleFeaturedView.indexOf('data-virtual-category-view="guide"') !== -1 && simpleFeaturedView.indexOf('data-virtual-category-view="list"') !== -1,
    simpleFeaturedSourcePage: simpleFeaturedView.indexOf(">Featured Groups<") !== -1 && simpleFeaturedView.indexOf(">Groups<") !== -1 && simpleFeaturedView.indexOf(">Admin Favorites<") !== -1,
    virtualBreadcrumbRoot: virtualView.indexOf(">Groups</button>") !== -1,
	virtualParentBrowseOnly: virtualParentBrowseOnly,
	virtualParentSearchFirst: virtualParentSearchFirst,
    virtualGuideHeading: virtualView.indexOf(">TV Guide<") !== -1,
    virtualBackButton: virtualView.indexOf(">Back</button>") !== -1,
    channelCategoryName: channel ? channel.categoryName : "",
    replayRewindable: isRewindableChannel(replayChannel),
    normalRewindable: isRewindableChannel(channel),
		replayPlayerClass: replayPlayerView.indexOf('class="playback-shell is-replay"') !== -1,
		replayPlayerNativeControlsAbsent: replayPlayerView.indexOf('controls></video>') === -1,
		replayPlayerTag: replayPlayerView.indexOf(">Replay</span>") !== -1,
		epgOverlapResolved: epgOverlapResolved,
		epgLiveTitleMarker: epgLiveTitleMarker,
		guideStartsAtCurrentSlot: guideStartsAtCurrentSlot,
		programSearchMatchesEpg: programSearchMatchesEPG,
		guideWindowBounded: guideWindowBounded,
		detailsFirstProgramClick: detailsFirstProgramClick,
		detailsLiveTag: detailsLiveTag,
		recordingDeniedHidden: recordingDeniedControlsHidden,
		recordingAdminShown: recordingAdminControlsShown,
		playerReturnContextRestored: playerReturnContextRestored,
		onLaterDistinctAiringsPreserved: onLaterDistinctAiringsPreserved,
		onLaterShelfIncremental: onLaterShelfIncremental,
		onLaterAllGuidePicksExhaustive: onLaterAllGuidePicksExhaustive,
		onLaterMalformedArtworkRejected: onLaterMalformedArtworkRejected,
		onLaterRepeatAiringsPreserved: onLaterRepeatAiringsPreserved
	};
})())
`+"`"+`, sandbox);
process.stdout.write(result);
`, string(payload), appScriptPath)
	if err := os.WriteFile(runnerPath, []byte(nodeScript), 0o600); err != nil {
		t.Fatalf("write runner script: %v", err)
	}
	cmd := exec.Command("node", runnerPath)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run node script: %v\n%s", err, output)
	}
	var result virtualAliasResult
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode node result: %v\n%s", err, output)
	}
	return result
}

func TestHTTPRoutesServerRecordingsDisabledForXtream(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		Catalog: model.CatalogState{
			Source:   model.LiveTVSource(model.SourceModeXtream),
			Channels: []model.Channel{{ID: "xtream:1", Name: "News HD"}},
		},
	})
	server := NewHTTPRoutesServerWithSettings(store, func() config.Settings {
		return config.Settings{
			SourceMode:      config.SourceModeXtream,
			XtreamBaseURL:   "https://dispatcharr.example.com",
			XtreamUsername:  "demo",
			XtreamPassword:  "secret",
			ChannelRefreshH: config.DefaultChannelRefreshHours,
			EPGRefreshH:     config.DefaultEPGRefreshHours,
		}
	})

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/api/recordings"})
	if err != nil {
		t.Fatalf("recordings route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", response.GetStatusCode())
	}
	var payload RecordingsPayload
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal recordings payload: %v", err)
	}
	if payload.Available || !strings.Contains(payload.Reason, "Dispatcharr Direct") {
		t.Fatalf("expected recordings disabled for xtream, got %+v", payload)
	}

	response, err = server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: "POST",
		Path:   "/dispatcharr/api/recordings",
		Body:   []byte(`{"channelId":"xtream:1","title":"News","startUnix":1700000000,"endUnix":1700003600}`),
	})
	if err != nil {
		t.Fatalf("recordings schedule route: %v", err)
	}
	if response.GetStatusCode() != 409 {
		t.Fatalf("expected 409, got %d", response.GetStatusCode())
	}
}

func TestHTTPRoutesServerRecordingsDisabledByAdminFlag(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		Catalog: model.CatalogState{
			Source:   model.LiveTVSource(model.SourceModeDirectLogin),
			Channels: []model.Channel{{ID: "ch-1", Name: "News HD"}},
		},
	})
	store.SetAdminSettings([]byte(`{"allowRecordingsByDefault":false}`))
	server := NewHTTPRoutesServerWithSettings(store, func() config.Settings {
		return config.Settings{SourceMode: config.SourceModeDirectLogin, DispatcharrURL: "https://dispatcharr.example.com"}
	})

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/api/recordings"})
	if err != nil {
		t.Fatalf("recordings route: %v", err)
	}
	var payload RecordingsPayload
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal recordings payload: %v", err)
	}
	if payload.Available || !strings.Contains(payload.Reason, "turned off") {
		t.Fatalf("expected recordings disabled by admin, got %+v", payload)
	}

	capability, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/api/recordings/capability"})
	if err != nil {
		t.Fatalf("capability route: %v", err)
	}
	var cap RecordingCapabilityPayload
	if err := json.Unmarshal(capability.GetBody(), &cap); err != nil {
		t.Fatalf("unmarshal capability: %v", err)
	}
	if cap.Available || cap.CanSchedule {
		t.Fatalf("expected capability unavailable when admin disables recordings, got %+v", cap)
	}

	schedule, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: "POST",
		Path:   "/dispatcharr/api/recordings",
		Body:   []byte(`{"channelId":"ch-1","title":"News","startUnix":1700000000,"endUnix":1700003600}`),
	})
	if err != nil {
		t.Fatalf("schedule route: %v", err)
	}
	if schedule.GetStatusCode() != 409 {
		t.Fatalf("expected 409, got %d", schedule.GetStatusCode())
	}

	app, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/api/app"})
	if err != nil {
		t.Fatalf("app route: %v", err)
	}
	var appPayload AppPayload
	if err := json.Unmarshal(app.GetBody(), &appPayload); err != nil {
		t.Fatalf("unmarshal app: %v", err)
	}
	if appPayload.Capabilities.Recordings {
		t.Fatal("app capabilities must not advertise recordings when admin disables them")
	}
}

func TestHTTPRoutesServerRecordingCapabilityRequiresDispatcharrAdmin(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name        string
		userLevel   int
		canSchedule bool
	}{
		{name: "standard user", userLevel: 1, canSchedule: false},
		{name: "admin user", userLevel: 10, canSchedule: true},
	} {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/accounts/token/":
					_, _ = w.Write([]byte(`{"access":"access-token","refresh":"refresh-token"}`))
				case "/api/accounts/users/me/":
					if r.Header.Get("Authorization") != "Bearer access-token" {
						http.Error(w, "missing auth", http.StatusUnauthorized)
						return
					}
					_, _ = fmt.Fprintf(w, `{"id":7,"username":"viewer","user_level":%d}`, tt.userLevel)
				default:
					http.NotFound(w, r)
				}
			}))
			defer upstream.Close()

			store := cache.NewStore()
			store.Replace(cache.Snapshot{Catalog: model.CatalogState{Source: model.LiveTVSource(model.SourceModeDirectLogin)}})
			server := NewHTTPRoutesServerWithSettings(store, func() config.Settings {
				return config.Settings{
					SourceMode:      config.SourceModeDirectLogin,
					DispatcharrURL:  upstream.URL,
					DispatcharrUser: "viewer",
					DispatcharrPass: "secret",
				}
			})

			response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodGet, Path: "/dispatcharr/api/recordings/capability"})
			if err != nil {
				t.Fatalf("recording capability route: %v", err)
			}
			if response.GetStatusCode() != http.StatusOK {
				t.Fatalf("expected 200, got %d", response.GetStatusCode())
			}
			var payload RecordingCapabilityPayload
			if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
				t.Fatalf("decode recording capability: %v", err)
			}
			if !payload.Available || payload.CanSchedule != tt.canSchedule {
				t.Fatalf("unexpected recording capability: %+v", payload)
			}
			if !tt.canSchedule && !strings.Contains(payload.Reason, "admin account or Admin API Key") {
				t.Fatalf("expected actionable permission reason, got %+v", payload)
			}
		})
	}
}

func TestHTTPRoutesServerRecordingCapabilityAllowsAdminAPIKeyMode(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/accounts/users/me/" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-API-Key") != "secret" || r.Header.Get("Authorization") != "ApiKey secret" {
			http.Error(w, "missing API key", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":7,"username":"admin","user_level":10}`))
	}))
	defer upstream.Close()

	store := cache.NewStore()
	store.Replace(cache.Snapshot{Catalog: model.CatalogState{Source: model.LiveTVSource(model.SourceModeDirectLogin)}})
	server := NewHTTPRoutesServerWithSettings(store, func() config.Settings {
		return config.Settings{
			SourceMode:        config.SourceModeAPIKey,
			DispatcharrURL:    upstream.URL,
			DispatcharrAPIKey: "secret",
			ChannelRefreshH:   config.DefaultChannelRefreshHours,
			EPGRefreshH:       config.DefaultEPGRefreshHours,
		}
	})

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodGet, Path: "/dispatcharr/api/recordings/capability"})
	if err != nil {
		t.Fatalf("recording capability route: %v", err)
	}
	var payload RecordingCapabilityPayload
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("decode recording capability: %v", err)
	}
	if !payload.Available || !payload.CanSchedule {
		t.Fatalf("expected Admin API Key mode to allow scheduling, got %+v", payload)
	}
}

func TestDvrEnabledForSourceAllowsDispatcharrDirectModes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		sourceMode model.SourceMode
		want       bool
	}{
		{name: "direct login", sourceMode: model.SourceModeDirectLogin, want: true},
		{name: "api key", sourceMode: model.SourceModeAPIKey, want: true},
		{name: "xtream", sourceMode: model.SourceModeXtream, want: false},
		{name: "m3u xmltv", sourceMode: model.SourceModeM3UXMLTV, want: false},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := dvrEnabledForSource(tt.sourceMode); got != tt.want {
				t.Fatalf("dvrEnabledForSource(%q) = %t, want %t", tt.sourceMode, got, tt.want)
			}
		})
	}
}

func TestHTTPRoutesServerScheduleRecordingReportsDispatcharrPermission(t *testing.T) {
	t.Parallel()

	const channelUUID = "dispatcharr-channel-1"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/accounts/token/":
			_, _ = w.Write([]byte(`{"access":"token","refresh":"refresh"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/channels/channels/":
			_, _ = w.Write([]byte(`[{"id":4131,"uuid":"` + channelUUID + `","name":"News HD","effective_name":"News HD","effective_tvg_id":"news.hd"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/channels/recordings/":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"detail":"You do not have permission to perform this action."}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"detail":"not found"}`))
		}
	}))
	defer upstream.Close()

	channel := model.Channel{
		ID:        model.StableChannelID(model.SourceModeDirectLogin, model.ChannelIdentity{UpstreamID: channelUUID, GuideID: "news.hd", Name: "News HD", StreamURL: upstream.URL + "/proxy/ts/stream/" + channelUUID}),
		Name:      "News HD",
		GuideID:   "news.hd",
		StreamURL: upstream.URL + "/proxy/ts/stream/" + channelUUID,
	}
	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		Catalog: model.CatalogState{
			Source:   model.LiveTVSource(model.SourceModeDirectLogin),
			Channels: []model.Channel{channel},
		},
	})
	server := NewHTTPRoutesServerWithSettings(store, func() config.Settings {
		return config.Settings{
			SourceMode:      config.SourceModeDirectLogin,
			DispatcharrURL:  upstream.URL,
			DispatcharrUser: "demo",
			DispatcharrPass: "secret",
			ChannelRefreshH: config.DefaultChannelRefreshHours,
			EPGRefreshH:     config.DefaultEPGRefreshHours,
		}
	})

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: http.MethodPost,
		Path:   "/dispatcharr/api/recordings",
		Body:   []byte(fmt.Sprintf(`{"channelId":%q,"title":"News","startUnix":1900000000,"endUnix":1900003600}`, channel.ID)),
	})
	if err != nil {
		t.Fatalf("schedule route: %v", err)
	}
	if response.GetStatusCode() != http.StatusForbidden {
		t.Fatalf("expected 403, got %d: %s", response.GetStatusCode(), response.GetBody())
	}
	if !strings.Contains(string(response.GetBody()), "admin account or API key") {
		t.Fatalf("expected actionable permission message, got %q", response.GetBody())
	}
}

func TestScheduleRecordingErrorResponseMapsDispatcharrAuthFailures(t *testing.T) {
	t.Parallel()

	for _, message := range []string{
		"unexpected status 401: {\"detail\":\"Authentication credentials were not provided.\"}",
		"unexpected status 403: {\"detail\":\"You do not have permission to perform this action.\"}",
		"unauthorized",
		"permission denied",
	} {
		response := scheduleRecordingErrorResponse(errors.New(message))
		if response.GetStatusCode() != http.StatusForbidden {
			t.Fatalf("expected auth failure %q to map to 403, got %d", message, response.GetStatusCode())
		}
		if !strings.Contains(string(response.GetBody()), "admin account or API key") {
			t.Fatalf("expected actionable auth message for %q, got %q", message, response.GetBody())
		}
	}
}

func TestHTTPRoutesServerScheduleRecordingAppliesPaddingWithoutProgramObject(t *testing.T) {
	t.Parallel()

	const channelUUID = "dispatcharr-channel-1"
	var posted map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/accounts/token/":
			_, _ = w.Write([]byte(`{"access":"token","refresh":"refresh"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/channels/channels/":
			_, _ = w.Write([]byte(`[{"id":4131,"uuid":"` + channelUUID + `","name":"News HD","effective_name":"News HD","effective_tvg_id":"news.hd"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/channels/recordings/":
			_ = json.NewDecoder(r.Body).Decode(&posted)
			_, _ = w.Write([]byte(`{"id":88,"status":"pending"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"detail":"not found"}`))
		}
	}))
	defer upstream.Close()

	channel := model.Channel{
		ID:        model.StableChannelID(model.SourceModeDirectLogin, model.ChannelIdentity{UpstreamID: channelUUID, GuideID: "news.hd", Name: "News HD", StreamURL: upstream.URL + "/proxy/ts/stream/" + channelUUID}),
		Name:      "News HD",
		GuideID:   "news.hd",
		StreamURL: upstream.URL + "/proxy/ts/stream/" + channelUUID,
	}
	store := cache.NewStore()
	store.Replace(cache.Snapshot{Catalog: model.CatalogState{Source: model.LiveTVSource(model.SourceModeDirectLogin), Channels: []model.Channel{channel}}})
	store.SetAdminSettings(json.RawMessage(`{"recordingPrePadMinutes":3,"recordingPostPadMinutes":5,"recordingComskipEnabled":true}`))
	server := NewHTTPRoutesServerWithSettings(store, func() config.Settings {
		return config.Settings{SourceMode: config.SourceModeDirectLogin, DispatcharrURL: upstream.URL, DispatcharrUser: "demo", DispatcharrPass: "secret", ChannelRefreshH: config.DefaultChannelRefreshHours, EPGRefreshH: config.DefaultEPGRefreshHours}
	})

	start := time.Unix(1900000000, 0).UTC()
	end := time.Unix(1900003600, 0).UTC()
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: http.MethodPost,
		Path:   "/dispatcharr/api/recordings",
		Body:   []byte(fmt.Sprintf(`{"channelId":%q,"programId":"program:news","title":"News","startUnix":%d,"endUnix":%d}`, channel.ID, start.Unix(), end.Unix())),
	})
	if err != nil {
		t.Fatalf("schedule route: %v", err)
	}
	if response.GetStatusCode() != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", response.GetStatusCode(), response.GetBody())
	}
	if posted["channel"] != float64(4131) {
		t.Fatalf("expected Dispatcharr channel id, got %#v", posted)
	}
	if posted["start_time"] != start.Add(-3*time.Minute).Format(time.RFC3339) || posted["end_time"] != end.Add(5*time.Minute).Format(time.RFC3339) {
		t.Fatalf("expected padded times without a nested program object, got %#v", posted)
	}
	custom, _ := posted["custom_properties"].(map[string]any)
	if _, ok := custom["program"]; ok {
		t.Fatalf("must not send program object that double-applies Dispatcharr offsets, got %#v", custom)
	}
	if custom["comskip"] != true || custom["title"] != "News" {
		t.Fatalf("expected comskip and title in custom properties, got %#v", custom)
	}
}

func TestHTTPRoutesServerStopAndDeleteRecording(t *testing.T) {
	t.Parallel()

	var methods []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/accounts/token/":
			_, _ = w.Write([]byte(`{"access":"token","refresh":"refresh"}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/channels/recordings/88/":
			methods = append(methods, "PATCH")
			_, _ = w.Write([]byte(`{"id":88,"status":"cancelled"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/channels/recordings/88/":
			methods = append(methods, "DELETE")
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"detail":"not found"}`))
		}
	}))
	defer upstream.Close()

	store := cache.NewStore()
	store.Replace(cache.Snapshot{Catalog: model.CatalogState{Source: model.LiveTVSource(model.SourceModeDirectLogin)}})
	server := NewHTTPRoutesServerWithSettings(store, func() config.Settings {
		return config.Settings{SourceMode: config.SourceModeDirectLogin, DispatcharrURL: upstream.URL, DispatcharrUser: "demo", DispatcharrPass: "secret", ChannelRefreshH: config.DefaultChannelRefreshHours, EPGRefreshH: config.DefaultEPGRefreshHours}
	})

	stop, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodPost, Path: "/dispatcharr/api/recordings/stop", Body: []byte(`{"id":"88"}`), Headers: map[string]string{"x-silo-user-role": "admin"}})
	if err != nil {
		t.Fatalf("stop route: %v", err)
	}
	if stop.GetStatusCode() != http.StatusOK {
		t.Fatalf("expected stop 200, got %d: %s", stop.GetStatusCode(), stop.GetBody())
	}
	del, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodPost, Path: "/dispatcharr/api/recordings/delete", Body: []byte(`{"id":"88"}`), Headers: map[string]string{"x-silo-user-role": "admin"}})
	if err != nil {
		t.Fatalf("delete route: %v", err)
	}
	if del.GetStatusCode() != http.StatusOK {
		t.Fatalf("expected delete 200, got %d: %s", del.GetStatusCode(), del.GetBody())
	}
	if strings.Join(methods, ",") != "PATCH,DELETE" {
		t.Fatalf("expected PATCH then DELETE against Dispatcharr, got %v", methods)
	}
}

func TestHTTPRoutesServerAppRouteHydratesColdCatalog(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	syncer := &stubCatalogSyncer{store: store}
	server := NewHTTPRoutesServerWithSyncer(store, func() config.Settings {
		return config.Settings{
			SourceMode:      config.SourceModeDirectLogin,
			DispatcharrURL:  "https://dispatcharr.example.com",
			DispatcharrUser: "demo",
			DispatcharrPass: "secret",
			ChannelRefreshH: 24,
			EPGRefreshH:     24,
		}
	}, syncer)

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/api/app"})
	if err != nil {
		t.Fatalf("app route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", response.GetStatusCode())
	}
	if syncer.calls != 1 {
		t.Fatalf("expected cold catalog sync once, got %d", syncer.calls)
	}

	var payload AppPayload
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal app payload: %v", err)
	}
	if len(payload.Channels) != 1 || payload.Channels[0].ID != "dispatcharr:news" {
		t.Fatalf("expected hydrated channel payload, got %+v", payload.Channels)
	}

	_, err = server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/api/app"})
	if err != nil {
		t.Fatalf("second app route: %v", err)
	}
	if syncer.calls != 1 {
		t.Fatalf("expected warm catalog to skip sync, got %d calls", syncer.calls)
	}
}

func TestHTTPRoutesServerAppRouteWarmsUnavailableAPIKeyProfilesInBackground(t *testing.T) {
	t.Parallel()

	settings := config.Settings{
		SourceMode:        config.SourceModeAPIKey,
		DispatcharrURL:    "https://dispatcharr.example.com",
		DispatcharrAPIKey: "secret",
		ChannelRefreshH:   24,
		EPGRefreshH:       24,
	}
	store := cache.NewStore()
	source := model.LiveTVSource(model.SourceModeDirectLogin)
	source.ProfileAccess = &model.ProfileAccess{Status: "unavailable", Message: "context canceled"}
	store.Replace(cache.Snapshot{
		ConfigKey: config.CatalogCacheKey(settings),
		Catalog: model.CatalogState{
			Source:   source,
			Channels: []model.Channel{{ID: "dispatcharr:old", Name: "Old Channel"}},
		},
	})
	done := make(chan struct{}, 1)
	syncer := &stubCatalogSyncer{store: store, done: done}
	server := NewHTTPRoutesServerWithSyncer(store, func() config.Settings { return settings }, syncer)

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodGet, Path: "/dispatcharr/api/app"})
	if err != nil {
		t.Fatalf("app route: %v", err)
	}
	if response.GetStatusCode() != http.StatusOK {
		t.Fatalf("expected app route to return immediately, got %d", response.GetStatusCode())
	}
	waitForStubSync(t, done)
	if syncer.channelCallCount() != 1 {
		t.Fatalf("expected one background profile refresh, got %d", syncer.channelCallCount())
	}
}

func TestHTTPRoutesServerAppRouteRefreshesStalePersistedSnapshotForCurrentSettings(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		ConfigKey: config.CatalogCacheKey(config.Settings{SourceMode: config.SourceModeXtream, XtreamBaseURL: "https://old.example.com", XtreamUsername: "demo"}),
		Catalog: model.CatalogState{
			Source:   model.LiveTVSource(model.SourceModeXtream),
			Channels: []model.Channel{{ID: "xtream:old", Name: "Old Channel"}},
		},
	})
	syncer := &stubCatalogSyncer{store: store}
	server := NewHTTPRoutesServerWithSyncer(store, func() config.Settings {
		return config.Settings{
			SourceMode:      config.SourceModeDirectLogin,
			DispatcharrURL:  "https://dispatcharr.example.com",
			DispatcharrUser: "demo",
			DispatcharrPass: "secret",
			ChannelRefreshH: 24,
			EPGRefreshH:     24,
		}
	}, syncer)

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/api/app"})
	if err != nil {
		t.Fatalf("app route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", response.GetStatusCode())
	}
	if syncer.calls != 1 {
		t.Fatalf("expected stale persisted snapshot to refresh, got %d calls", syncer.calls)
	}
	var payload AppPayload
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal app payload: %v", err)
	}
	if len(payload.Channels) != 1 || payload.Channels[0].ID != "dispatcharr:news" {
		t.Fatalf("expected current settings payload, got %+v", payload.Channels)
	}
}

func TestHTTPRoutesServerAppRouteClearsStalePersistedSnapshotWhenCurrentSettingsInvalid(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		ConfigKey: config.CatalogCacheKey(config.Settings{SourceMode: config.SourceModeXtream, XtreamBaseURL: "https://old.example.com", XtreamUsername: "demo"}),
		Catalog: model.CatalogState{
			Source:   model.LiveTVSource(model.SourceModeXtream),
			Channels: []model.Channel{{ID: "xtream:old", Name: "Old Channel"}},
		},
	})
	syncer := &stubCatalogSyncer{store: store}
	server := NewHTTPRoutesServerWithSyncer(store, func() config.Settings {
		return config.Settings{
			SourceMode:      config.SourceModeDirectLogin,
			DispatcharrURL:  "https://dispatcharr.example.com",
			DispatcharrUser: "demo",
			ChannelRefreshH: 24,
			EPGRefreshH:     24,
		}
	}, syncer)

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/api/app"})
	if err != nil {
		t.Fatalf("app route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", response.GetStatusCode())
	}
	if syncer.calls != 0 {
		t.Fatalf("expected invalid settings to skip sync, got %d calls", syncer.calls)
	}
	var payload AppPayload
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal app payload: %v", err)
	}
	if len(payload.Channels) != 0 {
		t.Fatalf("expected stale channels to be cleared, got %+v", payload.Channels)
	}
}

func TestHTTPRoutesServerRefreshRouteStartsBackgroundCatalogSync(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		Catalog: model.CatalogState{
			Source:   model.LiveTVSource(model.SourceModeDirectLogin),
			Channels: []model.Channel{{ID: "dispatcharr:old", Name: "Old Channel"}},
		},
	})
	store.ReplacePrograms([]model.Program{
		{ID: "program:old-1", ChannelID: "dispatcharr:old", Title: "Old Morning"},
		{ID: "program:old-2", ChannelID: "dispatcharr:old", Title: "Old Evening"},
	}, 100)
	block := make(chan struct{})
	done := make(chan struct{}, 1)
	syncer := &stubCatalogSyncer{store: store, block: block, done: done}
	server := NewHTTPRoutesServerWithSyncer(store, func() config.Settings {
		return config.Settings{
			SourceMode:      config.SourceModeDirectLogin,
			DispatcharrURL:  "https://dispatcharr.example.com",
			DispatcharrUser: "demo",
			DispatcharrPass: "secret",
			ChannelRefreshH: 24,
			EPGRefreshH:     24,
		}
	}, syncer)

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "POST", Path: "/dispatcharr/api/refresh", Headers: map[string]string{"X-Silo-User-Role": "admin"}})
	if err != nil {
		t.Fatalf("refresh route: %v", err)
	}
	if response.GetStatusCode() != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", response.GetStatusCode())
	}
	var payload AppPayload
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal app payload: %v", err)
	}
	if len(payload.Channels) != 1 || payload.Channels[0].ID != "dispatcharr:old" {
		t.Fatalf("expected current channel payload while sync runs, got %+v", payload.Channels)
	}
	if payload.Status.EPGStatus != "loading" {
		t.Fatalf("expected loading EPG status while sync runs, got %+v", payload.Status)
	}
	close(block)
	waitForStubSync(t, done)
	if syncer.forceCallCount() != 1 {
		t.Fatalf("expected refresh route to force guide purge sync, got %d force calls", syncer.forceCallCount())
	}
	if syncer.callCount() != 1 {
		t.Fatalf("expected refresh to force one sync, got %d calls", syncer.callCount())
	}
	current := store.Current()
	if len(current.Catalog.Channels) != 1 || current.Catalog.Channels[0].ID != "dispatcharr:news" {
		t.Fatalf("expected refreshed channel payload, got %+v", current.Catalog.Channels)
	}
	if current.Health.EPGStatus != "ok" || current.Health.EPGProgramCount != 1 {
		t.Fatalf("expected refreshed guide health, got %+v", current.Health)
	}
	if len(current.Catalog.Programs) != 1 || current.Catalog.Programs[0].ID != "program:1" {
		t.Fatalf("expected refreshed guide programs, got %+v", current.Catalog.Programs)
	}
}

func TestHTTPRoutesServerChannelRefreshRouteStartsChannelOnlySync(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	settings := config.Settings{
		SourceMode:        config.SourceModeAPIKey,
		DispatcharrURL:    "https://dispatcharr.example.com",
		DispatcharrAPIKey: "secret",
		ChannelRefreshH:   24,
		EPGRefreshH:       24,
	}
	store.Replace(cache.Snapshot{
		ConfigKey: config.CatalogCacheKey(settings),
		Catalog: model.CatalogState{
			Source:   model.LiveTVSource(model.SourceModeDirectLogin),
			Channels: []model.Channel{{ID: "dispatcharr:old", Name: "Old Channel"}},
		},
	})
	done := make(chan struct{}, 1)
	syncer := &stubCatalogSyncer{store: store, done: done}
	server := NewHTTPRoutesServerWithSyncer(store, func() config.Settings { return settings }, syncer)

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodPost, Path: "/dispatcharr/api/refresh-channels"})
	if err != nil {
		t.Fatalf("channel refresh route: %v", err)
	}
	if response.GetStatusCode() != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", response.GetStatusCode())
	}
	waitForStubSync(t, done)
	if syncer.channelCallCount() != 1 || syncer.forceCallCount() != 0 {
		t.Fatalf("expected channel-only refresh, got channels=%d force=%d", syncer.channelCallCount(), syncer.forceCallCount())
	}
}

func TestHTTPRoutesServerGuidePingRefreshesWhenAnyCheckedChannelIsMissingGuide(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	now := time.Now().Unix()
	settings := config.Settings{
		SourceMode:      config.SourceModeDirectLogin,
		DispatcharrURL:  "https://dispatcharr.example.com",
		DispatcharrUser: "demo",
		DispatcharrPass: "secret",
		ChannelRefreshH: 24,
		EPGRefreshH:     24,
	}
	source := model.LiveTVSource(model.SourceModeDirectLogin)
	source.ProfileAccess = &model.ProfileAccess{Status: "available", ProfileCount: 1}
	store.Replace(cache.Snapshot{Catalog: model.CatalogState{
		Source: source,
		Channels: []model.Channel{
			{ID: "dispatcharr:news", Name: "News HD"},
			{ID: "dispatcharr:sports", Name: "Sports HD"},
		},
	}, ConfigKey: config.CatalogCacheKey(settings)})
	store.ReplacePrograms([]model.Program{{
		ID:        "program:news",
		ChannelID: "dispatcharr:news",
		Title:     "Current News",
		StartUnix: now - 60,
		EndUnix:   now + 1800,
	}}, now)
	done := make(chan struct{}, 1)
	syncer := &stubCatalogSyncer{store: store, done: done}
	server := NewHTTPRoutesServerWithSyncer(store, func() config.Settings { return settings }, syncer)

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: http.MethodPost,
		Path:   "/dispatcharr/api/guide/ping",
		Body:   []byte(`{"channelIds":["dispatcharr:news","dispatcharr:sports"]}`),
	})
	if err != nil {
		t.Fatalf("guide ping: %v", err)
	}
	if response.GetStatusCode() != http.StatusAccepted {
		t.Fatalf("expected partial guide to start refresh, got %d", response.GetStatusCode())
	}
	var payload GuidePingPayload
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal guide ping payload: %v", err)
	}
	if payload.Status != "refreshing" || payload.CurrentPrograms != 1 {
		t.Fatalf("expected one covered channel and refreshing status, got %+v", payload)
	}
	waitForStubSync(t, done)
}

func TestHTTPRoutesServerLegacyFavoriteRouteRejectsProcessGlobalState(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServer(cache.NewStore())
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: "POST",
		Path:   "/dispatcharr/api/favorites",
		Body:   []byte(`{"id":"xtream:1","enabled":true}`),
	})
	if err != nil {
		t.Fatalf("favorite route: %v", err)
	}
	if response.GetStatusCode() != http.StatusGone {
		t.Fatalf("expected 410, got %d", response.GetStatusCode())
	}
}

type stubCatalogSyncer struct {
	store        *cache.Store
	calls        int
	forceCalls   int
	channelCalls int
	mu           sync.Mutex
	block        <-chan struct{}
	done         chan<- struct{}
}

func (s *stubCatalogSyncer) ForceSyncNow(ctx context.Context, settings config.Settings, nowUnix int64) error {
	s.mu.Lock()
	s.forceCalls++
	s.mu.Unlock()
	return s.SyncNow(ctx, settings, nowUnix)
}

func (s *stubCatalogSyncer) RefreshGuideOnlyNow(ctx context.Context, settings config.Settings, nowUnix int64) error {
	return s.SyncNow(ctx, settings, nowUnix)
}

func (s *stubCatalogSyncer) RefreshChannelsNow(ctx context.Context, settings config.Settings, nowUnix int64) error {
	s.mu.Lock()
	s.channelCalls++
	s.mu.Unlock()
	return s.SyncNow(ctx, settings, nowUnix)
}

func (s *stubCatalogSyncer) SyncNow(_ context.Context, settings config.Settings, nowUnix int64) error {
	if s.block != nil {
		<-s.block
	}
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	source := model.LiveTVSource(model.SourceModeDirectLogin)
	source.ProfileAccess = &model.ProfileAccess{Status: "available", ProfileCount: 1}
	s.store.Replace(cache.Snapshot{
		ConfigKey: config.CatalogCacheKey(settings),
		Catalog: model.CatalogState{
			Source:   source,
			Channels: []model.Channel{{ID: "dispatcharr:news", Name: "News HD"}},
			Programs: []model.Program{{ID: "program:1", ChannelID: "dispatcharr:news", Title: "Morning News", StartUnix: 100, EndUnix: 200}},
		},
		Health: model.SyncHealth{LastSuccessUnix: nowUnix},
	})
	if s.done != nil {
		select {
		case s.done <- struct{}{}:
		default:
		}
	}
	return nil
}

func (s *stubCatalogSyncer) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func (s *stubCatalogSyncer) forceCallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.forceCalls
}

func (s *stubCatalogSyncer) channelCallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.channelCalls
}

func waitForStubSync(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for background refresh")
	}
}

func TestHTTPRoutesServerLegacyPreferencesRouteRejectsProcessGlobalState(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServer(cache.NewStore())
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: "POST",
		Path:   "/dispatcharr/api/preferences",
		Body:   []byte(`{"favorites":{"channel:1":true},"favoriteOrder":["channel:1","channel:3"],"autoFavorites":{"channel:2":true},"hiddenCategories":{"sports":true},"sportsFavoriteTeams":{"mlb:cin":true},"keywordPasses":[{"id":"keyword:world-cup","keyword":"World Cup","createdAt":1234}],"recentChannels":["channel:1"],"continueWatching":{"channel:1":{"plays":3}},"playback":{"streamMode":"redirect","outputFormat":"hls"},"categoryParsing":{"enabled":true,"mode":"delimiter","delimiter":"pipe","regex":"","output":""},"customGroups":[{"id":"group:spanish","name":"Spanish","order":10}],"customGroupMemberships":{"group:spanish":["channel:1","channel:2"]}}`),
	})
	if err != nil {
		t.Fatalf("preferences route: %v", err)
	}
	if response.GetStatusCode() != http.StatusGone {
		t.Fatalf("expected 410, got %d", response.GetStatusCode())
	}
}

func TestHTTPRoutesServerAdminSettingsRoutePersistsPayload(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServer(cache.NewStore())
	var persisted map[string]any
	server.adminPersister = func(_ context.Context, payload map[string]any) error {
		persisted = payload
		return nil
	}
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method:  "POST",
		Path:    "/dispatcharr/api/admin-settings",
		Headers: map[string]string{"x-silo-user-role": "admin"},
		Body:    []byte(`{"mode":"normal","delimiter":"pipe","virtualGroupLabel":" Virtual Categories ","virtualGroupSource":"profile_group","ecmURL":" https://ecm.example.test/manage ","allowRecordingsByDefault":false,"onLaterEnabled":false,"sportsEnabled":false,"sportsLibraryIds":[12,0,-4,12,7.5,"19",3],"collapseDuplicateVirtualGroups":false,"flattenRedundantGroupWrappers":false,"inferChannelNameGroups":true,"categoryRenames":[{"sourcePath":" International | Arabic | Sports ","displayName":" International Sports "},{"sourcePath":"International | Arabic | Sports","displayName":"Duplicate Ignored"},{"sourcePath":"","displayName":"Nowhere"},{"sourcePath":"International | TV","displayName":""}],"categoryAliases":[{"sourcePath":" International | Arabic | Sports ","aliasPath":" Sports | Arabic "},{"sourcePath":"International | Arabic | Sports","aliasPath":"Sports | Arabic"},{"sourcePath":"International | Arabic | Sports","aliasPath":"World Cup | Arabic"},{"sourcePath":"","aliasPath":"Nowhere"},{"sourcePath":"International | Arabic | Sports","aliasPath":""}]}`),
	})
	if err != nil {
		t.Fatalf("admin settings route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", response.GetStatusCode())
	}

	response, err = server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method:  "GET",
		Path:    "/dispatcharr/api/admin-settings",
		Headers: map[string]string{"x-silo-user-role": "admin"},
	})
	if err != nil {
		t.Fatalf("admin settings route: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal admin settings: %v", err)
	}
	if payload["mode"] != "delimiter" || payload["delimiter"] != "pipe" {
		t.Fatalf("expected admin settings to persist: %+v", payload)
	}
	if payload["virtualGroupLabel"] != "Virtual Categories" {
		t.Fatalf("expected virtual group label to persist: %+v", payload)
	}
	if payload["virtualGroupSource"] != "profile_group" {
		t.Fatalf("expected virtual group source to persist: %+v", payload)
	}
	if payload["ecmEnabled"] != true || payload["ecmURL"] != "https://ecm.example.test/manage" {
		t.Fatalf("expected ECM URL to persist: %+v", payload)
	}
	if payload["allowRecordingsByDefault"] != false {
		t.Fatalf("expected admin recording default to persist: %+v", payload)
	}
	if payload["onLaterEnabled"] != false {
		t.Fatalf("expected On Later setting to persist: %+v", payload)
	}
	if payload["sportsEnabled"] != false {
		t.Fatalf("expected explicit sports disable to persist: %+v", payload)
	}
	ids, ok := payload["sportsLibraryIds"].([]any)
	if !ok || len(ids) != 2 || ids[0] != float64(12) || ids[1] != float64(3) {
		t.Fatalf("expected normalized sports library IDs to persist: %+v", payload["sportsLibraryIds"])
	}
	if payload["collapseDuplicateVirtualGroups"] != false {
		t.Fatalf("expected duplicate virtual group collapse setting to persist: %+v", payload)
	}
	if payload["flattenRedundantGroupWrappers"] != false {
		t.Fatalf("expected redundant wrapper flattening setting to persist: %+v", payload)
	}
	if payload["inferChannelNameGroups"] != true {
		t.Fatalf("expected channel-name group inference flag to persist: %+v", payload)
	}
	renames, ok := payload["categoryRenames"].([]any)
	if !ok || len(renames) != 1 {
		t.Fatalf("expected one normalized category rename, got %+v", payload["categoryRenames"])
	}
	firstRename, _ := renames[0].(map[string]any)
	if firstRename["sourcePath"] != "International | Arabic | Sports" || firstRename["displayName"] != "International Sports" {
		t.Fatalf("expected category rename to be trimmed and preserved, got %+v", firstRename)
	}
	aliases, ok := payload["categoryAliases"].([]any)
	if !ok || len(aliases) != 2 {
		t.Fatalf("expected two normalized category aliases, got %+v", payload["categoryAliases"])
	}
	firstAlias, _ := aliases[0].(map[string]any)
	secondAlias, _ := aliases[1].(map[string]any)
	if firstAlias["sourcePath"] != "International | Arabic | Sports" || firstAlias["aliasPath"] != "Sports | Arabic" {
		t.Fatalf("expected first category alias to be trimmed and preserved, got %+v", firstAlias)
	}
	if secondAlias["sourcePath"] != "International | Arabic | Sports" || secondAlias["aliasPath"] != "World Cup | Arabic" {
		t.Fatalf("expected second category alias to preserve another display path, got %+v", secondAlias)
	}
	if persisted["mode"] != "delimiter" || persisted["delimiter"] != "pipe" {
		t.Fatalf("expected admin settings to write through to host config: %+v", persisted)
	}
	if persisted["virtualGroupLabel"] != "Virtual Categories" {
		t.Fatalf("expected virtual group label to write through to host config: %+v", persisted)
	}
	if persisted["virtualGroupSource"] != "profile_group" {
		t.Fatalf("expected virtual group source to write through to host config: %+v", persisted)
	}
	if persisted["ecmEnabled"] != true || persisted["ecmURL"] != "https://ecm.example.test/manage" {
		t.Fatalf("expected ECM URL to write through to host config: %+v", persisted)
	}
	if persisted["allowRecordingsByDefault"] != false {
		t.Fatalf("expected admin recording default to write through to host config: %+v", persisted)
	}
	if persisted["onLaterEnabled"] != false {
		t.Fatalf("expected On Later setting to write through to host config: %+v", persisted)
	}
	if persisted["collapseDuplicateVirtualGroups"] != false {
		t.Fatalf("expected duplicate virtual group collapse setting to write through to host config: %+v", persisted)
	}
	if persisted["flattenRedundantGroupWrappers"] != false {
		t.Fatalf("expected redundant wrapper flattening setting to write through to host config: %+v", persisted)
	}
	if persisted["inferChannelNameGroups"] != true {
		t.Fatalf("expected channel-name group inference flag to write through to host config: %+v", persisted)
	}
	persistedRenames, ok := persisted["categoryRenames"].([]map[string]string)
	if !ok || len(persistedRenames) != 1 {
		t.Fatalf("expected category renames to write through to host config: %+v", persisted)
	}
	persistedAliases, ok := persisted["categoryAliases"].([]map[string]string)
	if !ok || len(persistedAliases) != 2 {
		t.Fatalf("expected category aliases to write through to host config: %+v", persisted)
	}
}

func TestPlayerUISupportsMovingChannelGroupsFromHomeToChannelsMenu(t *testing.T) {
	t.Parallel()

	page := playerPageHTMLTemplate
	script := playerAppJavaScript()
	if !strings.Contains(page, `id="primary-browse-nav"`) {
		t.Fatal("expected the Guide navigation item to expose a stable customization target")
	}
	for _, want := range []string{
		`sideMenuMode: "guide"`,
		`function channelGroupsInSideMenu()`,
		`state.adminCategorySettings.sideMenuMode = state.adminCategorySettings.sideMenuMode === "channels" ? "channels" : "guide";`,
		`+ (channelGroupsInSideMenu() ? "" : categoryGrid());`,
		`function renderChannelsPage()`,
		`function channelsBrowserHTML()`,
		`function attachChannelsPreview()`,
		`id=\"channels-preview\"`,
		`data-channels-group=`,
		`function allChannelsGuideTileHTML()`,
		`data-all-channels-guide=\"true\"`,
		`setView("guide")`,
		`else if (state.view === "channels") renderChannelsPage();`,
		`data-admin-identity-field=\"side-menu\"`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("expected configurable Channels navigation behavior to include %q", want)
		}
	}
}

func TestPlayerUIHidesChannelGroupGridInsideSelectedCategory(t *testing.T) {
	t.Parallel()

	script := playerAppJavaScript()
	if !strings.Contains(script, `(state.category ? "" : categoryGrid()) + sectionHeader(categoryName(state.category) || "Channels")`) {
		t.Fatal("selected custom and source groups must not repeat the root Channel Groups grid")
	}
}

func TestPlayerUIMyTVIsAlwaysAvailable(t *testing.T) {
	t.Parallel()

	page := playerPageHTMLTemplate
	script := playerAppJavaScript()
	styles := playerStylesCSS()
	if !strings.Contains(page, `data-view="mytv"`) {
		t.Fatal("expected the My TV navigation item to use the shared view visibility contract")
	}
	if !strings.Contains(styles, `[hidden] { display: none !important; }`) {
		t.Fatal("expected hidden navigation items to override component display styles")
	}
	for _, removed := range []string{`function onLaterEnabled()`, `data-admin-identity-field=\"on-later\"`, `Show On Later`, `Show My TV`} {
		if strings.Contains(script, removed) || strings.Contains(page, removed) {
			t.Fatalf("expected legacy On Later control %q to be removed", removed)
		}
	}
}

func TestPlayerUIMyTVSearchKeepsInputMounted(t *testing.T) {
	t.Parallel()

	script := playerAppJavaScript()
	start := strings.Index(script, `if (event.target && event.target.id === "my-tv-search")`)
	if start < 0 {
		t.Fatal("expected delegated My TV search input handler")
	}
	endOffset := strings.Index(script[start:], `if (event.target && event.target.id === "player-guide-search")`)
	if endOffset < 0 {
		t.Fatal("expected My TV search handler boundary")
	}
	handler := script[start : start+endOffset]
	if !strings.Contains(handler, `updateMyTVSearchSurface();`) {
		t.Fatal("expected My TV search to update only the result surface")
	}
	if strings.Contains(handler, `renderMyTVPage()`) || strings.Contains(handler, `.focus()`) {
		t.Fatal("My TV search must not replace or manually refocus its input while typing")
	}
	for _, want := range []string{`function updateMyTVSearchSurface()`, `id=\"my-tv-search-results\"`, `id=\"my-tv-dashboard\"`, `data-my-tv-search-clear=\"true\"`, `class=\"my-tv-header\"`} {
		if !strings.Contains(script, want) {
			t.Fatalf("expected stable My TV search surface marker %q", want)
		}
	}
}

func TestPlayerUIMyTVSearchBuildsTeamGamePassesFromLeagueRosters(t *testing.T) {
	t.Parallel()

	script := playerAppJavaScript()
	for _, want := range []string{
		`function ensureMyTVTeamCatalog(query)`,
		`function myTVBuiltInSportsPeople()`,
		`["Washington Nationals", "WSH"]`,
		`["Washington Commanders", "WAS"]`,
		`["Washington Wizards", "WAS"]`,
		`["Washington Capitals", "WSH"]`,
		`["Washington Mystics", "WAS"]`,
		`["D.C. United", "DC"]`,
		`"gamepass:" + catalog.id + ":" + slug`,
		`function sportsFavoriteTeamMatches(team)`,
		`loadSportsLeagueTeams(league)`,
		`Math.min(3, pending.length)`,
		`function myTVSportsPassLabel(team)`,
		`"mlb", "nfl", "nba", "nhl", "wnba", "mls"`,
		`(followed ? "Following" : "Follow")`,
		`Searching team rosters…`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("expected My TV team game-pass discovery to include %q", want)
		}
	}
	start := strings.Index(script, `if (event.target && event.target.id === "my-tv-search")`)
	if start < 0 {
		t.Fatal("expected delegated My TV search input handler")
	}
	endOffset := strings.Index(script[start:], `if (event.target && event.target.id === "player-guide-search")`)
	if endOffset < 0 || !strings.Contains(script[start:start+endOffset], `ensureMyTVTeamCatalog(state.myTVQuery);`) {
		t.Fatal("expected My TV searches to begin lazy league-roster discovery")
	}
}

func TestPlayerUIChannelGroupTilesIncludeSemanticGlyphs(t *testing.T) {
	t.Parallel()

	script := playerAppJavaScript()
	styles := playerStylesCSS()
	for _, want := range []string{
		`function categoryGlyphName(category)`,
		`class=\"tile-glyph\"`,
		`"kids": "<svg`,
		`"news": "<svg`,
		`"tv": "<svg`,
		`"collection": "<svg`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("expected channel-group glyph support to include %q", want)
		}
	}
	for _, want := range []string{`.tile .tile-glyph {`, `.tile .tile-glyph svg {`} {
		if !strings.Contains(styles, want) {
			t.Fatalf("expected channel-group glyph styles to include %q", want)
		}
	}
	if !strings.Contains(styles, `.tile .tile-glyph { width: 1.5rem; height: 2rem; border: 0; border-radius: 0; background: transparent;`) {
		t.Fatal("channel-group glyphs must remain visually unboxed")
	}
}

func TestPlayerAppUsesBrowserHistoryForNavigation(t *testing.T) {
	t.Parallel()

	script := playerAppJavaScript()
	functionSource := func(name string) string {
		start := strings.Index(script, "function "+name+"(")
		if start < 0 {
			return ""
		}
		rest := script[start+len("function "+name+"("):]
		next := strings.Index(rest, "\nfunction ")
		if next < 0 {
			return script[start:]
		}
		return script[start : start+len("function "+name+"(")+next]
	}
	for _, want := range []string{
		`function appRouteSnapshot()`,
		`function appRouteHash(snapshot)`,
		`function readAppRouteHash()`,
		`function commitAppRoute(mode)`,
		`function restoreAppRoute(snapshot)`,
		`window.history.pushState`,
		`window.history.replaceState`,
		`window.addEventListener("popstate"`,
		`window.initialAppRouteSnapshot = readAppRouteHash()`,
		`window.initialAppRouteSnapshot || readAppRouteHash()`,
		`function handleAppBootFailure(error)`,
		`}).catch(handleAppBootFailure);`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("browser navigation history must include %q", want)
		}
	}
	if strings.Contains(functionSource("commitAppRoute"), "Object.assign({}, window.history.state") {
		t.Fatal("commitAppRoute must not clone host history state")
	}
	boot := script
	if idx := strings.Index(script, "startGuideAutoRefresh();"); idx >= 0 {
		boot = script[idx:]
	}
	if strings.Contains(boot, `snapshot.view === "player" && snapshot.channelID`) {
		t.Fatal("boot must restore every hash route, not only player")
	}
	if !strings.Contains(boot, "restoreAppRoute(snapshot)") {
		t.Fatal("boot must restore the initial hash route after load")
	}
	for functionName := range map[string]bool{
		"setView":          true,
		"setCategory":      true,
		"setSportsTab":     true,
		"setSportsLeague":  true,
		"openSportsEvent":  true,
		"setEventTab":      true,
		"setEventCategory": true,
		"setAdminTab":      true,
	} {
		if !strings.Contains(functionSource(functionName), `commitAppRoute("push")`) {
			t.Fatalf("%s must create a browser history entry", functionName)
		}
	}
}

func TestHTTPRoutesServerAdminSettingsRouteReportsHostPersistFailure(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "category-settings.json")
	server := NewHTTPRoutesServerWithSyncerAndAdminSettingsFile(cache.NewStore(), nil, nil, path)
	server.adminPersister = func(context.Context, map[string]any) error {
		return fmt.Errorf("host timeout")
	}
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method:  "POST",
		Path:    "/dispatcharr/api/admin-settings",
		Headers: map[string]string{"x-silo-user-role": "admin"},
		Body:    []byte(`{"mode":"delimiter","delimiter":"pipe","ecmURL":"https://ecm.example.test/manage"}`),
	})
	if err != nil {
		t.Fatalf("admin settings route: %v", err)
	}
	if response.GetStatusCode() != http.StatusBadGateway {
		t.Fatalf("expected 502 when host persistence fails, got %d", response.GetStatusCode())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected private file fallback to be saved: %v", err)
	}
	if !strings.Contains(string(data), `"ecmURL":"https://ecm.example.test/manage"`) {
		t.Fatalf("expected ECM URL in private file fallback: %s", data)
	}
	if server.store.HasAdminSettings() {
		t.Fatal("expected failed host persistence not to update the in-memory settings")
	}
}

func TestHTTPRoutesServerAdminSettingsRouteUsesDurableFileWithoutRuntimeHost(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "category-settings.json")
	server := NewHTTPRoutesServerWithSyncerAndAdminSettingsFile(cache.NewStore(), nil, nil, path)
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method:  http.MethodPost,
		Path:    "/dispatcharr/api/admin-settings",
		Headers: map[string]string{"x-silo-user-role": "admin"},
		Body:    []byte(`{"mode":"delimiter","delimiter":"pipe","ecmURL":"https://ecm.example.test/manage"}`),
	})
	if err != nil {
		t.Fatalf("admin settings route: %v", err)
	}
	if response.GetStatusCode() != http.StatusOK {
		t.Fatalf("expected durable local save without a runtime host, got %d: %s", response.GetStatusCode(), response.GetBody())
	}
	if !server.store.HasAdminSettings() {
		t.Fatal("expected durable local save to update in-memory settings")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read durable settings file: %v", err)
	}
	if !strings.Contains(string(data), `"ecmURL":"https://ecm.example.test/manage"`) {
		t.Fatalf("expected ECM URL in durable settings file: %s", data)
	}
}

func TestHTTPRoutesServerAdminSettingsRoutePersistsPayloadToFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "category-settings.json")
	server := NewHTTPRoutesServerWithSyncerAndAdminSettingsFile(cache.NewStore(), nil, nil, path)
	server.adminPersister = func(context.Context, map[string]any) error {
		return nil
	}
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method:  "POST",
		Path:    "/dispatcharr/api/admin-settings",
		Headers: map[string]string{"x-silo-user-role": "admin"},
		Body:    []byte(`{"mode":"admin_delimiter","delimiter":"dash","ecmEnabled":false,"ecmURL":" https://ecm.example.test/manage ","categoryAliases":[{"sourcePath":"International | Argentina | Sports","aliasPath":"Sports | Argentina"}],"groupAliases":[{"from":"International | Argentina | Sports"}]}`),
	})
	if err != nil {
		t.Fatalf("admin settings route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", response.GetStatusCode())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read admin settings file: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat admin settings file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected owner-only admin settings file, got %o", info.Mode().Perm())
	}
	var saved map[string]any
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatalf("decode admin settings file: %v", err)
	}
	if saved["mode"] != "delimiter" || saved["delimiter"] != "dash" {
		t.Fatalf("expected normalized admin settings file, got %+v", saved)
	}
	if saved["ecmEnabled"] != true || saved["ecmURL"] != "https://ecm.example.test/manage" {
		t.Fatalf("expected normalized ECM settings file, got %+v", saved)
	}
	if aliases, ok := saved["categoryAliases"].([]any); !ok || len(aliases) != 1 {
		t.Fatalf("expected normalized category aliases in settings file, got %+v", saved["categoryAliases"])
	}
	if _, ok := saved["groupAliases"]; ok {
		t.Fatalf("expected stale remapping keys to be stripped: %+v", saved)
	}

	nextServer := NewHTTPRoutesServerWithSyncerAndAdminSettingsFile(cache.NewStore(), nil, nil, path)
	response, err = nextServer.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method:  "GET",
		Path:    "/dispatcharr/api/admin-settings",
		Headers: map[string]string{"x-silo-user-role": "admin"},
	})
	if err != nil {
		t.Fatalf("admin settings route: %v", err)
	}
	var loaded map[string]any
	if err := json.Unmarshal(response.GetBody(), &loaded); err != nil {
		t.Fatalf("decode loaded admin settings: %v", err)
	}
	if loaded["mode"] != "delimiter" || loaded["delimiter"] != "dash" {
		t.Fatalf("expected admin settings to load from file: %+v", loaded)
	}
	if loaded["ecmEnabled"] != true || loaded["ecmURL"] != "https://ecm.example.test/manage" {
		t.Fatalf("expected ECM settings to load from file: %+v", loaded)
	}
	if aliases, ok := loaded["categoryAliases"].([]any); !ok || len(aliases) != 1 {
		t.Fatalf("expected category aliases to load from file: %+v", loaded["categoryAliases"])
	}
}

func TestHTTPRoutesServerAdminSettingsRouteReadsConfiguredPayload(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServerWithSettings(cache.NewStore(), func() config.Settings {
		return config.Settings{AdminSettings: json.RawMessage(`{"mode":"delimiter","delimiter":"pipe"}`)}
	})
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method:  "GET",
		Path:    "/dispatcharr/api/admin-settings",
		Headers: map[string]string{"x-silo-user-role": "admin"},
	})
	if err != nil {
		t.Fatalf("admin settings route: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal admin settings: %v", err)
	}
	if payload["mode"] != "delimiter" || payload["delimiter"] != "pipe" {
		t.Fatalf("expected configured admin settings: %+v", payload)
	}
}

func TestHTTPRoutesServerAdminSettingsRouteAllowsUserRead(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServerWithSettings(cache.NewStore(), func() config.Settings {
		return config.Settings{AdminSettings: json.RawMessage(`{"mode":"delimiter","delimiter":"pipe"}`)}
	})
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: "GET",
		Path:   "/dispatcharr/api/admin-settings",
	})
	if err != nil {
		t.Fatalf("admin settings route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200 for user admin settings read, got %d", response.GetStatusCode())
	}
	var payload map[string]any
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal admin settings: %v", err)
	}
	if payload["mode"] != "delimiter" || payload["delimiter"] != "pipe" {
		t.Fatalf("expected configured admin settings: %+v", payload)
	}
}

func TestHTTPRoutesServerAdminSettingsRouteRequiresSiloAdminRoleForPost(t *testing.T) {
	t.Parallel()

	response, err := NewHTTPRoutesServer(cache.NewStore()).Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: http.MethodPost,
		Path:   "/dispatcharr/api/admin-settings",
		Body:   []byte(`{"mode":"delimiter","delimiter":"pipe"}`),
	})
	if err != nil {
		t.Fatalf("admin settings route: %v", err)
	}
	if response.GetStatusCode() != 403 {
		t.Fatalf("expected 403 without Silo admin role, got %d", response.GetStatusCode())
	}
}

func TestHTTPRoutesServerAdminSettingsPublicReadHidesManagerURL(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServer(cache.NewStore())
	server.store.SetAdminSettings(json.RawMessage(`{"mode":"delimiter","delimiter":"pipe","ecmEnabled":true,"ecmURL":"https://manager.example/private"}`))
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodGet, Path: "/dispatcharr/api/admin-settings"})
	if err != nil {
		t.Fatalf("admin settings route: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal public admin settings: %v", err)
	}
	if payload["ecmURL"] != "" || payload["ecmEnabled"] != false {
		t.Fatalf("public admin settings exposed manager configuration: %+v", payload)
	}
}

func TestHTTPRoutesServerAdminSettingsRouteRejectsLegacyQueryTokenForWrite(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServer(cache.NewStore())
	query, _ := structpb.NewStruct(map[string]any{"admin_token": "legacy-token"})
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: http.MethodPost,
		Path:   "/dispatcharr/api/admin-settings",
		Query:  query,
		Body:   []byte(`{"mode":"delimiter","delimiter":"pipe"}`),
	})
	if err != nil {
		t.Fatalf("admin settings route: %v", err)
	}
	if response.GetStatusCode() != http.StatusForbidden {
		t.Fatalf("expected query token to be rejected, got %d", response.GetStatusCode())
	}
}

func TestHTTPRoutesServerWatchLifecycleUpdatesSessionState(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServer(cache.NewStore())
	startResponse, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: "POST",
		Path:   "/dispatcharr/api/watch/start",
		Body:   []byte(`{"itemKind":"channel","itemId":"xtream:1","itemName":"News HD"}`),
	})
	if err != nil {
		t.Fatalf("watch start route: %v", err)
	}
	if startResponse.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", startResponse.GetStatusCode())
	}
	var startPayload struct {
		Session cache.WatchSession `json:"session"`
	}
	if err := json.Unmarshal(startResponse.GetBody(), &startPayload); err != nil {
		t.Fatalf("unmarshal watch start payload: %v", err)
	}
	if startPayload.Session.ID == "" || startPayload.Session.ItemID != "xtream:1" {
		t.Fatalf("unexpected watch session: %+v", startPayload.Session)
	}

	heartbeatResponse, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: "POST",
		Path:   "/dispatcharr/api/watch/heartbeat",
		Body:   []byte(`{"sessionId":"` + startPayload.Session.ID + `"}`),
	})
	if err != nil {
		t.Fatalf("watch heartbeat route: %v", err)
	}
	if heartbeatResponse.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", heartbeatResponse.GetStatusCode())
	}

	stopResponse, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: "POST",
		Path:   "/dispatcharr/api/watch/stop",
		Body:   []byte(`{"sessionId":"` + startPayload.Session.ID + `","reason":"test"}`),
	})
	if err != nil {
		t.Fatalf("watch stop route: %v", err)
	}
	if stopResponse.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", stopResponse.GetStatusCode())
	}
}

func TestHTTPRoutesServerStreamM3URoute(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		Catalog: model.CatalogState{
			Source: model.LiveTVSource(model.SourceModeM3UXMLTV),
			Channels: []model.Channel{
				{ID: "m3u:news.hd", Name: "News HD", StreamURL: "https://dispatcharr.example.com/live/news.m3u8"},
			},
		},
	})
	server := NewHTTPRoutesServer(store)
	query, _ := structpb.NewStruct(map[string]any{"channel_id": "m3u:news.hd"})

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/stream", Query: query})
	if err != nil {
		t.Fatalf("stream route: %v", err)
	}
	if response.GetStatusCode() != 302 {
		t.Fatalf("expected 302, got %d", response.GetStatusCode())
	}
	if response.GetHeaders()["location"] != "https://dispatcharr.example.com/live/news.m3u8" {
		t.Fatalf("unexpected location header: %q", response.GetHeaders()["location"])
	}
}

func TestHTTPRoutesServerStreamResolveReturnsPublicURLAndHidesSecrets(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		Catalog: model.CatalogState{
			Source: model.LiveTVSource(model.SourceModeDirectLogin),
			Channels: []model.Channel{
				{ID: "direct:1", Name: "News HD", StreamURL: "https://dispatcharr.example.com/proxy/ts/stream/abc"},
				{ID: "direct:2", Name: "Secret", StreamURL: "https://dispatcharr.example.com/live/demo/secret/2.ts"},
			},
		},
	})
	server := NewHTTPRoutesServer(store)
	resolve := func(channelID string) string {
		t.Helper()
		query, _ := structpb.NewStruct(map[string]any{"channel_id": channelID, "resolve": "json"})
		response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/stream", Query: query})
		if err != nil || response.GetStatusCode() != http.StatusOK {
			t.Fatalf("resolve %s: status %d err %v", channelID, response.GetStatusCode(), err)
		}
		var payload struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
			t.Fatalf("decode resolve payload: %v", err)
		}
		return payload.URL
	}
	if got := resolve("direct:1"); got != "https://dispatcharr.example.com/proxy/ts/stream/abc" {
		t.Fatalf("public stream must resolve to the provider URL, got %q", got)
	}
	if got := resolve("direct:2"); got != "" {
		t.Fatalf("credential-bearing stream must stay behind the proxy, got %q", got)
	}
}

func TestHTTPRoutesServerStreamXtreamRoute(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/seg.ts") {
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = w.Write([]byte("TSSEG"))
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:1,\n" + "http://" + r.Host + "/live/demo/secret/seg.ts\n"))
	}))
	t.Cleanup(upstream.Close)

	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		Catalog: model.CatalogState{
			Source: model.LiveTVSource(model.SourceModeXtream),
			Channels: []model.Channel{
				{ID: "xtream:1001", Name: "News HD"},
			},
		},
	})
	server := NewHTTPRoutesServerWithSettings(store, func() config.Settings {
		return config.Settings{
			SourceMode:      config.SourceModeXtream,
			XtreamBaseURL:   upstream.URL,
			XtreamUsername:  "demo",
			XtreamPassword:  "secret",
			ChannelRefreshH: config.DefaultChannelRefreshHours,
			EPGRefreshH:     config.DefaultEPGRefreshHours,
		}
	})
	query, _ := structpb.NewStruct(map[string]any{"channel_id": "xtream:1001"})

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/stream", Query: query})
	if err != nil {
		t.Fatalf("stream route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200 proxied playlist, got %d", response.GetStatusCode())
	}
	location := response.GetHeaders()["location"]
	body := string(response.GetBody())
	if strings.Contains(location, "secret") || strings.Contains(body, "secret") {
		t.Fatalf("Xtream credentials leaked: location=%q body=%q", location, body)
	}
	if !strings.Contains(body, "#EXTM3U") || !strings.Contains(body, "/dispatcharr/stream/asset?ticket=") {
		t.Fatalf("expected rewritten HLS playlist, got %q", body)
	}

	ticket := strings.TrimSpace(body[strings.LastIndex(body, "ticket=")+len("ticket="):])
	ticket = strings.TrimSpace(strings.Split(ticket, "\n")[0])
	assetQuery, _ := structpb.NewStruct(map[string]any{"ticket": ticket})
	asset, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/stream/asset", Query: assetQuery})
	if err != nil {
		t.Fatalf("stream asset route: %v", err)
	}
	if asset.GetStatusCode() != 200 || string(asset.GetBody()) != "TSSEG" {
		t.Fatalf("expected proxied segment, got %d %q", asset.GetStatusCode(), asset.GetBody())
	}
	if strings.Contains(string(asset.GetBody()), "secret") || strings.Contains(asset.GetHeaders()["location"], "secret") {
		t.Fatal("segment proxy leaked credentials")
	}
}

func TestHTTPRoutesServerStreamPreservesBrowserPlaybackQuery(t *testing.T) {
	t.Parallel()

	var gotProfile string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotProfile = r.URL.Query().Get("output_profile")
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte("#EXTM3U\n"))
	}))
	t.Cleanup(upstream.Close)

	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		Catalog: model.CatalogState{
			Source: model.LiveTVSource(model.SourceModeXtream),
			Channels: []model.Channel{
				{ID: "xtream:1001", Name: "News HD"},
			},
		},
	})
	server := NewHTTPRoutesServerWithSettings(store, func() config.Settings {
		return config.Settings{
			SourceMode:      config.SourceModeXtream,
			XtreamBaseURL:   upstream.URL,
			XtreamUsername:  "demo",
			XtreamPassword:  "secret",
			ChannelRefreshH: config.DefaultChannelRefreshHours,
			EPGRefreshH:     config.DefaultEPGRefreshHours,
		}
	})
	query, _ := structpb.NewStruct(map[string]any{
		"channel_id":     "xtream:1001",
		"output_profile": "2",
	})

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/stream", Query: query})
	if err != nil {
		t.Fatalf("stream route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200 proxied playlist, got %d", response.GetStatusCode())
	}
	if gotProfile != "2" {
		t.Fatalf("expected output_profile=2 on upstream fetch, got %q", gotProfile)
	}
	if strings.Contains(string(response.GetBody()), "secret") || strings.Contains(response.GetHeaders()["location"], "secret") {
		t.Fatal("playback query proxy leaked credentials")
	}
}

func TestHTTPRoutesServerVODStreamXtreamRoute(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write([]byte("MP4DATA"))
	}))
	t.Cleanup(upstream.Close)

	store := cache.NewStore()
	store.Replace(cache.Snapshot{
		Catalog: model.CatalogState{
			Source: model.LiveTVSource(model.SourceModeXtream),
			Content: model.ContentState{
				VODItems: []model.VODItem{{ID: "vod:2001", Name: "Movie", Container: "mp4"}},
			},
		},
	})
	server := NewHTTPRoutesServerWithSettings(store, func() config.Settings {
		return config.Settings{
			SourceMode:      config.SourceModeXtream,
			XtreamBaseURL:   upstream.URL,
			XtreamUsername:  "demo",
			XtreamPassword:  "secret",
			ChannelRefreshH: config.DefaultChannelRefreshHours,
			EPGRefreshH:     config.DefaultEPGRefreshHours,
		}
	})
	query, _ := structpb.NewStruct(map[string]any{"item_id": "vod:2001"})

	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/vod/stream", Query: query})
	if err != nil {
		t.Fatalf("vod stream route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200 proxied vod, got %d", response.GetStatusCode())
	}
	if string(response.GetBody()) != "MP4DATA" {
		t.Fatalf("expected proxied vod body, got %q", response.GetBody())
	}
	if strings.Contains(string(response.GetBody()), "secret") || strings.Contains(response.GetHeaders()["location"], "secret") {
		t.Fatal("VOD stream leaked credentials")
	}
}

func TestHTTPRoutesServerPlayerRoute(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServer(cache.NewStore())
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/player"})
	if err != nil {
		t.Fatalf("player route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", response.GetStatusCode())
	}
	if !strings.Contains(string(response.GetBody()), `aria-label="Live TV (Dispatcharr) sections"`) {
		t.Fatalf("expected app shell html body")
	}
	if !strings.Contains(string(response.GetBody()), `href="/" aria-label="Back to Silo"`) {
		t.Fatalf("expected back to Silo link")
	}
	body := string(response.GetBody())
	if strings.Contains(body, "cdn.jsdelivr.net") {
		t.Fatalf("expected player libraries to be served locally")
	}
	if strings.Contains(body, "__ASSET_PREFIX__") || strings.Contains(body, "__PLAYER_LIBRARIES__") {
		t.Fatalf("expected asset placeholders to be resolved")
	}
	if !strings.Contains(body, `src="assets/app.js?v=`) || !strings.Contains(body, `src="assets/guide.js?v=`) || !strings.Contains(body, `src="assets/player.js?v=`) || !strings.Contains(body, `href="assets/app.css?v=`) || strings.Contains(body, "mpegts.js") {
		t.Fatalf("expected external application assets and on-demand player libraries")
	}
	if !strings.Contains(playerAppJavaScript(), "output_profile=2") {
		t.Fatalf("expected browser playback to request AAC Xtream profile")
	}
}

func TestHTTPRoutesServerSportsRouteUsesSubpathAssets(t *testing.T) {
	t.Parallel()

	response, err := NewHTTPRoutesServer(cache.NewStore()).Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/sports"})
	if err != nil {
		t.Fatalf("sports route: %v", err)
	}
	body := string(response.GetBody())
	if strings.Contains(body, `src="dispatcharr/assets/`) || strings.Contains(body, `href="dispatcharr/assets/`) {
		t.Fatalf("sports subpath must not prefix assets with dispatcharr/, got %s", body)
	}
	for _, want := range []string{
		`src="assets/app.js?v=`,
		`src="assets/sports_replays.js?v=`,
		`href="assets/app.css?v=`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected sports shell asset %q", want)
		}
	}

	page, err := url.Parse("https://silo.example/api/v2/plugin-content/plugins/14/dispatcharr/sports")
	if err != nil {
		t.Fatalf("parse sports url: %v", err)
	}
	asset, err := url.Parse("assets/app.js")
	if err != nil {
		t.Fatalf("parse asset url: %v", err)
	}
	if got := page.ResolveReference(asset).String(); got != "https://silo.example/api/v2/plugin-content/plugins/14/dispatcharr/assets/app.js" {
		t.Fatalf("sports asset resolution = %q", got)
	}
	script := playerAppJavaScript()
	if strings.Contains(script, `path.endsWith("/dispatcharr") || isSportsPath`) {
		t.Fatal("sports path must use sibling assets/, not dispatcharr/assets")
	}
}

func TestHTTPRoutesServerSportsRouteUsesSportsShellWhenSeparated(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.SetAdminSettings(json.RawMessage(`{"separateSportsApp":true,"sportsEnabled":true}`))
	server := NewHTTPRoutesServer(store)
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/sports"})
	if err != nil {
		t.Fatalf("sports route: %v", err)
	}
	if response.GetStatusCode() != 200 {
		t.Fatalf("expected 200, got %d", response.GetStatusCode())
	}
	body := string(response.GetBody())
	for _, want := range []string{
		`<title>Sports</title>`,
		`<h1>Sports</h1>`,
		`class="shell is-sports-app"`,
		`src="assets/app.js?v=`,
		`href="assets/app.css?v=`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected sports shell marker %q", want)
		}
	}
}

func TestHTTPRoutesServerSportsRouteUsesSportsShellWhenSportsEnabledOmitted(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.SetAdminSettings(json.RawMessage(`{"separateSportsApp":true}`))
	server := NewHTTPRoutesServer(store)
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/sports"})
	if err != nil {
		t.Fatalf("sports route: %v", err)
	}
	body := string(response.GetBody())
	if !strings.Contains(body, `<title>Sports</title>`) || !strings.Contains(body, `class="shell is-sports-app"`) {
		t.Fatalf("omitted sportsEnabled must default on so the Sports app shell still renders: %s", body)
	}
}

func TestHTTPRoutesServerSportsRouteUsesSportsShellWhenCombined(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.SetAdminSettings(json.RawMessage(`{"appDisplayName":"attmonk TV","separateSportsApp":false}`))
	server := NewHTTPRoutesServer(store)
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/sports"})
	if err != nil {
		t.Fatalf("sports route: %v", err)
	}
	body := string(response.GetBody())
	for _, want := range []string{
		`<title>Sports</title>`,
		`<h1>Sports</h1>`,
		`class="shell is-sports-app"`,
		`src="assets/app.js?v=`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("Sports Silo URL must use the Sports shell even when Live TV still shows Sports: missing %q", want)
		}
	}
}

func TestHTTPRoutesServerRendersStableNavTabs(t *testing.T) {
	t.Parallel()

	render := func(settings, path string) string {
		store := cache.NewStore()
		store.SetAdminSettings(json.RawMessage(settings))
		response, err := NewHTTPRoutesServer(store).Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: path})
		if err != nil {
			t.Fatalf("render %s: %v", path, err)
		}
		return string(response.GetBody())
	}
	body := render(`{"sideMenuMode":"channels"}`, "/dispatcharr")
	for _, want := range []string{`data-view="channels"><svg`, `<span>Channels</span>`, `data-view="sports"><svg`, `data-view="recordings" hidden>`} {
		if !strings.Contains(body, want) {
			t.Fatalf("Live TV shell must render final nav state, missing %q", want)
		}
	}
	if strings.Contains(body, "_HIDDEN__") || strings.Contains(body, "__BROWSE_") {
		t.Fatal("nav placeholders must be replaced")
	}
	body = render(`{"separateSportsApp":true}`, "/dispatcharr")
	if !strings.Contains(body, `<span>Guide</span>`) || !strings.Contains(body, `data-view="sports" hidden>`) {
		t.Fatal("separate Sports app must hide Sports from the Live TV header on first paint")
	}
	body = render(`{"separateSportsApp":true}`, "/dispatcharr/sports")
	if !strings.Contains(body, `data-view="sports"><svg`) || !strings.Contains(body, `data-view="mytv" hidden>`) {
		t.Fatal("Sports app must show Sports and hide Live TV tabs on first paint")
	}
}

func TestHTTPRoutesServerSportsRouteUsesLiveTVWhenSportsDisabled(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.SetAdminSettings(json.RawMessage(`{"appDisplayName":"attmonk TV","sportsEnabled":false}`))
	server := NewHTTPRoutesServer(store)
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr/sports"})
	if err != nil {
		t.Fatalf("sports route: %v", err)
	}
	body := string(response.GetBody())
	if strings.Contains(body, `class="shell is-sports-app"`) || strings.Contains(body, `<title>Sports</title>`) {
		t.Fatal("disabled Sports must not render the Sports shell")
	}
	if !strings.Contains(body, `<title>attmonk TV</title>`) {
		t.Fatalf("expected Live TV shell when Sports is disabled: %s", body)
	}
}

func TestHTTPRoutesServerAppRouteUsesConfiguredDisplayName(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.SetAdminSettings(json.RawMessage(`{"appDisplayName":"attmonk & TV"}`))
	server := NewHTTPRoutesServer(store)
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/dispatcharr"})
	if err != nil {
		t.Fatalf("app route: %v", err)
	}
	body := string(response.GetBody())
	for _, want := range []string{
		`<title>attmonk &amp; TV</title>`,
		`<h1>attmonk &amp; TV</h1>`,
		`aria-label="attmonk &amp; TV sections"`,
		`aria-label="Search attmonk &amp; TV"`,
		`Loading attmonk &amp; TV...`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected configured app name marker %q in app shell", want)
		}
	}
}

func TestPlayerAppApprovedUXPassContracts(t *testing.T) {
	// Keep these assertions at the embedded-asset boundary: they protect the
	// user-facing behavior without making formatting an API.
	t.Parallel()

	script := playerAppJavaScript()
	styles := playerStylesCSS()
	compactStyles := strings.NewReplacer(" ", "", "\n", "", "\t", "", "\r", "").Replace(styles)
	requireScript := func(want string) {
		t.Helper()
		if !strings.Contains(script, want) {
			t.Fatalf("expected approved UX script contract %q", want)
		}
	}
	requireStyle := func(want string) {
		t.Helper()
		if !strings.Contains(styles, want) {
			t.Fatalf("expected approved UX style contract %q", want)
		}
	}
	functionBody := func(name string) string {
		t.Helper()
		start := strings.Index(script, "function "+name+"(")
		if start < 0 {
			t.Fatalf("expected %s function", name)
		}
		end := strings.Index(script[start:], "\nfunction ")
		if end < 0 {
			return script[start:]
		}
		return script[start : start+end]
	}
	// The guide should render only a bounded, overscanned channel window.
	requireScript(`class="guide-window-spacer"`)
	requireScript(`class="guide-window"`)
	requireScript(`overscan`)
	if strings.Contains(script, "function appendGuideRows(") || strings.Contains(script, "function isNearGuideEnd(") {
		t.Fatal("guide must not retain recursive append-at-end rendering")
	}

	// Details are the first action, including when upstream guide data is absent.
	openDetails := functionBody("openProgramDetails")
	if !strings.Contains(openDetails, "programIsGuidePlaceholder(program)") || !strings.Contains(openDetails, "state.programDetails") {
		t.Fatal("guide placeholders must open program details fallback state")
	}
	if strings.Contains(openDetails, "playChannel(channel)") {
		t.Fatal("opening program details must not directly play a fallback channel")
	}
	requireScript(`Program details unavailable`)
	recentCards := functionBody("rowCards") + functionBody("channelCardHTML") + functionBody("channelProgramLine")
	if !strings.Contains(recentCards, "currentProgram(channel)") || !strings.Contains(recentCards, `channelCardHTML(channel, "recent-channel-card")`) || strings.Contains(recentCards, "channel.categoryName") {
		t.Fatal("recently watched cards must show current programming instead of internal channel groups")
	}
	virtualFolder := functionBody("renderLivePage")
	for _, want := range []string{`Filter Guide`, `virtual-folder-workspace is-guide`, `virtual-folder-guide`} {
		if !strings.Contains(virtualFolder, want) {
			t.Fatalf("virtual folder guide must include %q", want)
		}
	}
	if !strings.Contains(virtualFolder, `const browseOnly = !useGroupSelector && children.length > 0;`) || !strings.Contains(virtualFolder, `if (browseOnly) {`) {
		t.Fatal("virtual parent folders must return before guide rendering")
	}
	favorites := functionBody("favoritesPage")
	for _, want := range []string{`class=\"favorites-page\"`, `class=\"favorites-empty\"`, `class=\"favorites-grid\"`, `data-favorites-action=\"guide\"`, `data-favorite-remove=`, `aria-label=\"Move `} {
		if !strings.Contains(script, want) {
			t.Fatalf("favorites workspace must include %q", want)
		}
	}
	if !strings.Contains(favorites, `Filter favorite channels`) {
		t.Fatal("favorites workspace must expose an accessible full-page filter")
	}
	for _, removed := range []string{`My Live TV`, `Your saved channels, ready to watch.`} {
		if strings.Contains(favorites, removed) {
			t.Fatalf("favorites workspace must not include removed heading copy %q", removed)
		}
	}

	// The VM integration test exercises details-first clicks, guide windowing,
	// and exact player return state. These checks keep their public hooks stable.
	requireScript(`playerReturnContext`)
	requireScript(`view: state.view`)
	requireScript(`scrollY: window.scrollY`)
	requireScript(`window.scrollTo(0, context.scrollY || 0)`)
	recoveryPanel := functionBody("recoveryPanelHTML")
	if strings.Contains(recoveryPanel, `class="recovery-panel" role="status"`) || !strings.Contains(recoveryPanel, `<span role="status" aria-live="polite">`) {
		t.Fatal("recovery controls must sit outside the live status region")
	}

	for _, want := range []string{
		`class="organization-preview"`,
		`Profile`,
		`Group`,
		`data-on-later-filter-group=`,
		`[data-onlater-time]`,
		`onLaterTime`,
		`class="on-later-filter-group`,
		`class="event-card no-art`,
		`class="event-card-visual`,
		`class="event-card-head`,
		`class="event-card-category`,
		`class=\"event-card-title`,
		`function onLaterShelves(programs, time, type)`,
		`class=\"on-later-shelf-rail`,
		`function broadcastEventShelves(events)`,
		`class=\"event-shelf-rail`,
		`safeSportsMediaURL(program && program.imageUrl)`,
		`class="recovery-panel`,
		`>Retry<`,
		`>Reload<`,
		`setAttribute("aria-current", "page")`,
	} {
		requireScript(want)
	}

	sportsCard := functionBody("renderSportsEventCard")
	if strings.Count(sportsCard, "event.leagueName") > 1 {
		t.Fatal("sports card must not render the league label more than once")
	}
	if strings.Contains(sportsCard, "sports-card-head") {
		t.Fatal("sports card must keep its game status in the central scoreboard, not duplicate it in a header")
	}
	sportsBrowse := functionBody("renderSportsBrowse")
	for _, want := range []string{`sportsFeaturedEvent`, `renderSportsFeature`, `sportsTopMatchups`, `renderSportsTopMatchups`, `renderSportsLeagueShelf`, `sports-event-grid`} {
		if !strings.Contains(sportsBrowse, want) {
			t.Fatalf("sports browse must include %q", want)
		}
	}
	sportsEffectiveRanking := functionBody("sportsEffectiveRanking")
	for _, want := range []string{`event.ranking`, `sportsEventIsFollowed`, `favorite`, `Math.tanh`, `ranking.knee`, `signals`} {
		if !strings.Contains(sportsEffectiveRanking, want) {
			t.Fatalf("sports ranking must remain explainable and favorite-aware via %q", want)
		}
	}
	sportsTopMatchups := functionBody("sportsTopMatchups")
	for _, want := range []string{`sportsEffectiveRanking`, `compareSportsEventsForTab`, `score >= 4`, `slice(0, 6)`} {
		if !strings.Contains(sportsTopMatchups, want) {
			t.Fatalf("top matchups must use bounded deterministic ranking via %q", want)
		}
	}
	sportsFeature := functionBody("renderSportsFeature")
	for _, want := range []string{`sportsEventIsOnNow`, `onNow && channels[0]`, `Watch live`, `Watch now`, `sports-feature-fallback`, `renderSportsMatchupThumbnail`, `art ? renderSportsFeatureScore(event) : ""`} {
		if !strings.Contains(sportsFeature, want) {
			t.Fatalf("sports hero current-broadcast behavior must include %q", want)
		}
	}
	sportsLeagueMark := functionBody("renderSportsLeagueMark")
	for _, want := range []string{`sportsPreferredLogo`, `league.logoUrl`, `sportsLeagueFallbackMark`} {
		if !strings.Contains(sportsLeagueMark, want) {
			t.Fatalf("sports league cards must render normalized identity field %q", want)
		}
	}
	sportsMatchupThumbnail := functionBody("renderSportsMatchupThumbnail")
	for _, want := range []string{`sportsEventIsRace`, `renderSportsRaceThumbnail`, `sportsEventIsProgram`, `renderSportsProgramThumbnail`, `primaryColor`, `leagueLogoUrl`, `renderSportsTeamLogo`, `sportsTeamName`, `sports-matchup-thumb`, `sportsEventHasScores`} {
		if !strings.Contains(sportsMatchupThumbnail, want) {
			t.Fatalf("sports matchup thumbnail must include %q", want)
		}
	}
	sportsProgramThumbnail := functionBody("renderSportsProgramThumbnail")
	for _, want := range []string{`sportsEventTitle`, `event.leagueName`, `event.leagueLogoUrl`} {
		if !strings.Contains(sportsProgramThumbnail, want) {
			t.Fatalf("metadata-classified sports programs must include %q without a false versus matchup", want)
		}
	}
	sportsDetailScore := functionBody("renderSportsDetailScore")
	for _, want := range []string{`sportsEventIsProgram`, `sports-detail-program`, `sportsStatusLabel`} {
		if !strings.Contains(sportsDetailScore, want) {
			t.Fatalf("metadata-classified sports program details must include %q without fabricated teams", want)
		}
	}
	sportsRaceThumbnail := functionBody("renderSportsRaceThumbnail")
	if strings.Contains(sportsRaceThumbnail, `Electric racing`) {
		t.Fatal("shared race thumbnails must not label every motorsport event as electric racing")
	}
	for _, want := range []string{`event.leagueName`, `sportsLeagueFallbackMark`, `sports-race-copy`, `sports-race-location`, `>Race<`} {
		if !strings.Contains(sportsRaceThumbnail, want) {
			t.Fatalf("shared race thumbnails must include %q", want)
		}
	}
	sportsEventTile := functionBody("renderSportsEventTile")
	for _, want := range []string{`sportsEventArtwork`, `renderSportsArtworkThumbnail`, `renderSportsMatchupThumbnail`, `has-art`, `no-art`} {
		if !strings.Contains(sportsEventTile, want) {
			t.Fatalf("sports event tiles must select real artwork with an honest fallback via %q", want)
		}
	}
	sportsArtworkThumbnail := functionBody("renderSportsArtworkThumbnail")
	for _, want := range []string{`sports-artwork-thumb-bg`, `sports-artwork-status`, `renderSportsArtworkMatchup`, `renderSportsArtworkRace`, `renderSportsArtworkProgram`, `sportsEventTitle`} {
		if !strings.Contains(sportsArtworkThumbnail, want) {
			t.Fatalf("art-backed sports thumbnail must include %q", want)
		}
	}
	sportsArtworkMatchup := functionBody("renderSportsArtworkMatchup")
	if !strings.Contains(sportsArtworkMatchup, `sportsTeamName`) {
		t.Fatal("art-backed sports matchups must label logos with full team names")
	}
	sportsTileAvailability := functionBody("renderSportsTileAvailability")
	for _, want := range []string{`data-sports-expand-event`, `aria-expanded`, `aria-controls`, `sports-event-channel-reveal`, `renderSportsChannelChip`, `inert`} {
		if !strings.Contains(sportsTileAvailability, want) {
			t.Fatalf("sports tile channel disclosure must include %q", want)
		}
	}
	for _, want := range []string{`channels.length === 1`, `data-channel=`, `sportsEventChannelsExpanded`} {
		if !strings.Contains(sportsTileAvailability, want) {
			t.Fatalf("single-channel sports coverage must link directly while multi-channel coverage discloses via %q", want)
		}
	}
	sportsChannelsExpanded := functionBody("sportsEventChannelsExpanded")
	for _, want := range []string{`availableChannels.length > 1`, `state.sportsExpandedEvents[event.id]`} {
		if !strings.Contains(sportsChannelsExpanded, want) {
			t.Fatalf("sports channel disclosure state must stay centralized via %q", want)
		}
	}
	toggleSportsChannels := functionBody("toggleSportsEventChannels")
	for _, want := range []string{`classList.toggle`, `tile.classList.toggle("channels-expanded"`, `aria-hidden`, `removeAttribute("inert")`, `setAttribute("inert"`} {
		if !strings.Contains(toggleSportsChannels, want) {
			t.Fatalf("sports tile channel disclosure interaction must include %q", want)
		}
	}
	for _, removed := range []string{`gameThumbsTeamLogoURL`, `gameThumbsLeagueSlug`} {
		if strings.Contains(script, removed) {
			t.Fatalf("sports identity fallback %q must remain server-side", removed)
		}
	}
	sportsTeamLogo := functionBody("renderSportsTeamLogo")
	for _, want := range []string{`sportsPreferredLogo`, `data-img-error=\"sports-media\"`} {
		if !strings.Contains(sportsTeamLogo, want) {
			t.Fatalf("sports team logos must avoid retrying failed media via %q", want)
		}
	}
	markSportsMediaFailed := functionBody("markSportsMediaFailed")
	for _, want := range []string{`state.sportsFailedMedia`, `nextElementSibling.hidden = false`} {
		if !strings.Contains(markSportsMediaFailed, want) {
			t.Fatalf("failed sports media must switch to a stable fallback via %q", want)
		}
	}
	safeSportsTeamColor := functionBody("safeSportsTeamColor")
	if !strings.Contains(safeSportsTeamColor, `^#[0-9a-f]{6}$`) {
		t.Fatal("sports matchup colors must accept only six-digit hex colors")
	}
	sportsEventIsLive := functionBody("sportsEventIsLive")
	for _, want := range []string{`event.completed`, `event.status`, `replay`, `highlights`, `airing`, `startUnix`, `3 * 3600`} {
		if !strings.Contains(sportsEventIsLive, want) {
			t.Fatalf("sports live-state guard must include %q", want)
		}
	}
	sportsStatusLabel := functionBody("sportsStatusLabel")
	for _, want := range []string{`event.status`, `airing`, `replay`, `highlights`, `event.statusText`} {
		if !strings.Contains(sportsStatusLabel, want) {
			t.Fatalf("sports broadcast-state label must include %q", want)
		}
	}
	sportsLeagueDetail := functionBody("renderSportsLeagueDetail")
	for _, want := range []string{`sportsLeagueTeams`, `league.teams`, `sports-team-rail`, `data-sports-back`} {
		if !strings.Contains(sportsLeagueDetail, want) {
			t.Fatalf("sports league detail must include %q", want)
		}
	}
	loadSportsLeagueTeams := functionBody("loadSportsLeagueTeams")
	for _, want := range []string{`/dispatcharr/api/sports/league-teams`, `league_id`, `state.sportsLeagueTeams`, `renderSportsPage`} {
		if !strings.Contains(loadSportsLeagueTeams, want) {
			t.Fatalf("sports league roster loading must include %q", want)
		}
	}
	sportsTeamShelfCard := functionBody("renderSportsTeamShelfCard")
	for _, want := range []string{`sports-team-shelf-mark`, `sports-team-shelf-copy`, `renderSportsTeamLogo`, `data-sports-favorite-team`} {
		if !strings.Contains(sportsTeamShelfCard, want) {
			t.Fatalf("sports team shelf cards must keep their mark, identity, and action in stable slots via %q", want)
		}
	}
	openSportsLeague := functionBody("openSportsLeague")
	if strings.Contains(openSportsLeague, `state.sportsTab`) {
		t.Fatal("opening a sports league must preserve the active sports filter")
	}
	sportsEventDetail := functionBody("renderSportsEventDetail")
	for _, want := range []string{`aria-label="Watch"`, `Event coverage`, `renderSportsBroadcastGroups`, `renderSportsCoverageCard`, `rankedSportsBroadcasts`, `renderSportsEventNavigation`, `data-sports-spoilers`, `data-sports-favorite-league`} {
		if !strings.Contains(sportsEventDetail, want) {
			t.Fatalf("sports event detail must include %q", want)
		}
	}
	rankedBroadcasts := functionBody("rankedSportsBroadcasts")
	for _, want := range []string{`sportsPreferredChannelMap`, `sportsPreferredNetworkMap`, `sportsBroadcastNetworkKey`, `sportsBroadcastTraits`, `sportsRank`, `sportsPreferred`, `sportsPreferredNetwork`} {
		if !strings.Contains(rankedBroadcasts, want) {
			t.Fatalf("sports broadcasts must rank stable preferences and feed traits via %q", want)
		}
	}
	broadcastCard := functionBody("renderSportsBroadcastCard")
	for _, want := range []string{`currentProgram`, `nextProgram`, `Preferred`, `data-sports-preferred-channel`, `data-channel`} {
		if !strings.Contains(broadcastCard, want) {
			t.Fatalf("sports broadcast cards must expose guide context and playback controls via %q", want)
		}
	}
	broadcastGroups := functionBody("renderSportsBroadcastGroups")
	for _, want := range []string{`sportsBroadcastGroup`, `sports-broadcast-group`, `renderSportsBroadcastCard`, `groupOrder`} {
		if !strings.Contains(broadcastGroups, want) {
			t.Fatalf("sports event feeds must be grouped by stable role via %q", want)
		}
	}
	sportsStatus := functionBody("sportsStatusLabel")
	for _, want := range []string{`event.period`, `event.clock`} {
		if !strings.Contains(sportsStatus, want) {
			t.Fatalf("sports status must render provider-backed clock context via %q", want)
		}
	}
	safeSportsMediaURL := functionBody("safeSportsMediaURL")
	if !strings.Contains(safeSportsMediaURL, `https?:\/\/|\/`) {
		t.Fatal("sports artwork must reject non-HTTP and non-root-relative media URLs")
	}
	for _, want := range []string{`data-sports-open-event`, `data-sports-open-league`, `data-sports-back`} {
		requireScript(want)
	}
	playerSportsActive := functionBody("sportsFirstPlayerActive")
	if !strings.Contains(playerSportsActive, "state.playerSportsMode") {
		t.Fatal("sports-first player must be scoped to a sports launch context")
	}
	playerPage := functionBody("renderPlayerPage")
	for _, want := range []string{`icon("arrow-left")`, `const topActions`, `const bottomActions`, `data-player-action=\"add-multiview\"`} {
		if !strings.Contains(playerPage, want) {
			t.Fatalf("UHF-inspired player hierarchy must include %q", want)
		}
	}
	playerMoreMenu := functionBody("renderPlayerMoreMenu")
	for _, want := range []string{`data-player-action=\"pip\"`, `data-player-action=\"fullscreen\"`, `data-player-action=\"sports\"`} {
		if !strings.Contains(playerMoreMenu, want) {
			t.Fatalf("player overflow must preserve advanced control %q", want)
		}
	}
	for _, want := range []string{`.playback-video { position: absolute; inset: 0; width: 100%; height: 100%; aspect-ratio: auto; object-fit: contain;`, `.player-bottom-actions { align-self: end; gap: 0.22rem;`} {
		requireStyle(want)
	}
	for _, want := range []string{`.player-sports-channel > span:first-child { width: 3.2rem; height: 2.25rem; display: grid; place-items: center; overflow: hidden; }`, `.player-sports-channel .logo { display: block; width: 100%; height: 100%; max-width: 100%; max-height: 100%; object-fit: contain; object-position: center; border-radius: 0; background: transparent; }`} {
		requireStyle(want)
	}
	for _, want := range []string{`.playback-shell.sports-open .playback-video { bottom: auto; height: calc(100% - var(--player-sports-drawer-height, 0px)); }`, `.playback-shell.sports-open .player-center-button { top: calc((100% - var(--player-sports-drawer-height, 0px)) / 2); }`} {
		requireStyle(want)
	}
	for _, want := range []string{`.playback-shell.sports-open .player-bottom { bottom: var(--player-sports-drawer-height, 0px); z-index: 5; }`, `.playback-shell.sports-open .playback-stage:hover .player-top, .playback-shell.sports-open .playback-stage:hover .player-bottom { opacity: 1; pointer-events: auto; transform: translateY(0); }`, `display: grid; grid-template-rows: auto minmax(0, 1fr); max-height: min(40dvh, 26rem);`, `.player-sports-body { min-height: 0; overflow-y: auto; overscroll-behavior: contain; scroll-padding-block: 0.65rem 0.85rem; scrollbar-gutter: stable; padding:`} {
		requireStyle(want)
	}
	playerSportsLayout := functionBody("syncPlayerSportsDrawerLayout")
	for _, want := range []string{`getBoundingClientRect().height`, `--player-sports-drawer-height`} {
		if !strings.Contains(playerSportsLayout, want) {
			t.Fatalf("open sports drawer must reserve measured player space via %q", want)
		}
	}
	if !strings.Contains(functionBody("stopPlayback"), `resetPlayerSportsDrawerLayout()`) {
		t.Fatal("leaving playback must disconnect the sports drawer layout observer")
	}
	playChannel := functionBody("playChannel")
	for _, want := range []string{`state.view === "sports"`, `state.playerSportsMode = useSportsPlayer`, `state.playerSportsOpen = useSportsPlayer`} {
		if !strings.Contains(playChannel, want) {
			t.Fatalf("sports player launch context must include %q", want)
		}
	}
	if !strings.Contains(playChannel, `? "" : channel.streamFormat`) {
		t.Fatal("live rewind must load the direct-stream player as a fallback for non-HLS channels")
	}
	browserStreamURL := functionBody("browserStreamURL")
	if !strings.Contains(browserStreamURL, `sourceMode() === "xtream"`) {
		t.Fatal("Xtream output profiles must not be applied to Dispatcharr Direct streams")
	}
	attachVideoSource := functionBody("attachVideoSource")
	for _, want := range []string{`isPluginStreamRoute(url)`, `resolvePlayableStreamURL(url)`, `attachment.cancelled`} {
		if !strings.Contains(attachVideoSource, want) {
			t.Fatalf("plugin stream routes must be resolved before loading, missing %q", want)
		}
	}
	startVideoSource := functionBody("startVideoSource")
	for _, want := range []string{`liveHLSOptions`, `Hls.ErrorTypes.NETWORK_ERROR`, `startLoad()`, `Hls.ErrorTypes.MEDIA_ERROR`, `recoverMediaError()`, `managedTimeShift`, `xhrSetup`, `coreMediaRequestHeaders`, `mpegts.Events.ERROR`} {
		if !strings.Contains(startVideoSource, want) {
			t.Fatalf("HLS playback resilience must include %q", want)
		}
	}
	coreMediaHeaders := functionBody("coreMediaRequestHeaders")
	for _, want := range []string{`window.location.origin`, `coreRequestOptions`, `Authorization`} {
		if !strings.Contains(coreMediaHeaders+functionBody("coreRequestOptions"), want) {
			t.Fatalf("media playback requests must preserve same-origin Silo auth marker %q", want)
		}
	}
	playbackFatalError := functionBody("handlePlaybackFatalError")
	for _, want := range []string{`401`, `403`, `503`, `Playback authorization expired`, `temporarily unavailable`} {
		if !strings.Contains(playbackFatalError, want) {
			t.Fatalf("player failures must expose actionable status %q", want)
		}
	}
	liveHLSOptions := functionBody("liveHLSOptions")
	for _, want := range []string{`liveSyncDuration`, `liveMaxLatencyDuration`, `maxBufferLength`, `backBufferLength`, `maxLiveSyncPlaybackRate`} {
		if !strings.Contains(liveHLSOptions, want) {
			t.Fatalf("HLS buffer options must include %q", want)
		}
	}
	renderSearchPage := functionBody("renderSearchPage")
	for _, want := range []string{`search-commandbar`, `search-input-shell`, `search-scope-row`, `search-query-clear`} {
		if !strings.Contains(renderSearchPage, want) {
			t.Fatalf("standardized search page must include %q", want)
		}
	}
	if !strings.Contains(script, `const SEARCH_MIN_QUERY_LENGTH = 2`) {
		t.Fatal("search must wait for a meaningful query before scanning the full lineup")
	}
	playerSports := functionBody("renderPlayerSportsDrawer")
	for _, want := range []string{`player-sports-drawer`, `player-sports-body`, `player-sports-status`, `Current event feeds`, `playerSportsCurrentEvent`, `playerSportsRelatedEvents`, `rankedSportsBroadcasts`, `Related to this event`, `Related channels`, `More live sports`, `event.id !== currentEvent.id`, `!currentFeedIDs[channel.id]`} {
		if !strings.Contains(playerSports, want) {
			t.Fatalf("sports-first player drawer must include %q", want)
		}
	}
	for _, want := range []string{`primaryEvents = relatedEvents.filter`, `browseEvents.slice(0, 8)`, `playerSportsChannels(primaryEvents)`, `otherEvents = browseEvents.filter`} {
		if !strings.Contains(playerSports, want) {
			t.Fatalf("sports-first player must prioritize contextual events and channels via %q", want)
		}
	}
	playerSportsEvents := functionBody("playerSportsEvents")
	for _, want := range []string{`Number(channel.score || 0) >= 60`, `playerSportsEventIsLive(event)`} {
		if !strings.Contains(playerSportsEvents, want) {
			t.Fatalf("sports-first player must only show confident, currently live event matches via %q", want)
		}
	}
	playerSportsLive := functionBody("playerSportsEventIsLive")
	for _, want := range []string{`sportsEventIsLive(event)`, `startUnix <= now + 5 * 60`} {
		if !strings.Contains(playerSportsLive, want) {
			t.Fatalf("sports-first player live filtering must include %q", want)
		}
	}
	keepDisclosureVisible := functionBody("keepPlayerSportsDisclosureVisible")
	for _, want := range []string{`.closest(".player-sports-body")`, `scrollTo`, `syncPlayerSportsDrawerLayout`} {
		if !strings.Contains(keepDisclosureVisible, want) {
			t.Fatalf("expanded player sports content must stay inside its scrollport via %q", want)
		}
	}
	if !strings.Contains(playerSports, `data-player-sports-more`) || !strings.Contains(playerSports, `state.playerSportsMoreOpen ? " open" : ""`) {
		t.Fatal("more-live-sports disclosure must preserve its expanded state across sports refreshes")
	}
	if !strings.Contains(functionBody("stopPlayback"), `state.playerSportsMoreOpen = false`) || !strings.Contains(playChannel, `state.playerSportsMoreOpen = false`) {
		t.Fatal("more-live-sports disclosure state must reset between playback sessions")
	}
	preferredNetwork := functionBody("sportsBroadcastNetworkKey")
	for _, want := range []string{`channel.name`, `uhd`, `4k`} {
		if !strings.Contains(preferredNetwork, want) {
			t.Fatalf("sports network preference normalization must include %q", want)
		}
	}
	for functionName, want := range map[string]string{
		"renderMultiviewPage":      `multiviewConnectionLimit`,
		"addChannelToMultiview":    `multiviewConnectionLimit`,
		"renderMultiviewEmpty":     `multiviewConnectionLimit`,
		"multiviewConnectionLimit": `connection.saveData`,
	} {
		if !strings.Contains(functionBody(functionName), want) {
			t.Fatalf("%s must honor connection-aware multiview capacity via %q", functionName, want)
		}
	}
	startSportsRefresh := functionBody("startPlayerSportsRefresh")
	if !strings.Contains(startSportsRefresh, `30000`) || !strings.Contains(startSportsRefresh, `state.playerSportsOpen`) {
		t.Fatal("sports-first player score refresh must be scoped to the open drawer")
	}
	eventWindows := functionBody("renderEventBroadcastWindows")
	for _, want := range []string{`event.windows`, `event-broadcast-window`, `Broadcast coverage windows`} {
		if !strings.Contains(eventWindows, want) {
			t.Fatalf("event cards must expose grouped coverage marker %q", want)
		}
	}
	eventCard := functionBody("renderBroadcastEventCard")
	for _, want := range []string{`event-card-visual`, `event-card-media`, `event.categoryName`, `eventStatusLabel`, `event.description`, `event.keyword`, `event.windows`, `uniqueEventChannels`, `data-event-feature`, `renderEventBroadcastWindows`, `renderBroadcastEventChannels`} {
		if !strings.Contains(eventCard, want) {
			t.Fatalf("media-first event cards must preserve available event data and interaction %q", want)
		}
	}
	if !strings.Contains(eventCard, `event-card-media`) || !strings.Contains(eventCard, `event-card-media-fallback`) {
		t.Fatal("event cards must keep a poster region for artwork and no-art fallbacks")
	}
	eventShelf := functionBody("renderBroadcastEventShelf")
	for _, want := range []string{`countLabel`, `events.length === 1`, `event-shelf-rail`} {
		if !strings.Contains(eventShelf, want) {
			t.Fatalf("event shelves must provide a readable count and responsive card collection via %q", want)
		}
	}
	eventChannels := functionBody("renderBroadcastEventChannels")
	for _, want := range []string{`event-card-channels`, `event-footer`, `event-channel-menu-button`, `channels.length === 1`} {
		if !strings.Contains(eventChannels, want) {
			t.Fatalf("event channels must render as a flat card footer via %q", want)
		}
	}
	channelChip := functionBody("renderSportsChannelChip")
	for _, want := range []string{`event-channel-link`, `event-channel-prefix`, `event-channel-chevron`, `Watch on`} {
		if !strings.Contains(channelChip, want) {
			t.Fatalf("event channel footers must preserve channel identity and playback affordance via %q", want)
		}
	}
	normalizeEventRules := functionBody("normalizeEventKeywordRows")
	for _, want := range []string{`excludeKeywords`, `eventSeries`, `groupWindowMinutes`} {
		if !strings.Contains(normalizeEventRules, want) {
			t.Fatalf("event-series admin rules must preserve %q", want)
		}
	}

	for _, want := range []string{
		`.favorites-page {`,
		`.favorites-grid {`,
		`.favorites-empty {`,
		`.favorite-card .continue-card strong {`,
		`.favorite-card-actions .favorite-remove`,
		`.guide-scroll {`,
		`.shell.is-guide .main { display: grid; grid-template-rows: auto minmax(0, 1fr); min-height: 0; overflow: hidden; padding-bottom: 0; }`,
		`.shell.is-guide #view { min-height: 0; overflow: hidden; }`,
		`.shell.is-guide .guide-page { min-height: 0; height: 100%; max-height: none; }`,
		`.shell.is-guide .guide-scroll { min-height: 0; }`,
		`.shell.is-sports #view { min-height: 0; overflow-x: hidden; overflow-y: auto;`,
		`.shell.is-events .main { overflow: auto; }`,
		`.shell.is-events #view { min-height: 0; overflow: visible;`,
		`.guide-window-spacer`,
		`.guide-window`,
		`.recovery-panel`,
		`.filter-sections`,
		`.filter-section`,
		`.search-commandbar {`,
		`.search-result-list { display: grid; grid-template-columns: minmax(0, 1fr);`,
		`.organization-preview`,
		`.events-board {`,
		`.on-later-shelf-rail, .event-shelf-rail {`,
		`.on-later-program-card {`,
		`.on-later-card-media {`,
		`.event-shelf-rail > .event-card {`,
		`.event-shelf-rail { grid-auto-flow: row; grid-template-columns: repeat(auto-fill, minmax(min(18rem, 100%), 1fr));`,
		`.event-card-body.no-art`,
		`.event-card { grid-template-areas: "visual" "body" "channels";`,
		`.event-card-visual { grid-area: visual;`,
		`.event-card-media { aspect-ratio: 16 / 9;`,
		`.event-card-head {`,
		`.event-card-channels { display: grid; gap: 0; }`,
		`.event-channel-menu-button {`,
		`.event-card.channels-expanded {`,
		`.event-card-channels .event-channel-link {`,
		`.event-channel-prefix {`,
		`.sports-feature {`,
		`.sports-feature.no-art {`,
		`.sports-feature-fallback {`,
		`.sports-league-grid {`,
		`.sports-event-grid { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); align-items: start;`,
		`@media (max-width: 1080px)`,
		`.sports-artwork-thumb {`,
		`.sports-artwork-matchup {`,
		`.sports-artwork-copy {`,
		`.sports-event-channel-reveal {`,
		`.sports-event-channel-reveal.expanded {`,
		`.sports-event-tile.channels-expanded {`,
		`position: absolute;`,
		`.sports-event-channel-list {`,
		`.sports-matchup-thumb {`,
		`.sports-matchup-thumb-team {`,
		`.sports-event-hero {`,
		`.sports-event-hero.no-art {`,
		`.sports-coverage-grid {`,
		`.recent-channel-card`,
		`.search-result-card-art { width: 5.1rem; height: 5.1rem;`,
		`.search-result-card-art img, .search-result-card-art img.logo {`,
		`object-fit: contain; object-position: center;`,
		`.search-result-card-art img:not(.logo) { width: 100%; height: 100%; max-width: none; max-height: none; object-fit: cover; }`,
		`@media (max-width: 700px)`,
		`.topbar-primary`,
		`.topbar-actions`,
		`.player-sports-drawer`,
		`.player-sports-event.live`,
		`.event-broadcast-windows`,
		`.event-keyword-options`,
		`.player-live-window`,
		`.multiview-tile-controls button[aria-pressed="true"]`,
		`@media (prefers-reduced-transparency: reduce)`,
		`@media (prefers-contrast: more)`,
		`.multiview-video { width: 100%; height: 100%; object-fit: contain; background: #050505; }`,
		`.home-guide.guide-scroll, .home-guide .guide-scroll, .home-guide #guide-scroll { min-height: 0; overflow-x: auto; overflow-y: hidden; overscroll-behavior-x: contain; overscroll-behavior-y: auto; scrollbar-gutter: auto; }`,
		`.virtual-folder-workspace.is-guide { position: relative; isolation: isolate; display: flex; flex-direction: column; min-height: 0; height: calc(100dvh - 7.4rem); max-height: calc(100dvh - 5.75rem); margin-top: -0.45rem; }`,
		`.folder-filter { margin: 0.55rem 0 0.8rem; max-width: 100%; display: flex; align-items: center; gap: 0.8rem; }`,
		`.folder-filter-actions { position: relative; z-index: 12; flex: 0 1 18rem; width: min(18rem, 100%); min-width: 12rem; }`,
		`.folder-category-popover { position: absolute; left: 0; top: calc(100% + 0.38rem); z-index: 30;`,
		`.virtual-folder-guide { position: relative; z-index: 1; display: flex; flex: 1 1 auto; min-height: 0; margin-top: 0.7rem;`,
		`@media (min-width: 800px) and (max-width: 900px)`,
		`.virtual-folder-workspace.is-guide .virtual-folder-guide .home-guide { flex: 1 1 auto; height: 100%; min-height: 0; margin-top: 0; overflow: auto; overscroll-behavior: contain;`,
		`#view > .home-guide:last-child { margin-bottom: max(1.5rem, env(safe-area-inset-bottom)); }`,
		`@media (prefers-reduced-motion: reduce)`,
	} {
		requireStyle(want)
	}
	loadSports := functionBody("loadSports")
	for _, want := range []string{`getJSONWithin`, `12000`, `Sports data took too long to respond`} {
		if !strings.Contains(loadSports, want) {
			t.Fatalf("sports loading must include terminal request handling %q", want)
		}
	}
	if !strings.Contains(compactStyles, `.sports-card{`) || !strings.Contains(compactStyles, `.admin-status-strip{`) || !strings.Contains(compactStyles, `.custom-group-browser,.custom-group-members{`) || !strings.Contains(compactStyles, `border-radius:0.5rem;`) {
		t.Fatal("non-pill sports cards must keep an 8px-or-smaller radius")
	}
	if !strings.Contains(styles, `.time-head span:not(:first-child) > b { position: sticky; left: var(--epg-logo-col);`) {
		t.Fatal("guide time labels must stay frozen within their own slot while scrolling horizontally")
	}
	if strings.Contains(styles, `.time-head span:not(:first-child) { position: sticky;`) {
		t.Fatal("guide time slots must not all pin to the same left edge")
	}
	multiviewAudio := functionBody("syncMultiviewAudio")
	for _, want := range []string{`aria-pressed`, `multiview-audio-status`, `Audio playing from`} {
		if !strings.Contains(multiviewAudio, want) {
			t.Fatalf("multiview audio focus must expose %q", want)
		}
	}
	renderAdminTabs := functionBody("renderAdminTopbarTabs")
	for _, want := range []string{`role", "tablist"`, `role=\"tab\"`, `aria-selected`} {
		if !strings.Contains(renderAdminTabs, want) {
			t.Fatalf("admin tabs must expose %q", want)
		}
	}
	if strings.Contains(styles, `letter-spacing: 0.04em`) {
		t.Fatal("interface labels must use neutral letter spacing")
	}
	if !strings.Contains(script, `function attachHomeGuidePageScroll()`) || !strings.Contains(script, `main.scrollTop = nextScrollTop`) {
		t.Fatal("embedded guides must hand vertical wheel scrolling to the page")
	}
}

func TestHTTPRoutesServerPlayerAssetRoutes(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServer(cache.NewStore())
	for _, path := range []string{"/dispatcharr/assets/hls.min.js", "/dispatcharr/assets/mpegts.min.js", "/assets/hls.min.js", "/assets/mpegts.min.js"} {
		response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: path})
		if err != nil {
			t.Fatalf("asset route %s: %v", path, err)
		}
		if response.GetStatusCode() != 200 {
			t.Fatalf("expected 200 for %s, got %d", path, response.GetStatusCode())
		}
		if response.GetHeaders()["content-type"] != "application/javascript; charset=utf-8" {
			t.Fatalf("unexpected content type for %s: %q", path, response.GetHeaders()["content-type"])
		}
		if len(response.GetBody()) < 1024 {
			t.Fatalf("expected embedded player asset body for %s", path)
		}
	}
}

func TestHTTPRoutesServerApplicationAssetRoutes(t *testing.T) {
	t.Parallel()

	server := NewHTTPRoutesServer(cache.NewStore())
	tests := map[string]string{
		"/dispatcharr/assets/app.js":            "application/javascript; charset=utf-8",
		"/dispatcharr/assets/lineup.js":         "application/javascript; charset=utf-8",
		"/dispatcharr/assets/sports_replays.js": "application/javascript; charset=utf-8",
		"/dispatcharr/assets/guide.js":          "application/javascript; charset=utf-8",
		"/dispatcharr/assets/player.js":         "application/javascript; charset=utf-8",
		"/dispatcharr/assets/app.css":           "text/css; charset=utf-8",
	}
	for path, contentType := range tests {
		response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodGet, Path: path})
		if err != nil {
			t.Fatalf("asset route %s: %v", path, err)
		}
		if response.GetStatusCode() != http.StatusOK || response.GetHeaders()["content-type"] != contentType {
			t.Fatalf("unexpected response for %s: status=%d content-type=%q", path, response.GetStatusCode(), response.GetHeaders()["content-type"])
		}
		if response.GetHeaders()["cache-control"] != "public, max-age=31536000, immutable" || len(response.GetBody()) == 0 {
			t.Fatalf("expected cacheable embedded asset for %s", path)
		}
	}
}

func TestPlayerAppSportsReplaysUseUserScopedCatalogLibraries(t *testing.T) {
	t.Parallel()

	script := playerAppJavaScript()
	for _, marker := range []string{
		`coreGetJSON(siloCoreURL("/user/libraries"))`,
		`corePostJSON(siloCoreURL("/catalog/query"`,
		`library_id: Number(libraryID)`,
		`groups: [], sort: "created_at", order: "desc"`,
		`}, 2);`,
		`accessibleSportsLibraryIDs(libraries)`,
		`if (view === "sports" && !sportsNavAvailable()) view = defaultBrowseView()`,
		`data-admin-sports-library-id`,
		`function separateSportsApp()`,
		`function isSportsApp()`,
		`Separate sports Silo app`,
		`data-admin-sports-field=\"separate\"`,
		`/\/api\/v\d+(?:\/plugin-content)?\/plugins\/(\d+)/`,
		`const assetPrefix = path.endsWith("/dispatcharr") ? "dispatcharr/assets" : "assets";`,
		`if (isSportsPath) return true;`,
	} {
		if !strings.Contains(script, marker) {
			t.Fatalf("expected user-scoped Sports replay marker %q", marker)
		}
	}
}

func TestPlayerAppUsesLightweightRefreshPolling(t *testing.T) {
	t.Parallel()

	script := playerAppJavaScript()
	if strings.Count(script, `getJSON("/dispatcharr/api/app")`) != 1 {
		t.Fatalf("app bootstrap endpoint should only be used for initial load")
	}
	for _, marker := range []string{
		`getJSON("/dispatcharr/api/status")`,
		`getJSON("/dispatcharr/api/guide")`,
		`attempt < 300`,
	} {
		if !strings.Contains(script, marker) {
			t.Fatalf("expected lightweight refresh marker %q", marker)
		}
	}
	for _, obsolete := range []string{
		`getJSON("/dispatcharr/api/vod")`,
		`getJSON("/dispatcharr/api/series")`,
	} {
		if strings.Contains(script, obsolete) {
			t.Fatalf("player must not request unsupported content endpoint %q", obsolete)
		}
	}
}

func TestAdminOnlyRoutesRejectNonAdminCallers(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.Replace(cache.Snapshot{Catalog: model.CatalogState{Source: model.LiveTVSource(model.SourceModeDirectLogin)}})
	syncer := &stubCatalogSyncer{store: store}
	server := NewHTTPRoutesServerWithSyncer(store, func() config.Settings {
		return config.Settings{SourceMode: config.SourceModeDirectLogin, DispatcharrURL: "https://dispatcharr.example.com", DispatcharrUser: "demo", DispatcharrPass: "secret", ChannelRefreshH: 24, EPGRefreshH: 24}
	}, syncer)

	for _, path := range []string{"/dispatcharr/api/refresh", "/dispatcharr/api/recordings/stop", "/dispatcharr/api/recordings/delete"} {
		for _, headers := range []map[string]string{nil, {"x-silo-user-role": "user"}, {"x-silo-user-role": ""}} {
			response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodPost, Path: path, Body: []byte(`{"id":"88"}`), Headers: headers})
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			if response.GetStatusCode() != http.StatusForbidden {
				t.Fatalf("%s with %v: expected 403, got %d: %s", path, headers, response.GetStatusCode(), response.GetBody())
			}
			if !strings.Contains(response.GetHeaders()["content-type"], "application/json") {
				t.Fatalf("%s: expected JSON 403, got headers %v", path, response.GetHeaders())
			}
			var body map[string]any
			if err := json.Unmarshal(response.GetBody(), &body); err != nil || body["error"] != "admin_required" {
				t.Fatalf("%s: expected admin_required error body, got %s (%v)", path, response.GetBody(), err)
			}
		}
	}
	if syncer.forceCallCount() != 0 || syncer.callCount() != 0 {
		t.Fatalf("non-admin refresh must not start a sync, got force=%d calls=%d", syncer.forceCallCount(), syncer.callCount())
	}

	// Scheduling stays available to regular users (it may fail for other
	// reasons, but never with the admin gate).
	schedule, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method:  http.MethodPost,
		Path:    "/dispatcharr/api/recordings",
		Body:    []byte(`{"channelId":"x","startUnix":1900000000,"endUnix":1900003600}`),
		Headers: map[string]string{"x-silo-user-role": "user"},
	})
	if err != nil {
		t.Fatalf("schedule route: %v", err)
	}
	if schedule.GetStatusCode() == http.StatusForbidden {
		t.Fatalf("scheduling must not require admin, got %s", schedule.GetBody())
	}
}

func TestAppPayloadReportsIsAdminFromHostRoleHeader(t *testing.T) {
	t.Parallel()

	store := cache.NewStore()
	store.Replace(cache.Snapshot{Catalog: model.CatalogState{Source: model.LiveTVSource(model.SourceModeXtream), Channels: []model.Channel{{ID: "xtream:1", Name: "News"}}}})
	server := NewHTTPRoutesServer(store)

	for role, want := range map[string]bool{"admin": true, "Admin": true, "user": false, "": false} {
		response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodGet, Path: "/dispatcharr/api/app", Headers: map[string]string{"X-Silo-User-Role": role}})
		if err != nil {
			t.Fatalf("app route: %v", err)
		}
		var raw map[string]any
		if err := json.Unmarshal(response.GetBody(), &raw); err != nil {
			t.Fatalf("unmarshal app payload: %v", err)
		}
		if got, ok := raw["isAdmin"].(bool); !ok || got != want {
			t.Fatalf("role %q: expected isAdmin=%v, got %#v", role, want, raw["isAdmin"])
		}
	}
}

func TestTestConnectionURLRedactsCredentialedURLErrors(t *testing.T) {
	t.Parallel()

	listener := httptest.NewServer(http.NotFoundHandler())
	closedURL := listener.URL
	listener.Close()

	for _, target := range []string{
		closedURL + "/get.php?username=demo&password=hunter2secret",
		"http://demo:hunter2secret@[::1/get.php",
	} {
		err := testConnectionURL(context.Background(), target, app.URLHosts(target))
		if err == nil {
			t.Fatalf("expected error for %q", target)
		}
		if strings.Contains(err.Error(), "hunter2secret") {
			t.Fatalf("error leaked credentials: %v", err)
		}
	}
}

func guideTestServer() (*cache.Store, *HTTPRoutesServer) {
	store := cache.NewStore()
	store.Replace(cache.Snapshot{Catalog: model.CatalogState{
		Source:   model.LiveTVSource(model.SourceModeXtream),
		Channels: []model.Channel{{ID: "a", Name: "A"}, {ID: "b", Name: "B"}, {ID: "c", Name: "C"}},
		Programs: []model.Program{
			{ID: "a3", ChannelID: "a", Title: "A3", StartUnix: 3000, EndUnix: 4000},
			{ID: "a1", ChannelID: "a", Title: "A1", StartUnix: 1000, EndUnix: 2000},
			{ID: "a2", ChannelID: "a", Title: "A2", StartUnix: 2000, EndUnix: 3000},
			{ID: "b-long", ChannelID: "b", Title: "B long", StartUnix: 0, EndUnix: 10000},
			{ID: "b2", ChannelID: "b", Title: "B2", StartUnix: 10000, EndUnix: 11000},
			{ID: "c1", ChannelID: "c", Title: "C1", StartUnix: 2500, EndUnix: 2600},
			{ID: "c-point", ChannelID: "c", Title: "C point", StartUnix: 5000},
		},
	}})
	return store, NewHTTPRoutesServer(store)
}

func fetchGuideIDs(t *testing.T, server *HTTPRoutesServer, params map[string]any) []string {
	t.Helper()
	query, err := structpb.NewStruct(params)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodGet, Path: "/dispatcharr/api/guide", Query: query})
	if err != nil {
		t.Fatalf("guide route: %v", err)
	}
	if response.GetStatusCode() != http.StatusOK {
		t.Fatalf("expected 200 for %v, got %d: %s", params, response.GetStatusCode(), response.GetBody())
	}
	var payload GuidePayload
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatalf("unmarshal guide: %v", err)
	}
	ids := make([]string, 0, len(payload.Programs))
	for _, program := range payload.Programs {
		ids = append(ids, program.ID)
	}
	return ids
}

func TestGuideRouteWindowAndChannelFilters(t *testing.T) {
	t.Parallel()

	_, server := guideTestServer()
	cases := []struct {
		name   string
		params map[string]any
		want   string
	}{
		{"full guide sorted by start then id", map[string]any{}, "b-long,a1,a2,c1,a3,c-point,b2"},
		{"legacy single channel", map[string]any{"channel_id": "a"}, "a1,a2,a3"},
		{"channel list", map[string]any{"channel_ids": "c, a"}, "a1,a2,c1,a3,c-point"},
		{"channel_id merged with list", map[string]any{"channel_id": "b", "channel_ids": "c"}, "b-long,c1,c-point,b2"},
		{"window overlaps, half open", map[string]any{"start": "2000", "end": "3000"}, "b-long,a2,c1"},
		{"window catches long earlier program", map[string]any{"channel_ids": "b", "start": "9000", "end": "9500"}, "b-long"},
		{"open-ended start", map[string]any{"start": "4500"}, "b-long,c-point,b2"},
		{"open-ended end", map[string]any{"channel_id": "a", "end": "2001"}, "a1,a2"},
		{"point program inside window", map[string]any{"channel_id": "c", "start": "5000", "end": "5001"}, "c-point"},
		{"unknown channel", map[string]any{"channel_ids": "zzz"}, ""},
	}
	for _, tc := range cases {
		if got := strings.Join(fetchGuideIDs(t, server, tc.params), ","); got != tc.want {
			t.Fatalf("%s: expected %q, got %q", tc.name, tc.want, got)
		}
	}
}

func TestGuideRouteRejectsInvalidWindow(t *testing.T) {
	t.Parallel()

	_, server := guideTestServer()
	for _, params := range []map[string]any{{"start": "abc"}, {"end": "1.5"}, {"start": "100", "end": "100"}, {"start": "200", "end": "100"}} {
		query, _ := structpb.NewStruct(params)
		response, err := server.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodGet, Path: "/dispatcharr/api/guide", Query: query})
		if err != nil {
			t.Fatalf("guide route: %v", err)
		}
		if response.GetStatusCode() != http.StatusBadRequest {
			t.Fatalf("%v: expected 400, got %d", params, response.GetStatusCode())
		}
	}
}

func TestGuideIndexIsReusedPerSnapshotVersion(t *testing.T) {
	t.Parallel()

	store, server := guideTestServer()
	first := server.guideIndex.get(store.Current())
	if again := server.guideIndex.get(store.Current()); again != first {
		t.Fatal("expected cached guide index for unchanged snapshot")
	}
	_ = fetchGuideIDs(t, server, map[string]any{})
	if server.guideIndex.get(store.Current()) != first {
		t.Fatal("guide route should reuse the cached index")
	}

	store.ReplacePrograms([]model.Program{
		{ID: "n1", ChannelID: "a", StartUnix: 1000, EndUnix: 2000},
		{ID: "n2", ChannelID: "b", StartUnix: 1000, EndUnix: 2000},
		{ID: "n3", ChannelID: "c", StartUnix: 1000, EndUnix: 2000},
		{ID: "n4", ChannelID: "a", StartUnix: 2000, EndUnix: 3000},
	}, 0)
	rebuilt := server.guideIndex.get(store.Current())
	if rebuilt == first {
		t.Fatal("expected index rebuild after the guide changed")
	}
	if got := strings.Join(fetchGuideIDs(t, server, map[string]any{}), ","); got != "n1,n2,n3,n4" {
		t.Fatalf("expected refreshed guide, got %q", got)
	}
}
