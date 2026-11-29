package plugin

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/app"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/cache"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/config"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/model"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/dispatcharr"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/httpstatus"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/xtream"
	sharedclients "github.com/attmonk/silo-plugins/pkg/livemedia/httpclient"
	timeshift "github.com/attmonk/silo-plugins/pkg/livemedia/rewind"
	"github.com/attmonk/silo-plugins/pkg/livemedia/transcode"
	mediaweb "github.com/attmonk/silo-plugins/pkg/livemedia/web"
)

//go:embed assets/hls.min.js assets/mpegts.min.js
var playerAssets embed.FS

var (
	assetVersionOnce  sync.Once
	assetVersionValue string
)

type HTTPRoutesServer struct {
	mediaBackoff  mediaweb.SourceBackoff
	streamClients sharedclients.Pool
	mediaOnce     sync.Once
	media         *mediaweb.Controller
	pluginv1.UnimplementedHttpRoutesServer
	store               *cache.Store
	settingsProvider    func() config.Settings
	adminPersister      func(context.Context, map[string]any) error
	adminStorage        adminSettingsStorage
	connectionStorage   connectionSettingsStorage
	connectionTester    func(context.Context, config.ConnectionSettings) error
	coordinator         *RefreshCoordinator
	hydrateMu           sync.Mutex
	hydrateBackgroundMu sync.Mutex
	hydrateBackground   bool
	refreshMu           sync.Mutex
	guideWarmLastUnix   int64
	profileWarmLastUnix int64
	sportsProvider      sportsProvider
	sportsCache         sportsEventCache
	sportsMu            sync.Mutex
	sportsStats         footballStatsCache
	sportsNews          sportsNewsCache
	sportsGuide         sportsGuideCache
	sportsPrepared      sportsPreparedCache
	sportsPreparedMu    sync.Mutex
	sportsImages        *sportsImageCache
	timeShift           *timeshift.ViewerManager
	transcodeMu         sync.Mutex
	transcoder          *transcode.Manager
	streamTickets       map[string]streamTicket
	streamTicketsMu     sync.Mutex
	guideIndex          guideIndexCache
	eventsCache         eventsPayloadCache
}

type connectionSettingsStorage interface {
	Load() (config.ConnectionSettings, bool, error)
	Save(config.ConnectionSettings) error
}

type catalogSyncer interface {
	SyncNow(ctx context.Context, settings config.Settings, nowUnix int64) error
}

type forceCatalogSyncer interface {
	ForceSyncNow(ctx context.Context, settings config.Settings, nowUnix int64) error
}

type guideOnlySyncer interface {
	RefreshGuideOnlyNow(ctx context.Context, settings config.Settings, nowUnix int64) error
}

func NewHTTPRoutesServer(store *cache.Store) *HTTPRoutesServer {
	return newHTTPRoutesServer(store, nil, nil)
}

func NewHTTPRoutesServerWithSettings(store *cache.Store, settingsProvider func() config.Settings) *HTTPRoutesServer {
	return newHTTPRoutesServer(store, settingsProvider, nil)
}

func NewHTTPRoutesServerWithSyncer(store *cache.Store, settingsProvider func() config.Settings, syncer catalogSyncer) *HTTPRoutesServer {
	return newHTTPRoutesServer(store, settingsProvider, syncer)
}

func NewHTTPRoutesServerWithSyncerAndAdminSettingsFile(store *cache.Store, settingsProvider func() config.Settings, syncer catalogSyncer, path string) *HTTPRoutesServer {
	server := newHTTPRoutesServer(store, settingsProvider, syncer)
	server.adminStorage = NewFileAdminSettingsStorage(path)
	return server
}

func NewHTTPRoutesServerWithCoordinatorAndAdminSettingsFile(store *cache.Store, settingsProvider func() config.Settings, coordinator *RefreshCoordinator, path string) *HTTPRoutesServer {
	return NewHTTPRoutesServerWithCoordinatorAndSettingsFiles(store, settingsProvider, coordinator, path, config.NewConnectionStore(""))
}

func NewHTTPRoutesServerWithCoordinatorAndSettingsFiles(store *cache.Store, settingsProvider func() config.Settings, coordinator *RefreshCoordinator, adminPath string, connectionStore *config.ConnectionStore) *HTTPRoutesServer {
	server := newHTTPRoutesServer(store, settingsProvider, nil)
	server.coordinator = coordinator
	server.adminStorage = NewFileAdminSettingsStorage(adminPath)
	server.connectionStorage = connectionStore
	return server
}

func newHTTPRoutesServer(store *cache.Store, settingsProvider func() config.Settings, syncer catalogSyncer) *HTTPRoutesServer {
	server := &HTTPRoutesServer{store: store, settingsProvider: settingsProvider, connectionTester: CheckConnection, sportsProvider: newSportarrSportsProvider(&http.Client{Timeout: 8 * time.Second}), sportsImages: newSportsImageCache(defaultSportsImageCacheDir, secureSportsImageHTTPClient()), timeShift: timeshift.NewViewerManager(""), streamTickets: map[string]streamTicket{}}
	if syncer != nil {
		server.coordinator = NewRefreshCoordinator(syncer)
	}
	return server
}

type ChannelsPayload struct {
	SourceName string                 `json:"sourceName"`
	Channels   []PublicChannel        `json:"channels"`
	Categories []model.Category       `json:"categories"`
	Profiles   []model.ChannelProfile `json:"profiles,omitempty"`
}

type PublicChannel struct {
	ID               string   `json:"id"`
	SourceID         string   `json:"sourceId"`
	Name             string   `json:"name"`
	Number           string   `json:"number,omitempty"`
	GuideID          string   `json:"guideId,omitempty"`
	LogoURL          string   `json:"logoUrl,omitempty"`
	CategoryID       string   `json:"categoryId,omitempty"`
	CategoryName     string   `json:"categoryName,omitempty"`
	ProfileIDs       []string `json:"profileIds,omitempty"`
	StreamFormat     string   `json:"streamFormat,omitempty"`
	HLSBufferSeconds int      `json:"hlsBufferSeconds,omitempty"`
}

type PublicVODItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	CategoryID  string `json:"categoryId,omitempty"`
	PosterURL   string `json:"posterUrl,omitempty"`
	Rating      string `json:"rating,omitempty"`
	Added       string `json:"added,omitempty"`
	Container   string `json:"container,omitempty"`
	Description string `json:"description,omitempty"`
}

type GuidePayload struct {
	Programs []model.Program `json:"programs"`
}

type guidePingRequest struct {
	ChannelIDs []string `json:"channelIds"`
}

type adminConnectionPayload struct {
	Action           string            `json:"action,omitempty"`
	SourceMode       config.SourceMode `json:"sourceMode"`
	BaseURL          string            `json:"baseUrl,omitempty"`
	Username         string            `json:"username,omitempty"`
	Password         string            `json:"password,omitempty"`
	APIKey           string            `json:"apiKey,omitempty"`
	ChannelProfile   string            `json:"channelProfile,omitempty"`
	ChannelProfiles  []string          `json:"channelProfiles,omitempty"`
	ChannelGroups    []string          `json:"channelGroups,omitempty"`
	M3UURL           string            `json:"m3uUrl,omitempty"`
	EPGXMLURL        string            `json:"epgXmlUrl,omitempty"`
	SecretConfigured bool              `json:"secretConfigured"`
	M3UConfigured    bool              `json:"m3uConfigured"`
	EPGXMLConfigured bool              `json:"epgXmlConfigured"`
	Configured       bool              `json:"configured"`
	Origin           string            `json:"origin,omitempty"`
}

type GuidePingPayload struct {
	Status          string `json:"status"`
	CheckedChannels int    `json:"checkedChannels"`
	CurrentPrograms int    `json:"currentPrograms"`
	Refreshing      bool   `json:"refreshing"`
}

type ContentPayload struct {
	Available  bool             `json:"available"`
	Reason     string           `json:"reason,omitempty"`
	Categories []model.Category `json:"categories"`
	Items      any              `json:"items"`
}

type RecordingsPayload struct {
	Available bool              `json:"available"`
	Reason    string            `json:"reason,omitempty"`
	Items     []json.RawMessage `json:"items"`
}

type RecordingCapabilityPayload struct {
	Available   bool   `json:"available"`
	CanSchedule bool   `json:"canSchedule"`
	CanStop     bool   `json:"canStop"`
	CanDelete   bool   `json:"canDelete"`
	Reason      string `json:"reason,omitempty"`
}

type scheduleRecordingRequest struct {
	ChannelID   string `json:"channelId"`
	ProgramID   string `json:"programId"`
	Title       string `json:"title"`
	Description string `json:"description"`
	StartUnix   int64  `json:"startUnix"`
	EndUnix     int64  `json:"endUnix"`
}

type recordingActionRequest struct {
	ID string `json:"id"`
}

type AppCapabilities struct {
	LiveTV                bool   `json:"liveTv"`
	Guide                 bool   `json:"guide"`
	VOD                   bool   `json:"vod"`
	Series                bool   `json:"series"`
	Recordings            bool   `json:"recordings"`
	Favorites             bool   `json:"favorites"`
	HiddenCategories      bool   `json:"hiddenCategories"`
	BackendProxySupported bool   `json:"backendProxySupported"`
	StreamMode            string `json:"streamMode"`
	NativeLiveTVExport    bool   `json:"nativeLiveTvExport"`
}

type AppPayload struct {
	Status       HealthPayload    `json:"status"`
	Source       model.Source     `json:"source"`
	Channels     []PublicChannel  `json:"channels"`
	Categories   []model.Category `json:"categories"`
	Capabilities AppCapabilities  `json:"capabilities"`
	// IsAdmin mirrors the host-stamped X-Silo-User-Role header so the UI can
	// hide admin-only controls (force refresh, stop/delete recording). The
	// server enforces those routes independently.
	IsAdmin bool `json:"isAdmin"`
}

type watchRequest struct {
	SessionID string `json:"sessionId"`
	ItemKind  string `json:"itemKind"`
	ItemID    string `json:"itemId"`
	ItemName  string `json:"itemName"`
	Reason    string `json:"reason"`
}

func (s *HTTPRoutesServer) Handle(ctx context.Context, request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if mediaweb.Handles("/dispatcharr", request.GetPath()) {
		return s.mediaController().Handle(ctx, request), nil
	}
	if strings.HasPrefix(request.GetPath(), "/dispatcharr/timeshift/") {
		return s.handleTimeShiftMedia(request), nil
	}
	if path, _, _ := strings.Cut(request.GetPath(), "?"); strings.HasPrefix(path, "/dispatcharr/api/sports/image/") || path == "/dispatcharr/api/sports/image" {
		return s.handleSportsImage(ctx, request), nil
	}
	// Data routes must leave time for the host to serialize the response before
	// its ten-second plugin RPC deadline. Provider cache fills may continue in
	// the background after this individual request stops waiting.
	if strings.HasPrefix(request.GetPath(), "/dispatcharr/api/sports") {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 7*time.Second)
		defer cancel()
	}
	if strings.HasPrefix(request.GetPath(), "/dispatcharr/api/transcode/") || request.GetPath() == "/dispatcharr/transcode/media" {
		return s.handleTranscode(request), nil
	}
	switch request.GetPath() {
	case "/dispatcharr", "/dispatcharr/player", "/dispatcharr/admin", "/dispatcharr/sports":
		return htmlResponse(http.StatusOK, s.playerPageHTML(request)), nil
	case "/dispatcharr/assets/hls.min.js", "/assets/hls.min.js":
		return playerLibraryAssetResponse("assets/hls.min.js")
	case "/dispatcharr/assets/mpegts.min.js", "/assets/mpegts.min.js":
		return playerLibraryAssetResponse("assets/mpegts.min.js")
	case "/dispatcharr/assets/app.js", "/assets/app.js":
		return playerUIAssetResponse("ui/app.js", "application/javascript; charset=utf-8")
	case "/dispatcharr/assets/guide.js", "/assets/guide.js":
		return playerUIAssetResponse("ui/guide.js", "application/javascript; charset=utf-8")
	case "/dispatcharr/assets/player.js", "/assets/player.js":
		return playerUIAssetResponse("ui/player.js", "application/javascript; charset=utf-8")
	case "/dispatcharr/assets/lineup.js", "/assets/lineup.js":
		return playerUIAssetResponse("ui/lineup.js", "application/javascript; charset=utf-8")
	case "/dispatcharr/assets/sports_replays.js", "/assets/sports_replays.js":
		return playerUIAssetResponse("ui/sports_replays.js", "application/javascript; charset=utf-8")
	case "/dispatcharr/assets/sports_hub.js", "/assets/sports_hub.js":
		return playerUIAssetResponse("ui/sports_hub.js", "application/javascript; charset=utf-8")
	case "/dispatcharr/assets/app.css", "/assets/app.css":
		return playerUIAssetResponse("ui/styles.css", "text/css; charset=utf-8")
	case "/dispatcharr/status", "/dispatcharr/api/status":
		return s.respondJSON(http.StatusOK, s.healthPayload())
	case "/dispatcharr/api/refresh":
		return s.handleRefresh(ctx, request)
	case "/dispatcharr/api/refresh-channels":
		return s.handleChannelRefresh(ctx, request)
	case "/dispatcharr/api/app":
		s.ensureCatalogHydrated(ctx)
		return s.respondJSON(http.StatusOK, s.buildAppPayload(request))
	case "/dispatcharr/channels", "/dispatcharr/api/channels":
		s.ensureCatalogHydrated(ctx)
		return s.respondJSON(http.StatusOK, s.channelsPayload())
	case "/dispatcharr/guide", "/dispatcharr/api/guide":
		s.ensureCatalogHydrated(ctx)
		query, err := parseGuideQuery(request)
		if err != nil {
			return textResponse(http.StatusBadRequest, err.Error()), nil
		}
		index, err := s.windowGuideIndex(ctx, query.ChannelIDs, query.Window)
		if err != nil {
			return textResponse(http.StatusServiceUnavailable, "guide cache is temporarily unavailable"), nil
		}
		return s.respondJSON(http.StatusOK, GuidePayload{Programs: index.query(query.ChannelIDs, query.Window)})
	case "/dispatcharr/api/guide/ping":
		return s.handleGuidePing(ctx, request)
	case "/dispatcharr/api/categories":
		s.ensureCatalogHydrated(ctx)
		return s.respondJSON(http.StatusOK, s.categoriesPayload())
	case "/dispatcharr/api/vod":
		s.ensureCatalogHydrated(ctx)
		return s.respondJSON(http.StatusOK, s.vodPayload())
	case "/dispatcharr/api/series":
		s.ensureCatalogHydrated(ctx)
		return s.respondJSON(http.StatusOK, s.seriesPayload())
	case "/dispatcharr/api/recordings/capability":
		return s.handleRecordingCapability(ctx)
	case "/dispatcharr/api/recordings/stop":
		return s.handleStopRecording(ctx, request)
	case "/dispatcharr/api/recordings/delete":
		return s.handleDeleteRecording(ctx, request)
	case "/dispatcharr/api/recordings":
		s.ensureCatalogHydrated(ctx)
		if request.GetMethod() == http.MethodPost {
			return s.handleScheduleRecording(ctx, request)
		}
		return s.handleRecordings(ctx)
	case "/dispatcharr/api/timeshift/start":
		return s.handleTimeShiftStart(request), nil
	case "/dispatcharr/api/timeshift/status":
		return s.handleTimeShiftStatus(request), nil
	case "/dispatcharr/api/timeshift/heartbeat":
		return s.handleTimeShiftHeartbeat(request), nil
	case "/dispatcharr/api/timeshift/stop":
		return s.handleTimeShiftStop(request), nil
	case "/dispatcharr/api/timeshift/admin-status":
		return s.handleTimeShiftAdminStatus(request), nil
	case "/dispatcharr/api/timeshift/clear":
		return s.handleTimeShiftClear(request), nil
	case "/dispatcharr/api/sports":
		s.ensureCatalogHydratedAsync()
		return s.handleSports(ctx, request)
	case "/dispatcharr/api/sports/league-teams":
		return s.handleSportsLeagueTeams(ctx, request)
	case "/dispatcharr/api/sports/news":
		return s.handleSportsNews(ctx, request)
	case "/dispatcharr/api/sports/team":
		return s.handleSportsTeam(ctx, request)
	case "/dispatcharr/api/sports/standings":
		return s.handleSportsStandings(ctx, request)
	case "/dispatcharr/api/sports/favorites":
		return s.handleSportsFavorite(request)
	case "/dispatcharr/api/events":
		s.ensureCatalogHydratedAsync()
		return s.handleEvents(ctx, request)
	case "/dispatcharr/api/preferences":
		return s.handlePreferences(request)
	case "/dispatcharr/api/admin-settings":
		return s.handleAdminSettings(ctx, request)
	case "/dispatcharr/api/admin-connection":
		return s.handleAdminConnection(ctx, request)
	case "/dispatcharr/api/favorites":
		return s.handleFavorite(request)
	case "/dispatcharr/api/hidden-categories":
		return s.handleHiddenCategory(request)
	case "/dispatcharr/api/playback":
		return s.handlePlaybackSettings(request)
	case "/dispatcharr/api/watch/start":
		return s.handleWatchStart(request)
	case "/dispatcharr/api/watch/heartbeat":
		return s.handleWatchHeartbeat(request)
	case "/dispatcharr/api/watch/stop":
		return s.handleWatchStop(request)
	case "/dispatcharr/stream":
		s.ensureCatalogHydrated(ctx)
		channelID := queryValue(request, "channel_id")
		if strings.TrimSpace(channelID) == "" {
			return textResponse(http.StatusBadRequest, "missing channel_id query parameter"), nil
		}
		streamURL, err := s.resolveStreamURL(channelID)
		if err != nil {
			return textResponse(http.StatusNotFound, err.Error()), nil
		}
		return s.serveProviderStream(ctx, streamURL, request), nil
	case "/dispatcharr/stream/asset":
		return s.handleStreamAsset(ctx, request), nil
	case "/dispatcharr/vod/stream":
		s.ensureCatalogHydrated(ctx)
		itemID := queryValue(request, "item_id")
		if strings.TrimSpace(itemID) == "" {
			return textResponse(http.StatusBadRequest, "missing item_id query parameter"), nil
		}
		streamURL, err := s.resolveVODStreamURL(ctx, itemID)
		if err != nil {
			return textResponse(http.StatusNotFound, err.Error()), nil
		}
		return s.serveProviderStream(ctx, streamURL, request), nil
	case "/silo-compat/livetv/v1/info":
		return s.handleLiveTVInfo(ctx), nil
	case "/silo-compat/livetv/v1/channels":
		return s.handleLiveTVChannels(ctx), nil
	case "/silo-compat/livetv/v1/stream":
		return s.handleLiveTVStream(ctx, request), nil
	case "/silo-compat/livetv/v1/programs":
		return s.handleLiveTVPrograms(ctx, request), nil
	default:
		return textResponse(http.StatusNotFound, "route not found"), nil
	}
}

func (s *HTTPRoutesServer) ensureCatalogHydrated(ctx context.Context) {
	if s.coordinator == nil || s.settingsProvider == nil {
		return
	}

	settings := s.settingsProvider()
	current := s.store.Current()
	if len(current.Catalog.Channels) > 0 && catalogSnapshotMatchesSettings(current, settings) {
		s.startBackgroundProfileWarm(current, settings)
		s.startMissingGuideWarm(current, settings)
		return
	}

	s.hydrateMu.Lock()
	defer s.hydrateMu.Unlock()

	current = s.store.Current()
	if len(current.Catalog.Channels) > 0 && catalogSnapshotMatchesSettings(current, settings) {
		s.startBackgroundProfileWarm(current, settings)
		s.startMissingGuideWarm(current, settings)
		return
	}
	if len(current.Catalog.Channels) > 0 && !catalogSnapshotMatchesSettings(current, settings) {
		s.store.Replace(cache.Snapshot{
			Catalog:   model.CatalogState{Source: model.LiveTVSource(modelSourceModeForSettings(settings))},
			ConfigKey: config.CatalogCacheKey(settings),
		})
	}
	if err := settings.Validate(); err != nil {
		s.store.RecordFailure(time.Now().Unix(), err.Error())
		return
	}
	tightDeadline := catalogRequestHasTightDeadline(ctx)
	if err := s.coordinator.Run(ctx, RefreshCatalog, settings, time.Now().Unix()); err != nil {
		s.store.RecordFailure(time.Now().Unix(), err.Error())
		return
	}
	sourceMode := settings.EffectiveSourceMode()
	if s.store.Current().ProgramCount() == 0 || (tightDeadline && (sourceMode == config.SourceModeDirectLogin || sourceMode == config.SourceModeAPIKey)) {
		_, _ = s.startBackgroundGuideWarm(settings)
	}
}

func (s *HTTPRoutesServer) ensureCatalogHydratedAsync() {
	if s.coordinator == nil || s.settingsProvider == nil {
		return
	}

	settings := s.settingsProvider()
	current := s.store.Current()
	if len(current.Catalog.Channels) > 0 && catalogSnapshotMatchesSettings(current, settings) {
		s.startBackgroundProfileWarm(current, settings)
		s.startMissingGuideWarm(current, settings)
		return
	}

	s.hydrateBackgroundMu.Lock()
	if s.hydrateBackground {
		s.hydrateBackgroundMu.Unlock()
		return
	}
	s.hydrateBackground = true
	s.hydrateBackgroundMu.Unlock()

	go func() {
		defer func() {
			s.hydrateBackgroundMu.Lock()
			s.hydrateBackground = false
			s.hydrateBackgroundMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		s.ensureCatalogHydrated(ctx)
	}()
}

// startMissingGuideWarm loads the guide for a catalog that has channels but no
// programs and no guide load running. A channels-only refresh keeps the
// programs it finds in the store, so after the saved snapshot is lost it saves
// channels alone, and nothing else would load the guide before the scheduled
// guide refresh. startBackgroundGuideWarm limits retries to one per cooldown.
func (s *HTTPRoutesServer) startMissingGuideWarm(current cache.Snapshot, settings config.Settings) {
	if current.ProgramCount() > 0 || current.Health.EPGStatus == "loading" {
		return
	}
	_, _ = s.startBackgroundGuideWarm(settings)
}

func catalogRequestHasTightDeadline(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ok && time.Until(deadline) < 45*time.Second
}

func catalogSnapshotMatchesSettings(snapshot cache.Snapshot, settings config.Settings) bool {
	if len(snapshot.Catalog.Channels) == 0 {
		return false
	}
	return snapshot.Catalog.Source.Mode == modelSourceModeForSettings(settings) && snapshot.ConfigKey == config.CatalogCacheKey(settings)
}

func profileCatalogNeedsRefresh(snapshot cache.Snapshot, settings config.Settings) bool {
	if modelSourceModeForSettings(settings) != model.SourceModeDirectLogin {
		return false
	}
	access := snapshot.Catalog.Source.ProfileAccess
	return access == nil || access.Status == "unavailable"
}

func (s *HTTPRoutesServer) handleChannelRefresh(ctx context.Context, request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if request.GetMethod() != http.MethodPost {
		return textResponse(http.StatusMethodNotAllowed, "channel refresh requires POST"), nil
	}
	if s.coordinator == nil || s.settingsProvider == nil {
		return textResponse(http.StatusServiceUnavailable, "catalog sync is not available"), nil
	}

	settings := s.settingsProvider()
	if err := settings.Validate(); err != nil {
		s.store.RecordFailure(time.Now().Unix(), err.Error())
		return textResponse(http.StatusBadRequest, err.Error()), nil
	}
	_, started := s.coordinator.Start(RefreshChannels, settings)
	status := http.StatusAccepted
	if !started {
		status = http.StatusOK
	}
	return s.respondJSON(status, s.buildAppPayload(request))
}

func (s *HTTPRoutesServer) startBackgroundProfileWarm(snapshot cache.Snapshot, settings config.Settings) bool {
	if s.coordinator == nil || !profileCatalogNeedsRefresh(snapshot, settings) {
		return false
	}

	now := time.Now().Unix()
	s.refreshMu.Lock()
	if s.profileWarmLastUnix > 0 && now-s.profileWarmLastUnix < 300 {
		s.refreshMu.Unlock()
		return false
	}
	s.profileWarmLastUnix = now
	s.refreshMu.Unlock()

	_, started := s.coordinator.Start(RefreshChannels, settings)
	return started
}

func modelSourceModeForSettings(settings config.Settings) model.SourceMode {
	switch settings.EffectiveSourceMode() {
	case config.SourceModeAPIKey:
		return model.SourceModeDirectLogin
	case config.SourceModeXtream:
		return model.SourceModeXtream
	case config.SourceModeM3UXMLTV:
		return model.SourceModeM3UXMLTV
	default:
		return model.SourceModeDirectLogin
	}
}

func (s *HTTPRoutesServer) handleRefresh(ctx context.Context, request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if request.GetMethod() != http.MethodPost {
		return textResponse(http.StatusMethodNotAllowed, "refresh requires POST"), nil
	}
	if !requestIsAdmin(request) {
		return adminRequiredResponse("forcing a catalog refresh")
	}
	if s.coordinator == nil || s.settingsProvider == nil {
		return textResponse(http.StatusServiceUnavailable, "catalog sync is not available"), nil
	}

	s.hydrateMu.Lock()
	defer s.hydrateMu.Unlock()

	settings := s.settingsProvider()
	if err := settings.Validate(); err != nil {
		s.store.RecordFailure(time.Now().Unix(), err.Error())
		return textResponse(http.StatusBadRequest, err.Error()), nil
	}
	started := s.startBackgroundRefresh(settings)
	status := http.StatusAccepted
	if !started {
		status = http.StatusOK
	}
	return s.respondJSON(status, s.buildAppPayload(request))
}

func (s *HTTPRoutesServer) handleGuidePing(ctx context.Context, request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if request.GetMethod() != http.MethodPost {
		return textResponse(http.StatusMethodNotAllowed, "guide ping requires POST"), nil
	}
	if s.coordinator == nil || s.settingsProvider == nil {
		return textResponse(http.StatusServiceUnavailable, "catalog sync is not available"), nil
	}

	var payload guidePingRequest
	if len(request.GetBody()) > 0 {
		if err := json.Unmarshal(request.GetBody(), &payload); err != nil {
			return textResponse(http.StatusBadRequest, "invalid guide ping payload"), nil
		}
	}

	s.ensureCatalogHydrated(ctx)
	channelIDs := normalizeChannelIDs(payload.ChannelIDs)
	nowUnix := time.Now().Unix()
	currentGuide, err := s.store.Current().ProgramQuery(ctx, channelIDs, nowUnix, nowUnix+1)
	if err != nil {
		return textResponse(http.StatusServiceUnavailable, "guide cache is temporarily unavailable"), nil
	}
	currentPrograms := currentProgramCountForChannels(currentGuide, channelIDs, nowUnix)
	if len(channelIDs) == 0 || currentPrograms >= len(channelIDs) {
		return s.respondJSON(http.StatusOK, GuidePingPayload{Status: "fresh", CheckedChannels: len(channelIDs), CurrentPrograms: currentPrograms})
	}

	settings := s.settingsProvider()
	if err := settings.Validate(); err != nil {
		s.store.RecordFailure(time.Now().Unix(), err.Error())
		return textResponse(http.StatusBadRequest, err.Error()), nil
	}
	started, status := s.startBackgroundGuideWarm(settings)
	responseStatus := http.StatusOK
	if started {
		responseStatus = http.StatusAccepted
	}
	return s.respondJSON(responseStatus, GuidePingPayload{
		Status:          status,
		CheckedChannels: len(channelIDs),
		CurrentPrograms: currentPrograms,
		Refreshing:      started,
	})
}

func (s *HTTPRoutesServer) startBackgroundRefresh(settings config.Settings) bool {
	if s.coordinator == nil {
		return false
	}
	s.store.MarkEPGLoading()
	_, started := s.coordinator.Start(RefreshForce, settings)
	return started
}

func (s *HTTPRoutesServer) startBackgroundGuideWarm(settings config.Settings) (bool, string) {
	if s.coordinator == nil {
		return false, "unavailable"
	}

	now := time.Now().Unix()
	s.refreshMu.Lock()
	if s.guideWarmLastUnix > 0 && now-s.guideWarmLastUnix < 300 {
		s.refreshMu.Unlock()
		return false, "cooldown"
	}
	s.guideWarmLastUnix = now
	s.refreshMu.Unlock()

	s.store.MarkEPGLoading()
	_, started := s.coordinator.Start(RefreshGuide, settings)
	if !started {
		return false, "refreshing"
	}
	return true, "refreshing"
}

func (s *HTTPRoutesServer) buildAppPayload(request *pluginv1.HandleHTTPRequest) AppPayload {
	snapshot := s.store.Current()
	return AppPayload{
		IsAdmin:      requestIsAdmin(request),
		Status:       s.healthPayload(),
		Source:       snapshot.Catalog.Source,
		Channels:     publicChannels(snapshot.Catalog.Channels, s.hlsBufferSeconds()),
		Categories:   liveCategories(snapshot),
		Capabilities: s.appCapabilities(snapshot.Catalog.Source.Mode),
	}
}

func (s *HTTPRoutesServer) healthPayload() HealthPayload {
	payload := BuildHealthPayload(s.store.Current())
	if s.coordinator != nil {
		payload.Refresh = s.coordinator.Status()
	} else {
		payload.Refresh = RefreshJob{State: RefreshIdle}
	}
	return payload
}

func (s *HTTPRoutesServer) channelsPayload() ChannelsPayload {
	snapshot := s.store.Current()
	return ChannelsPayload{
		SourceName: snapshot.Catalog.Source.Name,
		Channels:   publicChannels(snapshot.Catalog.Channels, s.hlsBufferSeconds()),
		Categories: liveCategories(snapshot),
		Profiles:   append([]model.ChannelProfile(nil), snapshot.Catalog.Source.Profiles...),
	}
}

func (s *HTTPRoutesServer) categoriesPayload() map[string][]model.Category {
	snapshot := s.store.Current()
	return map[string][]model.Category{
		"live":   liveCategories(snapshot),
		"vod":    snapshot.Catalog.Content.VODCategories,
		"series": snapshot.Catalog.Content.SeriesCategories,
	}
}

func (s *HTTPRoutesServer) vodPayload() ContentPayload {
	snapshot := s.store.Current()
	if snapshot.Catalog.Source.Mode == model.SourceModeM3UXMLTV {
		return ContentPayload{Available: false, Reason: "M3U/XMLTV mode only exposes Live TV and guide data.", Items: []model.VODItem{}}
	}
	return ContentPayload{
		Available:  len(snapshot.Catalog.Content.VODItems) > 0,
		Categories: snapshot.Catalog.Content.VODCategories,
		Items:      publicVODItems(snapshot.Catalog.Content.VODItems),
	}
}

func publicChannels(channels []model.Channel, hlsBufferSeconds int) []PublicChannel {
	result := make([]PublicChannel, 0, len(channels))
	for _, channel := range channels {
		streamFormat := publicStreamFormat(channel.StreamURL)
		channelHLSBufferSeconds := 0
		if streamFormat == "hls" {
			channelHLSBufferSeconds = hlsBufferSeconds
		}
		result = append(result, PublicChannel{
			ID:               channel.ID,
			SourceID:         channel.SourceID,
			Name:             channel.Name,
			Number:           channel.Number,
			GuideID:          channel.GuideID,
			LogoURL:          channel.LogoURL,
			CategoryID:       channel.CategoryID,
			CategoryName:     channel.CategoryName,
			ProfileIDs:       append([]string(nil), channel.ProfileIDs...),
			StreamFormat:     streamFormat,
			HLSBufferSeconds: channelHLSBufferSeconds,
		})
	}
	return result
}

func publicStreamFormat(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	path := strings.ToLower(parsed.Path)
	if strings.HasSuffix(path, ".m3u8") || strings.Contains(path, "/proxy/hls/") {
		return "hls"
	}
	if strings.HasSuffix(path, ".ts") || strings.Contains(path, "/proxy/ts/") {
		return "mpegts"
	}
	return ""
}

func publicVODItems(items []model.VODItem) []PublicVODItem {
	result := make([]PublicVODItem, 0, len(items))
	for _, item := range items {
		result = append(result, PublicVODItem{
			ID:          item.ID,
			Name:        item.Name,
			CategoryID:  item.CategoryID,
			PosterURL:   item.PosterURL,
			Rating:      item.Rating,
			Added:       item.Added,
			Container:   item.Container,
			Description: item.Description,
		})
	}
	return result
}

func (s *HTTPRoutesServer) seriesPayload() ContentPayload {
	snapshot := s.store.Current()
	if snapshot.Catalog.Source.Mode == model.SourceModeM3UXMLTV {
		return ContentPayload{Available: false, Reason: "M3U/XMLTV mode only exposes Live TV and guide data.", Items: []model.SeriesItem{}}
	}
	return ContentPayload{
		Available:  len(snapshot.Catalog.Content.SeriesItems) > 0,
		Categories: snapshot.Catalog.Content.SeriesCategories,
		Items:      snapshot.Catalog.Content.SeriesItems,
	}
}

func (s *HTTPRoutesServer) handleRecordings(ctx context.Context) (*pluginv1.HandleHTTPResponse, error) {
	if !s.recordingsEnabled() {
		return s.respondJSON(http.StatusOK, RecordingsPayload{Available: false, Reason: recordingsUnavailableReason(s), Items: []json.RawMessage{}})
	}
	client, err := s.dispatcharrClient()
	if err != nil {
		return s.respondJSON(http.StatusOK, RecordingsPayload{Available: false, Reason: err.Error(), Items: []json.RawMessage{}})
	}
	recordings, err := client.Recordings(ctx)
	if err != nil {
		return s.respondJSON(http.StatusBadGateway, RecordingsPayload{Available: false, Reason: err.Error(), Items: []json.RawMessage{}})
	}
	return s.respondJSON(http.StatusOK, RecordingsPayload{Available: true, Items: enrichRecordings(client, recordings)})
}

func (s *HTTPRoutesServer) handleRecordingCapability(ctx context.Context) (*pluginv1.HandleHTTPResponse, error) {
	if !s.recordingsEnabled() {
		return s.respondJSON(http.StatusOK, RecordingCapabilityPayload{
			Reason: recordingsUnavailableReason(s),
		})
	}
	if s.settingsProvider == nil {
		return s.respondJSON(http.StatusOK, RecordingCapabilityPayload{
			Available: true,
			Reason:    "Unable to verify Dispatcharr recording permissions.",
		})
	}
	client, err := s.dispatcharrClient()
	if err != nil {
		return s.respondJSON(http.StatusOK, RecordingCapabilityPayload{
			Available: true,
			Reason:    "Unable to verify Dispatcharr recording permissions.",
		})
	}
	user, err := client.CurrentUser(ctx)
	if err != nil {
		return s.respondJSON(http.StatusOK, RecordingCapabilityPayload{
			Available: true,
			Reason:    "Unable to verify Dispatcharr recording permissions.",
		})
	}
	if user.UserLevel < 10 {
		return s.respondJSON(http.StatusOK, RecordingCapabilityPayload{
			Available: true,
			Reason:    "Scheduling requires a Dispatcharr admin account or Admin API Key.",
		})
	}
	return s.respondJSON(http.StatusOK, RecordingCapabilityPayload{Available: true, CanSchedule: true, CanStop: true, CanDelete: true})
}

func (s *HTTPRoutesServer) handleScheduleRecording(ctx context.Context, request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if !s.recordingsEnabled() {
		return textResponse(http.StatusConflict, recordingsUnavailableReason(s)), nil
	}
	var payload scheduleRecordingRequest
	if err := json.Unmarshal(request.GetBody(), &payload); err != nil {
		return textResponse(http.StatusBadRequest, "invalid recording payload"), nil
	}
	if strings.TrimSpace(payload.ChannelID) == "" {
		return textResponse(http.StatusBadRequest, "missing channel id"), nil
	}
	if payload.EndUnix <= payload.StartUnix || payload.EndUnix <= 0 {
		return textResponse(http.StatusBadRequest, "invalid recording window"), nil
	}
	if payload.StartUnix <= 0 {
		return textResponse(http.StatusBadRequest, "missing recording start"), nil
	}
	channel, ok := s.channelByID(payload.ChannelID)
	if !ok {
		return textResponse(http.StatusNotFound, "channel not found"), nil
	}
	client, err := s.dispatcharrClient()
	if err != nil {
		return s.respondJSON(http.StatusOK, RecordingsPayload{Available: false, Reason: err.Error(), Items: []json.RawMessage{}})
	}
	dispatcharrChannelID, err := s.dispatcharrChannelID(ctx, client, channel)
	if err != nil {
		return textResponse(http.StatusBadGateway, err.Error()), nil
	}
	title := strings.TrimSpace(payload.Title)
	if title == "" {
		title = channel.Name
	}
	startUnix, endUnix := paddedRecordingWindow(payload.StartUnix, payload.EndUnix, s.recordingPrePadMinutes(), s.recordingPostPadMinutes())
	start := time.Unix(startUnix, 0).UTC()
	end := time.Unix(endUnix, 0).UTC()
	custom := map[string]any{
		"title":        title,
		"description":  strings.TrimSpace(payload.Description),
		"channel_name": channel.Name,
		"source":       "silo.attmonk.dispatcharr",
		"program_id":   strings.TrimSpace(payload.ProgramID),
	}
	if s.recordingComskipEnabled() {
		custom["comskip"] = true
	}
	recording, err := client.CreateRecording(ctx, map[string]any{
		"channel":           dispatcharrChannelID,
		"start_time":        start.Format(time.RFC3339),
		"end_time":          end.Format(time.RFC3339),
		"custom_properties": custom,
	})
	if err != nil {
		return scheduleRecordingErrorResponse(err), nil
	}
	return s.respondJSON(http.StatusOK, map[string]any{"ok": true, "recording": enrichRecording(client, recording)})
}

func (s *HTTPRoutesServer) handleStopRecording(ctx context.Context, request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if !requestIsAdmin(request) {
		return adminRequiredResponse("stopping a recording")
	}
	if !s.recordingsEnabled() {
		return textResponse(http.StatusConflict, recordingsUnavailableReason(s)), nil
	}
	id, err := recordingActionID(request)
	if err != nil {
		return textResponse(http.StatusBadRequest, err.Error()), nil
	}
	client, err := s.dispatcharrClient()
	if err != nil {
		return textResponse(http.StatusBadGateway, err.Error()), nil
	}
	recording, err := client.StopRecording(ctx, id)
	if err != nil {
		return scheduleRecordingErrorResponse(err), nil
	}
	return s.respondJSON(http.StatusOK, map[string]any{"ok": true, "recording": enrichRecording(client, recording)})
}

func (s *HTTPRoutesServer) handleDeleteRecording(ctx context.Context, request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if !requestIsAdmin(request) {
		return adminRequiredResponse("deleting a recording")
	}
	if !s.recordingsEnabled() {
		return textResponse(http.StatusConflict, recordingsUnavailableReason(s)), nil
	}
	id, err := recordingActionID(request)
	if err != nil {
		return textResponse(http.StatusBadRequest, err.Error()), nil
	}
	client, err := s.dispatcharrClient()
	if err != nil {
		return textResponse(http.StatusBadGateway, err.Error()), nil
	}
	if err := client.DeleteRecording(ctx, id); err != nil {
		return scheduleRecordingErrorResponse(err), nil
	}
	return s.respondJSON(http.StatusOK, map[string]any{"ok": true})
}

func recordingActionID(request *pluginv1.HandleHTTPRequest) (string, error) {
	var payload recordingActionRequest
	if err := json.Unmarshal(request.GetBody(), &payload); err != nil {
		return "", fmt.Errorf("invalid recording payload")
	}
	id := strings.TrimSpace(payload.ID)
	if id == "" {
		return "", fmt.Errorf("missing recording id")
	}
	return id, nil
}

func paddedRecordingWindow(startUnix, endUnix int64, prePadMinutes, postPadMinutes int) (int64, int64) {
	if startUnix > 0 {
		startUnix -= int64(prePadMinutes) * 60
	}
	if endUnix > 0 {
		endUnix += int64(postPadMinutes) * 60
	}
	if endUnix <= startUnix {
		endUnix = startUnix + 60
	}
	return startUnix, endUnix
}

func (s *HTTPRoutesServer) recordingPrePadMinutes() int {
	return adminIntSetting(s.normalizedAdminSettings()["recordingPrePadMinutes"], 0, 0, 60)
}

func (s *HTTPRoutesServer) recordingPostPadMinutes() int {
	return adminIntSetting(s.normalizedAdminSettings()["recordingPostPadMinutes"], 0, 0, 60)
}

func adminIntSetting(value any, fallback, minimum, maximum int) int {
	minutes := fallback
	switch typed := value.(type) {
	case int:
		minutes = typed
	case int64:
		minutes = int(typed)
	case float64:
		minutes = int(typed)
	}
	if minutes < minimum {
		return minimum
	}
	if minutes > maximum {
		return maximum
	}
	return minutes
}

func (s *HTTPRoutesServer) recordingComskipEnabled() bool {
	return s.adminFlag("recordingComskipEnabled", false)
}

func scheduleRecordingErrorResponse(err error) *pluginv1.HandleHTTPResponse {
	message := err.Error()
	lower := strings.ToLower(message)
	if strings.Contains(lower, "unexpected status 401") ||
		strings.Contains(lower, "unexpected status 403") ||
		strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "permission") {
		return textResponse(http.StatusForbidden, "Dispatcharr requires an admin account or API key to schedule recordings.")
	}
	return textResponse(http.StatusBadGateway, message)
}

func (s *HTTPRoutesServer) handlePreferences(request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	return userStateUnavailableResponse(), nil
}

func (s *HTTPRoutesServer) handleAdminSettings(ctx context.Context, request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if request.GetMethod() == http.MethodPost && !s.adminSettingsAuthorized(request) {
		return textResponse(http.StatusForbidden, "Silo administrator access is required"), nil
	}
	if request.GetMethod() != http.MethodPost {
		if s.adminStorage != nil {
			saved, ok, err := s.adminStorage.Load()
			if err != nil {
				log.Printf("dispatcharr: load admin settings file failed: %v", err)
				return textResponse(http.StatusInternalServerError, "could not load admin settings"), nil
			}
			if ok {
				s.store.SetAdminSettings(saved)
				return s.respondAdminSettings(request, saved)
			}
		}
		if s.store.HasAdminSettings() {
			return s.respondAdminSettings(request, s.store.AdminSettings())
		}
		if s.settingsProvider != nil {
			if configured := s.settingsProvider().AdminSettings; len(configured) > 0 {
				return s.respondAdminSettings(request, configured)
			}
		}
		return s.respondAdminSettings(request, s.store.AdminSettings())
	}
	var payload map[string]any
	if err := json.Unmarshal(request.GetBody(), &payload); err != nil {
		return textResponse(http.StatusBadRequest, "invalid admin settings payload"), nil
	}
	normalized := normalizeAdminSettingsPayload(payload)
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return textResponse(http.StatusBadRequest, "invalid admin settings payload"), nil
	}
	if s.adminStorage != nil {
		if err := s.adminStorage.Save(encoded); err != nil {
			log.Printf("dispatcharr: save admin settings file failed: %v", err)
			return textResponse(http.StatusInternalServerError, "could not save admin settings"), nil
		}
	}
	persistCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.persistAdminSettings(persistCtx, normalized); err != nil {
		log.Printf("dispatcharr: persist admin plugin settings failed: %v", err)
		return textResponse(http.StatusBadGateway, "could not save plugin settings"), nil
	}
	saved := s.store.SetAdminSettings(encoded)
	s.sportsPreparedMu.Lock()
	s.sportsPrepared.ExpiresAfter = time.Time{}
	s.sportsPreparedMu.Unlock()
	s.timeShiftConfig()
	return s.respondJSON(http.StatusOK, json.RawMessage(saved))
}

func (s *HTTPRoutesServer) handleAdminConnection(ctx context.Context, request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if !s.adminSettingsAuthorized(request) {
		return textResponse(http.StatusForbidden, "Silo administrator access is required"), nil
	}
	if request.GetMethod() == http.MethodGet {
		connection, origin, err := s.currentConnection()
		if err != nil {
			log.Printf("dispatcharr: load connection settings failed: %v", err)
			return textResponse(http.StatusInternalServerError, "could not load connection settings"), nil
		}
		return s.respondJSON(http.StatusOK, publicAdminConnection(connection, origin))
	}
	if request.GetMethod() != http.MethodPost {
		return textResponse(http.StatusMethodNotAllowed, "connection manager requires GET or POST"), nil
	}

	var payload adminConnectionPayload
	if err := json.Unmarshal(request.GetBody(), &payload); err != nil {
		return s.respondAdminConnectionError(http.StatusBadRequest, simpleAdminError(adminCodeInvalidPayload, "The connection details couldn't be read."))
	}
	current, _, err := s.currentConnection()
	if err != nil {
		return s.respondAdminConnectionError(http.StatusInternalServerError, simpleAdminError(adminCodeSettingsUnavailable, "Could not load the saved connection."))
	}
	candidate := connectionFromAdminPayload(payload, current)
	candidate, err = config.NormalizeConnection(candidate)
	if err != nil {
		return s.respondAdminConnectionError(http.StatusBadRequest, classifyAdminValidationError(err))
	}
	if body, bad := validateAdminConnectionURLs(candidate); bad {
		return s.respondAdminConnectionError(http.StatusBadRequest, body)
	}

	if strings.EqualFold(strings.TrimSpace(payload.Action), "test") {
		testCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if s.connectionTester == nil {
			return s.respondAdminConnectionError(http.StatusServiceUnavailable, simpleAdminError(adminCodeTestUnavailable, "Connection testing is unavailable."))
		}
		if err := s.connectionTester(testCtx, candidate); err != nil {
			status, body := classifyConnectionTestError(candidate.SourceMode, err)
			return s.respondAdminConnectionError(status, body)
		}
		response := publicAdminConnection(candidate, "draft")
		return s.respondJSON(http.StatusOK, map[string]any{"ok": true, "connection": response})
	}

	if s.connectionStorage == nil {
		return s.respondAdminConnectionError(http.StatusServiceUnavailable, simpleAdminError(adminCodeStorageMissing, "Connection storage is unavailable."))
	}
	if err := s.connectionStorage.Save(candidate); err != nil {
		log.Printf("dispatcharr: save connection settings failed: %v", err)
		return s.respondAdminConnectionError(http.StatusInternalServerError, simpleAdminError(adminCodeSaveFailed, "Could not save the connection settings."))
	}
	if s.coordinator != nil {
		settings := config.Settings{LiveTVEnabled: true, ChannelRefreshH: config.DefaultChannelRefreshHours, EPGRefreshH: config.DefaultEPGRefreshHours}
		candidate.Apply(&settings)
		s.coordinator.Start(RefreshForce, settings)
	}
	return s.respondJSON(http.StatusOK, map[string]any{"ok": true, "connection": publicAdminConnection(candidate, "plugin")})
}

func (s *HTTPRoutesServer) currentConnection() (config.ConnectionSettings, string, error) {
	if s.connectionStorage != nil {
		connection, ok, err := s.connectionStorage.Load()
		if err != nil {
			return config.ConnectionSettings{}, "", err
		}
		if ok {
			return connection, "plugin", nil
		}
	}
	if s.settingsProvider != nil {
		return config.ConnectionFromSettings(s.settingsProvider()), "silo", nil
	}
	return config.ConnectionSettings{SourceMode: config.SourceModeDirectLogin}, "empty", nil
}

func publicAdminConnection(connection config.ConnectionSettings, origin string) adminConnectionPayload {
	payload := adminConnectionPayload{
		SourceMode:      connection.SourceMode,
		ChannelProfile:  connection.ChannelProfile,
		ChannelProfiles: append([]string(nil), connection.ChannelProfiles...),
		ChannelGroups:   append([]string(nil), connection.ChannelGroups...),
		Origin:          origin,
	}
	switch connection.SourceMode {
	case config.SourceModeXtream:
		payload.BaseURL = connection.XtreamBaseURL
		payload.Username = connection.XtreamUsername
		payload.SecretConfigured = strings.TrimSpace(connection.XtreamPassword) != ""
	case config.SourceModeM3UXMLTV:
		payload.SecretConfigured = false
		payload.M3UConfigured = strings.TrimSpace(connection.M3UURL) != ""
		payload.EPGXMLConfigured = strings.TrimSpace(connection.EPGXMLURL) != ""
	case config.SourceModeAPIKey:
		payload.BaseURL = connection.DispatcharrURL
		payload.SecretConfigured = strings.TrimSpace(connection.DispatcharrAPIKey) != ""
	default:
		payload.SourceMode = config.SourceModeDirectLogin
		payload.BaseURL = connection.DispatcharrURL
		payload.Username = connection.DispatcharrUser
		payload.SecretConfigured = strings.TrimSpace(connection.DispatcharrPass) != ""
	}
	_, err := config.NormalizeConnection(connection)
	payload.Configured = err == nil
	return payload
}

func connectionFromAdminPayload(payload adminConnectionPayload, current config.ConnectionSettings) config.ConnectionSettings {
	sameMode := payload.SourceMode == current.SourceMode
	candidate := config.ConnectionSettings{
		SourceMode:      payload.SourceMode,
		ChannelProfile:  payload.ChannelProfile,
		ChannelProfiles: append([]string(nil), payload.ChannelProfiles...),
		ChannelGroups:   append([]string(nil), payload.ChannelGroups...),
	}
	switch payload.SourceMode {
	case config.SourceModeAPIKey:
		candidate.DispatcharrURL = payload.BaseURL
		if strings.TrimSpace(payload.APIKey) != "" {
			candidate.DispatcharrAPIKey = payload.APIKey
		} else if sameMode && strings.TrimRight(strings.TrimSpace(payload.BaseURL), "/") == strings.TrimRight(strings.TrimSpace(current.DispatcharrURL), "/") {
			candidate.DispatcharrAPIKey = current.DispatcharrAPIKey
		}
	case config.SourceModeXtream:
		candidate.XtreamBaseURL = payload.BaseURL
		candidate.XtreamUsername = payload.Username
		if strings.TrimSpace(payload.Password) != "" {
			candidate.XtreamPassword = payload.Password
		} else if sameMode && strings.TrimRight(strings.TrimSpace(payload.BaseURL), "/") == strings.TrimRight(strings.TrimSpace(current.XtreamBaseURL), "/") && strings.TrimSpace(payload.Username) == strings.TrimSpace(current.XtreamUsername) {
			candidate.XtreamPassword = current.XtreamPassword
		}
	case config.SourceModeM3UXMLTV:
		if strings.TrimSpace(payload.M3UURL) != "" {
			candidate.M3UURL = payload.M3UURL
		} else if sameMode {
			candidate.M3UURL = current.M3UURL
		}
		if strings.TrimSpace(payload.EPGXMLURL) != "" {
			candidate.EPGXMLURL = payload.EPGXMLURL
		} else if sameMode {
			candidate.EPGXMLURL = current.EPGXMLURL
		}
	default:
		candidate.SourceMode = config.SourceModeDirectLogin
		candidate.DispatcharrURL = payload.BaseURL
		candidate.DispatcharrUser = payload.Username
		if strings.TrimSpace(payload.Password) != "" {
			candidate.DispatcharrPass = payload.Password
		} else if sameMode && strings.TrimRight(strings.TrimSpace(payload.BaseURL), "/") == strings.TrimRight(strings.TrimSpace(current.DispatcharrURL), "/") && strings.TrimSpace(payload.Username) == strings.TrimSpace(current.DispatcharrUser) {
			candidate.DispatcharrPass = current.DispatcharrPass
		}
	}
	return candidate
}

// CheckConnection probes a source without saving it or refreshing its catalog.
func CheckConnection(ctx context.Context, connection config.ConnectionSettings) error {
	switch connection.SourceMode {
	case config.SourceModeDirectLogin:
		return dispatcharr.NewLoginClient(connection.DispatcharrURL, connection.DispatcharrUser, connection.DispatcharrPass).TestConnection(ctx)
	case config.SourceModeAPIKey:
		return dispatcharr.NewAPIKeyClient(connection.DispatcharrURL, connection.DispatcharrAPIKey).TestConnection(ctx)
	case config.SourceModeXtream:
		return xtream.NewClient(connection.XtreamBaseURL, connection.XtreamUsername, connection.XtreamPassword).TestConnection(ctx)
	case config.SourceModeM3UXMLTV:
		// The admin just typed these URLs, so their hosts may be on the LAN;
		// a redirect to any other private address is still refused.
		hosts := app.URLHosts(connection.M3UURL, connection.EPGXMLURL)
		if err := testConnectionURL(ctx, connection.M3UURL, hosts); err != nil {
			return &connectionFieldError{field: config.FieldM3UURL, err: fmt.Errorf("M3U: %w", err)}
		}
		if err := testConnectionURL(ctx, connection.EPGXMLURL, hosts); err != nil {
			return &connectionFieldError{field: config.FieldEPGXMLURL, err: fmt.Errorf("XMLTV: %w", err)}
		}
		return nil
	default:
		return fmt.Errorf("unsupported source mode")
	}
}

func testConnectionURL(ctx context.Context, target string, allowedHosts []string) error {
	// Connection URLs can embed credentials (Xtream username/password in the
	// path or query), so url.Error values are redacted before they reach the
	// admin UI or logs.
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return app.SourceFetchError(err)
	}
	request.Header.Set("Range", "bytes=0-0")
	response, err := app.NewSourceClient(12*time.Second, allowedHosts...).Do(request)
	if err != nil {
		return app.SourceFetchError(err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 400 {
		return httpstatus.New(response, fmt.Sprintf("unexpected status %d", response.StatusCode))
	}
	return nil
}

func (s *HTTPRoutesServer) respondAdminSettings(request *pluginv1.HandleHTTPRequest, settings json.RawMessage) (*pluginv1.HandleHTTPResponse, error) {
	if s.adminSettingsAuthorized(request) {
		return s.respondJSON(http.StatusOK, settings)
	}
	var public map[string]any
	if err := json.Unmarshal(settings, &public); err != nil {
		return textResponse(http.StatusInternalServerError, "invalid saved admin settings"), nil
	}
	public["ecmEnabled"] = false
	public["ecmURL"] = ""
	return s.respondJSON(http.StatusOK, public)
}

func (s *HTTPRoutesServer) adminSettingsAuthorized(request *pluginv1.HandleHTTPRequest) bool {
	return requestIsAdmin(request)
}

// requestIsAdmin reports whether the Silo host identified the caller as an
// admin. X-Silo-User-Role is trustworthy: the host's plugin HTTP proxy only
// forwards an allowlist of client headers (accept, content-type, range, ...)
// and stamps the X-Silo-User-* identity headers itself after authenticating
// the session, so a browser cannot inject or override this value.
func requestIsAdmin(request *pluginv1.HandleHTTPRequest) bool {
	return strings.EqualFold(strings.TrimSpace(headerValue(request.GetHeaders(), "x-silo-user-role")), "admin")
}

// adminRequiredResponse is the JSON 403 returned when a non-admin calls an
// admin-only action (force refresh, stopping or deleting recordings).
func adminRequiredResponse(action string) (*pluginv1.HandleHTTPResponse, error) {
	body, err := json.Marshal(map[string]any{
		"ok":      false,
		"error":   "admin_required",
		"message": "Only Silo admins can perform this action: " + action + ".",
	})
	if err != nil {
		return nil, err
	}
	return &pluginv1.HandleHTTPResponse{
		StatusCode: http.StatusForbidden,
		Headers: map[string]string{
			"cache-control": "no-store",
			"content-type":  "application/json",
		},
		Body: body,
	}, nil
}

func headerValue(headers map[string]string, key string) string {
	for name, value := range headers {
		if strings.EqualFold(name, key) {
			return value
		}
	}
	return ""
}

func (s *HTTPRoutesServer) persistAdminSettings(ctx context.Context, payload map[string]any) error {
	if s.adminPersister == nil {
		return nil
	}
	return s.adminPersister(ctx, payload)
}

func (s *HTTPRoutesServer) handleFavorite(request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	return userStateUnavailableResponse(), nil
}

func (s *HTTPRoutesServer) handleHiddenCategory(request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	return userStateUnavailableResponse(), nil
}

func (s *HTTPRoutesServer) handlePlaybackSettings(request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	return userStateUnavailableResponse(), nil
}

func userStateUnavailableResponse() *pluginv1.HandleHTTPResponse {
	return textResponse(http.StatusGone, "user state is stored in the Silo user profile")
}

func (s *HTTPRoutesServer) handleWatchStart(request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if request.GetMethod() != http.MethodPost {
		return textResponse(http.StatusMethodNotAllowed, "method not allowed"), nil
	}
	var payload watchRequest
	if err := json.Unmarshal(request.GetBody(), &payload); err != nil {
		return textResponse(http.StatusBadRequest, "invalid watch payload"), nil
	}
	if strings.TrimSpace(payload.ItemID) == "" {
		return textResponse(http.StatusBadRequest, "missing itemId"), nil
	}
	if strings.TrimSpace(payload.ItemKind) == "" {
		payload.ItemKind = "channel"
	}
	session := s.store.StartWatch(payload.ItemKind, payload.ItemID, payload.ItemName)
	return s.respondJSON(http.StatusOK, map[string]any{"session": session})
}

func (s *HTTPRoutesServer) handleWatchHeartbeat(request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if request.GetMethod() != http.MethodPost {
		return textResponse(http.StatusMethodNotAllowed, "method not allowed"), nil
	}
	var payload watchRequest
	if err := json.Unmarshal(request.GetBody(), &payload); err != nil {
		return textResponse(http.StatusBadRequest, "invalid watch payload"), nil
	}
	session, ok := s.store.HeartbeatWatch(payload.SessionID)
	if !ok {
		return textResponse(http.StatusNotFound, "watch session not found"), nil
	}
	return s.respondJSON(http.StatusOK, map[string]any{"session": session})
}

func (s *HTTPRoutesServer) handleWatchStop(request *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if request.GetMethod() != http.MethodPost {
		return textResponse(http.StatusMethodNotAllowed, "method not allowed"), nil
	}
	var payload watchRequest
	if err := json.Unmarshal(request.GetBody(), &payload); err != nil {
		return textResponse(http.StatusBadRequest, "invalid watch payload"), nil
	}
	session, ok := s.store.StopWatch(payload.SessionID, payload.Reason)
	if !ok {
		return textResponse(http.StatusNotFound, "watch session not found"), nil
	}
	return s.respondJSON(http.StatusOK, map[string]any{"session": session})
}

func (s *HTTPRoutesServer) respondJSON(status int, value any) (*pluginv1.HandleHTTPResponse, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return &pluginv1.HandleHTTPResponse{
		StatusCode: int32(status),
		Headers: map[string]string{
			"cache-control": "no-store",
			"content-type":  "application/json",
		},
		Body: payload,
	}, nil
}

func playerLibraryAssetResponse(path string) (*pluginv1.HandleHTTPResponse, error) {
	payload, err := playerAssets.ReadFile(path)
	if err != nil {
		return textResponse(http.StatusNotFound, "asset not found"), nil
	}
	return &pluginv1.HandleHTTPResponse{
		StatusCode: http.StatusOK,
		Headers: map[string]string{
			"cache-control": "public, max-age=31536000, immutable",
			"content-type":  "application/javascript; charset=utf-8",
		},
		Body: payload,
	}, nil
}

func playerUIAssetResponse(path string, contentType string) (*pluginv1.HandleHTTPResponse, error) {
	payload, err := playerUIAssets.ReadFile(path)
	if err != nil {
		return textResponse(http.StatusNotFound, "asset not found"), nil
	}
	return &pluginv1.HandleHTTPResponse{
		StatusCode: http.StatusOK,
		Headers: map[string]string{
			"cache-control": "public, max-age=31536000, immutable",
			"content-type":  contentType,
		},
		Body: payload,
	}, nil
}

func (s *HTTPRoutesServer) playerPageHTML(request *pluginv1.HandleHTTPRequest) string {
	body := strings.Replace(playerPageHTMLTemplate, "__SILO_THEME__", html.EscapeString(sanitizeThemeSlug(queryValue(request, "theme"))), 1)
	assetPrefix := "assets"
	if request.GetPath() == "/dispatcharr" {
		assetPrefix = "dispatcharr/assets"
	}
	body = strings.ReplaceAll(body, "__ASSET_PREFIX__", assetPrefix)
	body = strings.ReplaceAll(body, "__ASSET_VERSION__", pluginAssetVersion())
	body = s.applyUserNavTemplate(body, request.GetPath() == "/dispatcharr/sports" && s.sportsFeatureEnabled())
	if request.GetPath() == "/dispatcharr/admin" {
		body = strings.Replace(body, "</body>", adminLicenseNoticesHTML()+"</body>", 1)
		body = removeTemplateBlock(body, "<!-- USER_NAV_START -->", "<!-- USER_NAV_END -->")
		body = replaceTemplateBlock(body, "<!-- USER_TOPBAR_START -->", "<!-- USER_TOPBAR_END -->", adminTopbarHTML())
		body = strings.ReplaceAll(body, "__APP_TITLE__", "Dispatcharr Admin")
		return strings.Replace(body, "__ROUTE_CLASS__", "is-admin", 1)
	}
	if request.GetPath() == "/dispatcharr/sports" && s.sportsFeatureEnabled() {
		body = strings.ReplaceAll(body, "__APP_TITLE__", "Sports")
		return strings.Replace(body, "__ROUTE_CLASS__", "is-sports-app", 1)
	}
	body = strings.ReplaceAll(body, "__APP_TITLE__", html.EscapeString(s.appDisplayName()))
	return strings.Replace(body, "__ROUTE_CLASS__", "", 1)
}

// applyUserNavTemplate decides tab labels and visibility on the server so the
// header does not change once the app data loads.
func (s *HTTPRoutesServer) applyUserNavTemplate(body string, sportsApp bool) string {
	browseView, browseLabel := "guide", "Guide"
	if asStringValue(s.normalizedAdminSettings()["sideMenuMode"]) == "channels" {
		browseView, browseLabel = "channels", "Channels"
	}
	hidden := func(hide bool) string {
		if hide {
			return " hidden"
		}
		return ""
	}
	body = strings.ReplaceAll(body, "__BROWSE_VIEW__", browseView)
	body = strings.ReplaceAll(body, "__BROWSE_LABEL__", browseLabel)
	body = strings.ReplaceAll(body, "__LIVE_TAB_HIDDEN__", hidden(sportsApp))
	body = strings.ReplaceAll(body, "__SPORTS_TAB_HIDDEN__", hidden(!sportsApp && (!s.sportsFeatureEnabled() || s.sportsAppEnabled())))
	return strings.ReplaceAll(body, "__RECORDINGS_TAB_HIDDEN__", hidden(sportsApp || !s.recordingsEnabled()))
}

func (s *HTTPRoutesServer) sportsAppEnabled() bool {
	return s.sportsFeatureEnabled() && s.adminFlag("separateSportsApp", false)
}

func (s *HTTPRoutesServer) appDisplayName() string {
	return asStringValue(s.normalizedAdminSettings()["appDisplayName"])
}

func (s *HTTPRoutesServer) hlsBufferSeconds() int {
	value := s.normalizedAdminSettings()["hlsBufferSeconds"]
	switch typed := value.(type) {
	case int:
		return typed
	case float64:
		return int(typed)
	default:
		return defaultHLSBufferSeconds
	}
}

func (s *HTTPRoutesServer) normalizedAdminSettings() map[string]any {
	var raw json.RawMessage
	if s.store != nil && s.store.HasAdminSettings() {
		raw = s.store.AdminSettings()
	} else {
		if s.adminStorage != nil {
			if saved, ok, err := s.adminStorage.Load(); err == nil && ok {
				raw = saved
				if s.store != nil {
					s.store.SetAdminSettings(saved)
				}
			}
		}
		if len(raw) == 0 && s.settingsProvider != nil {
			raw = s.settingsProvider().AdminSettings
		}
	}
	payload := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &payload)
	}
	return normalizeAdminSettingsPayload(payload)
}

func pluginAssetVersion() string {
	assetVersionOnce.Do(func() {
		hash := sha256.New()
		for _, asset := range []struct {
			fs   interface{ ReadFile(string) ([]byte, error) }
			path string
		}{
			{playerUIAssets, "ui/styles.css"},
			{playerUIAssets, "ui/lineup.js"},
			{playerUIAssets, "ui/sports_replays.js"},
			{playerUIAssets, "ui/sports_hub.js"},
			{playerUIAssets, "ui/app.js"},
			{playerUIAssets, "ui/guide.js"},
			{playerUIAssets, "ui/player.js"},
			{playerAssets, "assets/hls.min.js"},
			{playerAssets, "assets/mpegts.min.js"},
		} {
			if payload, err := asset.fs.ReadFile(asset.path); err == nil {
				_, _ = hash.Write(payload)
			}
		}
		assetVersionValue = hex.EncodeToString(hash.Sum(nil))[:16]
	})
	return assetVersionValue
}

func removeTemplateBlock(body string, startMarker string, endMarker string) string {
	return replaceTemplateBlock(body, startMarker, endMarker, "")
}

func replaceTemplateBlock(body string, startMarker string, endMarker string, replacement string) string {
	start := strings.Index(body, startMarker)
	if start < 0 {
		return body
	}
	end := strings.Index(body[start:], endMarker)
	if end < 0 {
		return body
	}
	end += start + len(endMarker)
	return body[:start] + replacement + body[end:]
}

func adminTopbarHTML() string {
	return `<aside class="admin-sidebar"><a class="admin-brand" href="/admin"><span class="admin-brand-mark"><i></i><i></i><i></i></span><strong>Silo</strong></a><div class="admin-sidebar-label">Dispatcharr</div><nav id="admin-tabs" class="admin-sidebar-nav" aria-label="Dispatcharr Admin sections"></nav><div class="admin-sidebar-spacer"></div><a class="admin-sidebar-link" href="../dispatcharr"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" aria-hidden="true"><path stroke-linecap="round" stroke-linejoin="round" d="M4.5 6.75A2.25 2.25 0 0 1 6.75 4.5h10.5A2.25 2.25 0 0 1 19.5 6.75v10.5a2.25 2.25 0 0 1-2.25 2.25H6.75a2.25 2.25 0 0 1-2.25-2.25V6.75Z"/><path stroke-linecap="round" stroke-linejoin="round" d="M9 9.25v5.5l5-2.75-5-2.75Z"/></svg><span>Open Live TV</span></a><a class="admin-sidebar-link" href="/admin"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" aria-hidden="true"><path stroke-linecap="round" stroke-linejoin="round" d="M15.75 19.5 8.25 12l7.5-7.5"/></svg><span>Back to Admin</span></a></aside><header class="admin-topbar"><div class="admin-identity"><div><h1>Dispatcharr</h1><p>Manage the Live TV source, guide behavior, and integrations.</p></div></div><div id="admin-actions" class="admin-actions"></div></header>`
}

func sanitizeThemeSlug(value string) string {
	value = strings.TrimSpace(strings.ToLower(value))
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return -1
	}, value)
}

func (s *HTTPRoutesServer) resolveStreamURL(channelID string) (string, error) {
	snapshot := s.store.Current()
	for _, channel := range snapshot.Catalog.Channels {
		if channel.ID != channelID {
			continue
		}
		if strings.TrimSpace(channel.StreamURL) != "" {
			return channel.StreamURL, nil
		}
		if strings.HasPrefix(channel.ID, "xtream:") && s.settingsProvider != nil {
			streamID, err := strconv.ParseInt(strings.TrimPrefix(channel.ID, "xtream:"), 10, 64)
			if err != nil {
				return "", fmt.Errorf("invalid xtream channel id")
			}
			settings := s.settingsProvider()
			baseURL, username, password := xtreamConnectionSettings(settings)
			client := xtream.NewClient(baseURL, username, password)
			streamURL := client.ResolveLiveStreamURL(streamID)
			if strings.TrimSpace(streamURL) == "" {
				return "", fmt.Errorf("unable to resolve stream url")
			}
			return streamURL, nil
		}
		return "", fmt.Errorf("stream url unavailable for channel")
	}
	return "", fmt.Errorf("channel not found")
}

func (s *HTTPRoutesServer) resolveVODStreamURL(_ context.Context, itemID string) (string, error) {
	snapshot := s.store.Current()
	for _, item := range snapshot.Catalog.Content.VODItems {
		if item.ID != itemID {
			continue
		}
		if strings.TrimSpace(item.StreamURL) != "" {
			return item.StreamURL, nil
		}
		if !strings.HasPrefix(item.ID, "vod:") || s.settingsProvider == nil {
			return "", fmt.Errorf("stream url unavailable for item")
		}
		streamID, err := strconv.ParseInt(strings.TrimPrefix(item.ID, "vod:"), 10, 64)
		if err != nil {
			return "", fmt.Errorf("invalid vod item id")
		}
		settings := s.settingsProvider()
		baseURL, username, password := xtreamConnectionSettings(settings)
		client := xtream.NewClient(baseURL, username, password)
		streamURL := client.ResolveVODStreamURL(streamID, item.Container)
		if strings.TrimSpace(streamURL) == "" {
			return "", fmt.Errorf("unable to resolve vod stream url")
		}
		return streamURL, nil
	}
	return "", fmt.Errorf("vod item not found")
}

func (s *HTTPRoutesServer) dispatcharrClient() (*dispatcharr.Client, error) {
	if s.settingsProvider == nil {
		return nil, fmt.Errorf("dispatcharr settings are unavailable")
	}
	settings := s.settingsProvider()
	switch settings.EffectiveSourceMode() {
	case config.SourceModeDirectLogin:
		if strings.TrimSpace(settings.DispatcharrURL) == "" || strings.TrimSpace(settings.DispatcharrUser) == "" || strings.TrimSpace(settings.DispatcharrPass) == "" {
			return nil, fmt.Errorf("dispatcharr direct login settings are incomplete")
		}
		return dispatcharr.NewLoginClient(settings.DispatcharrURL, settings.DispatcharrUser, settings.DispatcharrPass), nil
	case config.SourceModeAPIKey:
		if strings.TrimSpace(settings.DispatcharrURL) == "" || strings.TrimSpace(settings.DispatcharrAPIKey) == "" {
			return nil, fmt.Errorf("dispatcharr api key settings are incomplete")
		}
		return dispatcharr.NewAPIKeyClient(settings.DispatcharrURL, settings.DispatcharrAPIKey), nil
	default:
		return nil, fmt.Errorf("recordings require Dispatcharr direct or API key mode")
	}
}

func (s *HTTPRoutesServer) channelByID(channelID string) (model.Channel, bool) {
	snapshot := s.store.Current()
	for _, channel := range snapshot.Catalog.Channels {
		if channel.ID == channelID {
			return channel, true
		}
	}
	return model.Channel{}, false
}

func (s *HTTPRoutesServer) dispatcharrChannelID(ctx context.Context, client *dispatcharr.Client, channel model.Channel) (int, error) {
	upstreamChannels, err := client.Channels(ctx)
	if err != nil {
		return 0, fmt.Errorf("load Dispatcharr channels: %w", err)
	}
	streamUUID := dispatcharrStreamUUID(channel.StreamURL)
	for _, upstream := range upstreamChannels {
		if streamUUID != "" && strings.EqualFold(upstream.UUID.String(), streamUUID) {
			return strconv.Atoi(upstream.ID.String())
		}
	}
	for _, upstream := range upstreamChannels {
		if channel.GuideID != "" && strings.EqualFold(upstream.EffectiveTVGID.String(), channel.GuideID) {
			return strconv.Atoi(upstream.ID.String())
		}
		if channel.GuideID != "" && strings.EqualFold(upstream.TVGID.String(), channel.GuideID) {
			return strconv.Atoi(upstream.ID.String())
		}
	}
	for _, upstream := range upstreamChannels {
		name := strings.TrimSpace(channel.Name)
		if name != "" && strings.EqualFold(upstream.EffectiveName.String(), name) {
			return strconv.Atoi(upstream.ID.String())
		}
		if name != "" && strings.EqualFold(upstream.Name.String(), name) {
			return strconv.Atoi(upstream.ID.String())
		}
	}
	return 0, fmt.Errorf("unable to match %q to a Dispatcharr channel", channel.Name)
}

func dispatcharrStreamUUID(streamURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(streamURL))
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 1 {
		return ""
	}
	for index := 0; index < len(parts)-1; index++ {
		if parts[index] == "stream" {
			return parts[index+1]
		}
	}
	return ""
}

func enrichRecordings(client *dispatcharr.Client, recordings []json.RawMessage) []json.RawMessage {
	enriched := make([]json.RawMessage, 0, len(recordings))
	for _, recording := range recordings {
		enriched = append(enriched, enrichRecording(client, recording))
	}
	return enriched
}

func enrichRecording(client *dispatcharr.Client, recording json.RawMessage) json.RawMessage {
	var object map[string]any
	if err := json.Unmarshal(recording, &object); err != nil {
		return recording
	}
	id := fmt.Sprint(object["id"])
	playbackURL := recordingPlaybackURL(client, id, object)
	object["_silo"] = map[string]any{
		"recording_id":   id,
		"playback_url":   playbackURL,
		"playback_owner": "dispatcharr",
		"can_stop":       recordingStatusAllowsStop(object),
		"can_delete":     true,
	}
	out, err := json.Marshal(object)
	if err != nil {
		return recording
	}
	return out
}

func recordingPlaybackURL(client *dispatcharr.Client, id string, object map[string]any) string {
	custom, _ := object["custom_properties"].(map[string]any)
	if raw, ok := custom["output_file_url"].(string); ok && strings.TrimSpace(raw) != "" {
		return client.AbsoluteURL(raw)
	}
	if raw, ok := custom["file_url"].(string); ok && strings.TrimSpace(raw) != "" {
		return client.AbsoluteURL(raw)
	}
	if strings.TrimSpace(id) == "" || strings.TrimSpace(id) == "<nil>" {
		return ""
	}
	return client.AbsoluteURL("/api/channels/recordings/" + strings.TrimSpace(id) + "/file/")
}

func recordingStatusAllowsStop(object map[string]any) bool {
	status := strings.ToLower(strings.TrimSpace(fmt.Sprint(object["status"])))
	if custom, ok := object["custom_properties"].(map[string]any); ok {
		if raw := strings.ToLower(strings.TrimSpace(fmt.Sprint(custom["status"]))); raw != "" && raw != "<nil>" {
			status = raw
		}
	}
	return status == "pending" || status == "scheduled" || status == "recording"
}

func xtreamConnectionSettings(settings config.Settings) (string, string, string) {
	if settings.SourceMode == config.SourceModeDirectLogin {
		return settings.DispatcharrURL, settings.DispatcharrUser, settings.DispatcharrPass
	}
	return settings.XtreamBaseURL, settings.XtreamUsername, settings.XtreamPassword
}

func normalizeChannelIDs(ids []string) []string {
	seen := map[string]bool{}
	normalized := make([]string, 0, len(ids))
	for _, id := range ids {
		value := strings.TrimSpace(id)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		normalized = append(normalized, value)
	}
	return normalized
}

func currentProgramCountForChannels(programs []model.Program, channelIDs []string, nowUnix int64) int {
	if len(channelIDs) == 0 {
		return 0
	}
	channelSet := make(map[string]bool, len(channelIDs))
	for _, id := range channelIDs {
		channelSet[id] = true
	}
	channelsWithPrograms := map[string]bool{}
	for _, program := range programs {
		if !channelSet[program.ChannelID] {
			continue
		}
		start := program.StartUnix
		end := program.EndUnix
		if end == 0 {
			end = start + 1800
		}
		if start <= nowUnix+1800 && end >= nowUnix-300 {
			channelsWithPrograms[program.ChannelID] = true
		}
	}
	return len(channelsWithPrograms)
}

func liveCategories(snapshot cache.Snapshot) []model.Category {
	if len(snapshot.Catalog.Content.LiveCategories) > 0 {
		return snapshot.Catalog.Content.LiveCategories
	}
	seen := map[string]bool{}
	categories := make([]model.Category, 0)
	for _, channel := range snapshot.Catalog.Channels {
		if channel.CategoryID == "" || seen[channel.CategoryID] {
			continue
		}
		seen[channel.CategoryID] = true
		name := channel.CategoryName
		if name == "" {
			name = "Group " + channel.CategoryID
		}
		categories = append(categories, model.Category{ID: channel.CategoryID, Name: name, Kind: "live"})
	}
	sort.Slice(categories, func(i, j int) bool {
		return categories[i].Name < categories[j].Name
	})
	return categories
}

func appCapabilities(sourceMode model.SourceMode) AppCapabilities {
	return AppCapabilities{
		LiveTV:                true,
		Guide:                 true,
		VOD:                   true,
		Series:                true,
		Recordings:            dvrEnabledForSource(sourceMode),
		Favorites:             true,
		HiddenCategories:      true,
		BackendProxySupported: false,
		StreamMode:            "redirect",
		NativeLiveTVExport:    false,
	}
}

func (s *HTTPRoutesServer) appCapabilities(sourceMode model.SourceMode) AppCapabilities {
	caps := appCapabilities(sourceMode)
	caps.Recordings = caps.Recordings && s.adminFlag("allowRecordingsByDefault", true)
	return caps
}

func dvrEnabledForSource(sourceMode model.SourceMode) bool {
	return sourceMode == model.SourceModeDirectLogin || sourceMode == model.SourceModeAPIKey
}

func (s *HTTPRoutesServer) recordingsEnabled() bool {
	if s == nil || s.store == nil {
		return false
	}
	if !dvrEnabledForSource(s.store.Current().Catalog.Source.Mode) {
		return false
	}
	return s.adminFlag("allowRecordingsByDefault", true)
}

func recordingsUnavailableReason(s *HTTPRoutesServer) string {
	if s != nil && s.store != nil && dvrEnabledForSource(s.store.Current().Catalog.Source.Mode) && !s.adminFlag("allowRecordingsByDefault", true) {
		return "Recordings are turned off by Dispatcharr Admin."
	}
	return "Recordings require Dispatcharr Direct Connect."
}

func (s *HTTPRoutesServer) sportsFeatureEnabled() bool {
	return s.adminFlag("sportsEnabled", true)
}

func (s *HTTPRoutesServer) adminFlag(key string, fallback bool) bool {
	if s == nil || s.store == nil {
		return fallback
	}
	settings := map[string]any{}
	_ = json.Unmarshal(s.store.AdminSettings(), &settings)
	return boolSetting(settings, key, fallback)
}

func queryValue(request *pluginv1.HandleHTTPRequest, key string) string {
	query := request.GetQuery()
	if query == nil {
		return ""
	}
	value := query.AsMap()[key]
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func appendPlaybackQuery(streamURL string, request *pluginv1.HandleHTTPRequest) string {
	parsed, err := url.Parse(streamURL)
	if err != nil {
		return streamURL
	}
	values := parsed.Query()
	for _, key := range []string{"output_profile", "output_format", "output"} {
		value := strings.TrimSpace(queryValue(request, key))
		if value != "" {
			values.Set(key, value)
		}
	}
	parsed.RawQuery = values.Encode()
	return parsed.String()
}

func redirectResponse(location string) *pluginv1.HandleHTTPResponse {
	return &pluginv1.HandleHTTPResponse{
		StatusCode: http.StatusFound,
		Headers: map[string]string{
			"location": location,
		},
	}
}

func htmlResponse(status int, body string) *pluginv1.HandleHTTPResponse {
	return &pluginv1.HandleHTTPResponse{
		StatusCode: int32(status),
		Headers: map[string]string{
			"cache-control": "no-store",
			"content-type":  "text/html; charset=utf-8",
		},
		Body: []byte(body),
	}
}

func textResponse(status int, message string) *pluginv1.HandleHTTPResponse {
	return &pluginv1.HandleHTTPResponse{
		StatusCode: int32(status),
		Headers: map[string]string{
			"content-type": "text/plain; charset=utf-8",
		},
		Body: []byte(message),
	}
}
