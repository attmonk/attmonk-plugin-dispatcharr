package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/cache"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/config"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/mapping"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/matching"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/model"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/dispatcharr"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/m3u"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/xmltv"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/xtream"
)

const (
	dispatcharrGuideLookback  = time.Hour
	dispatcharrGuideLookahead = 7 * 24 * time.Hour
)

func dispatcharrGuideSearchWindow(nowUnix int64) (time.Time, time.Time) {
	now := time.Unix(nowUnix, 0)
	return now.Add(-dispatcharrGuideLookback), now.Add(dispatcharrGuideLookahead)
}

type xtreamAppCatalogClient interface {
	LiveCategories(ctx context.Context) ([]xtream.LiveCategory, error)
	VODCategories(ctx context.Context) ([]xtream.VODCategory, error)
	VODStreams(ctx context.Context) ([]xtream.VODStream, error)
	SeriesCategories(ctx context.Context) ([]xtream.SeriesCategory, error)
	Series(ctx context.Context) ([]xtream.Series, error)
}

type syncOptions struct {
	exactGuide   bool
	channelsOnly bool
}

func (s *Service) SyncNow(ctx context.Context, settings config.Settings, nowUnix int64) error {
	return s.syncNow(ctx, settings, nowUnix, syncOptions{})
}

func (s *Service) RefreshChannelsNow(ctx context.Context, settings config.Settings, nowUnix int64) error {
	return s.syncNow(ctx, settings, nowUnix, syncOptions{channelsOnly: true})
}

func (s *Service) syncNow(ctx context.Context, settings config.Settings, nowUnix int64, options syncOptions) error {
	if err := settings.Validate(); err != nil {
		return err
	}

	switch settings.SourceMode {
	case config.SourceModeDirectLogin, config.SourceModeAPIKey:
		return s.syncDispatcharr(ctx, settings, nowUnix, options)
	case config.SourceModeXtream:
		return s.syncXtream(ctx, settings, model.SourceModeXtream, nowUnix, options)
	case config.SourceModeM3UXMLTV:
		playlistData, err := s.fetchURL(withSourceHosts(ctx, settings), settings.M3UURL)
		if err != nil {
			s.recordSyncFailure(ctx, nowUnix, err)
			return err
		}
		entries, err := m3u.Parse(playlistData)
		if err != nil {
			s.recordSyncFailure(ctx, nowUnix, err)
			return err
		}
		channels := make([]model.Channel, 0, len(entries))
		programs := make([]model.Program, 0)
		for _, entry := range entries {
			channels = append(channels, mapping.MapM3UChannel(entry))
		}
		if options.channelsOnly {
			programs, err = s.preservedPrograms(ctx, settings, channels)
			if err != nil {
				return err
			}
		} else {
			doc, err := s.fetchXMLTV(withSourceHosts(ctx, settings), settings.EPGXMLURL, "", nil)
			if err != nil {
				s.recordSyncFailure(ctx, nowUnix, err)
				return err
			}
			programs = programsForM3UEntries(entries, channels, doc)
		}
		content := model.ContentState{}
		if options.channelsOnly {
			content = s.preservedContent(settings)
		}
		catalog := model.CatalogState{Source: model.LiveTVSource(model.SourceModeM3UXMLTV), Channels: channels, Programs: programs, Health: s.syncHealthForOperation(settings, nowUnix, len(programs), options), Content: content}
		state := cache.SnapshotFromCatalog(catalog)
		state.Health.LastSuccessUnix = nowUnix
		state.ConfigKey = config.CatalogCacheKey(settings)
		return s.replaceSnapshotAfterSync(state, options.exactGuide)
	default:
		return fmt.Errorf("source mode %q not implemented", settings.SourceMode)
	}
}

func (s *Service) syncDispatcharr(ctx context.Context, settings config.Settings, nowUnix int64, options syncOptions) error {
	client := s.dispatcharrFactory(settings)
	tightDeadline := hasTightDeadline(ctx)
	if err := requireDispatcharrMinimumVersion(ctx, client); err != nil {
		s.recordSyncFailure(ctx, nowUnix, err)
		return err
	}

	upstreamChannels, err := client.Channels(ctx)
	if err != nil {
		s.recordSyncFailure(ctx, nowUnix, err)
		return err
	}

	groups, err := client.ChannelGroups(ctx)
	if err != nil {
		s.recordSyncFailure(ctx, nowUnix, err)
		return err
	}
	profiles, profilesErr := client.ChannelProfiles(ctx)
	if profilesErr != nil {
		if settings.EffectiveSourceMode() == config.SourceModeAPIKey || strings.TrimSpace(settings.ChannelProfile) != "" || len(settings.ChannelProfiles) > 0 {
			err := fmt.Errorf("dispatcharr channel profiles unavailable: %w", profilesErr)
			s.recordSyncFailure(ctx, nowUnix, err)
			return err
		}
		profiles = nil
	}
	var currentUser dispatcharr.CurrentUser
	var currentUserErr error
	if profilesErr == nil && len(profiles) == 0 {
		currentUser, currentUserErr = client.CurrentUser(ctx)
	}
	profile, allowedChannels, err := selectedChannelProfiles(settings.ChannelProfiles, settings.ChannelProfile, profiles)
	if err != nil {
		s.recordSyncFailure(ctx, nowUnix, err)
		return err
	}
	profileIDsByChannel := profileIDsByDispatcharrChannel(profiles)

	content := model.ContentState{LiveCategories: make([]model.Category, 0, len(groups))}
	categoryNames := map[string]string{}
	allowedGroups := selectedChannelGroups(settings.ChannelGroups)
	for _, group := range groups {
		category := mapping.MapDispatcharrCategory(group)
		if category.ID == "" || category.Name == "" {
			continue
		}
		content.LiveCategories = append(content.LiveCategories, category)
		categoryNames[category.ID] = category.Name
	}

	channels := make([]model.Channel, 0, len(upstreamChannels))
	channelByGuideID := map[string]string{}
	channelByUpstreamID := map[string]string{}
	for _, upstream := range upstreamChannels {
		if upstream.HiddenFromOutput {
			continue
		}
		if allowedChannels != nil && !allowedChannels[upstream.ID.String()] {
			continue
		}
		if allowedGroups != nil && !allowedGroups[upstream.EffectiveGroupID.String()] {
			continue
		}
		channel := mapping.MapDispatcharrChannel(upstream, client.LiveStreamURL(upstream.UUID.String()))
		channel.ProfileIDs = profileIDsByChannel[upstream.ID.String()]
		channel.LogoURL = client.AbsoluteURL(channel.LogoURL)
		if channel.LogoURL == "" {
			channel.LogoURL = client.LogoCacheURL(firstPresent(upstream.EffectiveLogoID.String(), upstream.LogoID.String()))
		}
		channel.CategoryName = categoryNames[channel.CategoryID]
		channels = append(channels, channel)
		if channel.GuideID != "" {
			channelByGuideID[channel.GuideID] = channel.ID
		}
		if upstream.EffectiveEPGDataID.String() != "" {
			channelByGuideID[upstream.EffectiveEPGDataID.String()] = channel.ID
		}
		if upstream.UUID.String() != "" {
			channelByGuideID[upstream.UUID.String()] = channel.ID
		}
		if upstream.ID.String() != "" {
			channelByUpstreamID[upstream.ID.String()] = channel.ID
		}
	}
	sortChannelsByLineupNumber(channels)

	programs := make([]model.Program, 0)
	programIndex := map[string]int{}
	if options.channelsOnly {
		programs, err = s.preservedPrograms(ctx, settings, channels)
		if err != nil {
			return err
		}
		content = mergePreservedContent(content, s.preservedContent(settings))
	} else if upstreamPrograms, err := client.Programs(ctx); err == nil {
		for _, upstream := range upstreamPrograms {
			channelID := channelByGuideID[upstream.TVGID.String()]
			if channelID == "" {
				continue
			}
			program := mapDispatcharrProgram(client, channelID, upstream)
			if !mapping.KeepGuideProgram(program) {
				continue
			}
			if idx, exists := programIndex[program.ID]; exists {
				programs[idx] = mergeDispatcharrProgram(programs[idx], program)
				continue
			}
			programIndex[program.ID] = len(programs)
			programs = append(programs, program)
		}
	}
	if !options.channelsOnly && !tightDeadline {
		start, end := dispatcharrGuideSearchWindow(nowUnix)
		if upstreamPrograms, err := client.SearchPrograms(ctx, start, end); err == nil {
			programs = appendDispatcharrSearchPrograms(client, programs, programIndex, upstreamPrograms, channelByUpstreamID)
		}
	}

	if !options.channelsOnly && !tightDeadline {
		if categories, err := client.VODCategories(ctx); err == nil {
			for _, upstream := range categories {
				category := mapping.MapDispatcharrVODCategory(upstream)
				if category.Kind == "series" {
					content.SeriesCategories = append(content.SeriesCategories, category)
				} else {
					content.VODCategories = append(content.VODCategories, category)
				}
			}
		}
		if movies, err := client.Movies(ctx); err == nil {
			content.VODItems = make([]model.VODItem, 0, len(movies))
			for _, movie := range movies {
				item := mapping.MapDispatcharrMovie(movie, client.MovieStreamURL(movie.UUID.String()))
				item.PosterURL = client.AbsoluteURL(item.PosterURL)
				content.VODItems = append(content.VODItems, item)
			}
		}
		if series, err := client.Series(ctx); err == nil {
			content.SeriesItems = make([]model.SeriesItem, 0, len(series))
			for _, item := range series {
				seriesItem := mapping.MapDispatcharrSeries(item, client.SeriesStreamURL(item.UUID.String()))
				seriesItem.PosterURL = client.AbsoluteURL(seriesItem.PosterURL)
				content.SeriesItems = append(content.SeriesItems, seriesItem)
			}
		}
	}

	catalog := model.CatalogState{
		Source:   directSourceWithProfiles(profiles, profile, profilesErr, currentUser, currentUserErr),
		Channels: channels,
		Programs: programs,
		Health:   s.syncHealthForOperation(settings, nowUnix, len(programs), options),
		Content:  content,
	}
	state := cache.SnapshotFromCatalog(catalog)
	state.Health.LastSuccessUnix = nowUnix
	state.ConfigKey = config.CatalogCacheKey(settings)
	if err := s.replaceSnapshotAfterSync(state, options.exactGuide); err != nil {
		return err
	}
	return nil
}

func (s *Service) syncXtream(ctx context.Context, settings config.Settings, sourceMode model.SourceMode, nowUnix int64, options syncOptions) error {
	baseURL, username, password := xtreamConnectionSettings(settings)
	client := s.xtreamFactory(baseURL, username, password)
	streams, err := client.LiveStreams(ctx)
	if err != nil {
		s.recordSyncFailure(ctx, nowUnix, err)
		return err
	}

	content := model.ContentState{}
	categoryNames := map[string]string{}
	tightDeadline := hasTightDeadline(ctx)
	if catalogClient, ok := client.(xtreamAppCatalogClient); ok {
		content = loadXtreamAppCatalog(ctx, catalogClient, !tightDeadline && !options.channelsOnly)
		for _, category := range content.LiveCategories {
			categoryNames[category.ID] = category.Name
		}
	}

	channels := make([]model.Channel, 0, len(streams))
	programs := make([]model.Program, 0)
	for _, stream := range streams {
		channel := mapping.MapXtreamChannel(stream)
		channel.CategoryName = categoryNames[channel.CategoryID]
		channels = append(channels, channel)
	}

	if options.channelsOnly {
		programs, err = s.preservedPrograms(ctx, settings, channels)
		if err != nil {
			return err
		}
		content = mergePreservedContent(content, s.preservedContent(settings))
	} else if !tightDeadline && strings.TrimSpace(settings.EPGXMLURL) != "" {
		xmltvPrograms, err := s.xmltvProgramsForChannels(withSourceHosts(ctx, settings), settings.EPGXMLURL, channels)
		if err != nil {
			s.recordSyncFailure(ctx, nowUnix, err)
			return err
		}
		programs = append(programs, xmltvPrograms...)
	}

	var shortEPG xtreamShortEPGResult
	if !options.channelsOnly && len(programs) == 0 && !tightDeadline {
		shortPrograms, result := fetchXtreamShortEPG(ctx, client, streams)
		shortEPG = result
		if err := ctx.Err(); err != nil {
			s.recordSyncFailure(ctx, nowUnix, err)
			return err
		}
		if result.failed > 0 || result.skipped > 0 {
			log.Printf("dispatcharr: xtream short EPG fetched %d/%d channels (%d failed, %d skipped near deadline); first error: %v", result.succeeded, len(streams), result.failed, result.skipped, result.firstErr)
		}
		programs = append(programs, shortPrograms...)
	}

	sortChannelsByLineupNumber(channels)

	catalog := model.CatalogState{
		Source:   model.LiveTVSource(sourceMode),
		Channels: channels,
		Programs: programs,
		Health:   s.syncHealthForOperation(settings, nowUnix, len(programs), options),
		Content:  content,
	}
	state := cache.SnapshotFromCatalog(catalog)
	state.Health.LastSuccessUnix = nowUnix
	state.ConfigKey = config.CatalogCacheKey(settings)
	if err := s.replaceSnapshotAfterSync(state, options.exactGuide); err != nil {
		return err
	}
	if shortEPG.succeeded == 0 && shortEPG.failed > 0 {
		// Channels are saved; surface the guide failure without failing the sync.
		if s.recordEPGFailure(ctx, nowUnix, fmt.Errorf("xtream short epg failed for all %d attempted channels: %w", shortEPG.failed, shortEPG.firstErr)) {
			_ = s.persistSnapshot()
		}
	}
	return nil
}

// xtreamShortEPGWorkers bounds concurrent get_short_epg calls when no XMLTV
// feed is configured. Serial calls on large lineups overran the refresh
// coordinator's timeout.
const xtreamShortEPGWorkers = 8

type xtreamShortEPGResult struct {
	succeeded int
	failed    int
	skipped   int
	firstErr  error
}

// fetchXtreamShortEPG fetches per-stream short EPG with a bounded worker pool.
// Per-channel failures are counted and skipped so one bad stream cannot abort
// the sync; dispatch stops early once the context is done or its deadline is
// too tight to finish, leaving time to save the channel lineup. Programs are
// returned in stream order.
func fetchXtreamShortEPG(ctx context.Context, client XtreamClient, streams []xtream.LiveStream) ([]model.Program, xtreamShortEPGResult) {
	perStream := make([][]model.Program, len(streams))
	errs := make([]error, len(streams))
	attempted := make([]bool, len(streams))

	jobs := make(chan int)
	var wg sync.WaitGroup
	workers := xtreamShortEPGWorkers
	if len(streams) < workers {
		workers = len(streams)
	}
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				stream := streams[index]
				channelID := mapping.MapXtreamChannel(stream).ID
				epg, err := client.ShortEPG(ctx, stream.StreamID)
				attempted[index] = true
				if err != nil {
					errs[index] = err
					continue
				}
				listings := make([]model.Program, 0, len(epg.EPGListings))
				for _, listing := range epg.EPGListings {
					listings = appendGuideProgram(listings, mapping.MapXtreamProgram(channelID, listing))
				}
				perStream[index] = listings
			}
		}()
	}
dispatch:
	for index := range streams {
		if ctx.Err() != nil || hasTightDeadline(ctx) {
			break
		}
		select {
		case jobs <- index:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(jobs)
	wg.Wait()

	var result xtreamShortEPGResult
	programs := make([]model.Program, 0)
	for index := range streams {
		switch {
		case !attempted[index]:
			result.skipped++
		case errs[index] != nil:
			result.failed++
			if result.firstErr == nil {
				result.firstErr = errs[index]
			}
		default:
			result.succeeded++
			programs = append(programs, perStream[index]...)
		}
	}
	return programs, result
}

func requireDispatcharrMinimumVersion(ctx context.Context, client DispatcharrClient) error {
	version, err := client.Version(ctx)
	if err != nil {
		if dispatcharr.IsUnexpectedHTML(err) {
			return nil
		}
		return fmt.Errorf("dispatcharr version check failed: %w", err)
	}
	if !dispatcharrVersionAtLeast(version, config.MinimumDispatcharrVersion) {
		return fmt.Errorf("dispatcharr %s or newer is required; connected server is %s", config.MinimumDispatcharrVersion, strings.TrimSpace(version.Version.String()))
	}
	return nil
}

func (s *Service) recordSyncFailure(ctx context.Context, nowUnix int64, err error) {
	if expectedContextCancellation(ctx, err) {
		return
	}
	s.store.RecordFailure(nowUnix, err.Error())
}

func (s *Service) recordEPGFailure(ctx context.Context, nowUnix int64, err error) bool {
	if expectedContextCancellation(ctx, err) {
		return false
	}
	s.store.RecordEPGFailure(nowUnix, err.Error())
	return true
}

func expectedContextCancellation(ctx context.Context, err error) bool {
	if err == nil {
		return true
	}
	return ctx != nil && ctx.Err() != nil && errors.Is(err, ctx.Err())
}

func xtreamConnectionSettings(settings config.Settings) (string, string, string) {
	if settings.SourceMode == config.SourceModeDirectLogin {
		return settings.DispatcharrURL, settings.DispatcharrUser, settings.DispatcharrPass
	}
	return settings.XtreamBaseURL, settings.XtreamUsername, settings.XtreamPassword
}

func selectedChannelProfiles(selections []string, legacySelection string, profiles []dispatcharr.ChannelProfile) (*dispatcharr.ChannelProfile, map[string]bool, error) {
	if len(selections) == 0 && strings.TrimSpace(legacySelection) != "" {
		selections = []string{legacySelection}
	}
	selections = uniqueTrimmedStrings(selections)
	if len(selections) == 0 {
		return nil, nil, nil
	}
	allowed := map[string]bool{}
	var selected *dispatcharr.ChannelProfile
	for _, selection := range selections {
		matched := false
		for _, profile := range profiles {
			if profile.ID.String() != selection && !strings.EqualFold(strings.TrimSpace(profile.Name.String()), selection) {
				continue
			}
			for _, channelID := range profile.Channels {
				if value := strings.TrimSpace(channelID.String()); value != "" {
					allowed[value] = true
				}
			}
			if len(selections) == 1 {
				copy := profile
				selected = &copy
			}
			matched = true
			break
		}
		if !matched {
			return nil, nil, fmt.Errorf("dispatcharr channel profile %q was not found", selection)
		}
	}
	return selected, allowed, nil
}

func selectedChannelGroups(selections []string) map[string]bool {
	selections = uniqueTrimmedStrings(selections)
	if len(selections) == 0 {
		return nil
	}
	selected := make(map[string]bool, len(selections))
	for _, selection := range selections {
		selected[selection] = true
	}
	return selected
}

func uniqueTrimmedStrings(values []string) []string {
	seen := map[string]bool{}
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

func profileIDsByDispatcharrChannel(profiles []dispatcharr.ChannelProfile) map[string][]string {
	membership := map[string][]string{}
	seen := map[string]map[string]bool{}
	for _, profile := range profiles {
		profileID := strings.TrimSpace(profile.ID.String())
		if profileID == "" {
			continue
		}
		for _, channelID := range profile.Channels {
			key := strings.TrimSpace(channelID.String())
			if key == "" {
				continue
			}
			if seen[key] == nil {
				seen[key] = map[string]bool{}
			}
			if seen[key][profileID] {
				continue
			}
			seen[key][profileID] = true
			membership[key] = append(membership[key], profileID)
		}
	}
	return membership
}

func directSourceWithProfiles(profiles []dispatcharr.ChannelProfile, selected *dispatcharr.ChannelProfile, profilesErr error, currentUser dispatcharr.CurrentUser, currentUserErr error) model.Source {
	source := model.LiveTVSource(model.SourceModeDirectLogin)
	access := &model.ProfileAccess{}
	source.ProfileAccess = access
	if profilesErr != nil {
		access.Status = "unavailable"
		access.Message = "Dispatcharr channel profiles could not be loaded: " + profilesErr.Error()
		return source
	}
	access.Status = "empty"
	access.Message = "No Channel Profiles are assigned to the configured Dispatcharr account."
	if currentUserErr == nil && currentUser.UserLevel > 0 && currentUser.UserLevel < 10 {
		access.Status = "all_access"
		access.Message = "Dispatcharr grants this account All profile access, but does not enumerate unrestricted profiles for non-admin users. Assign specific profiles or connect with a Dispatcharr admin/API key."
	}
	if len(profiles) > 0 {
		access.Status = "available"
		access.ProfileCount = len(profiles)
		access.Message = ""
		source.Profiles = make([]model.ChannelProfile, 0, len(profiles))
		for _, profile := range profiles {
			access.ChannelMembershipCount += len(profile.Channels)
			source.Profiles = append(source.Profiles, model.ChannelProfile{
				ID:           profile.ID.String(),
				Name:         profile.Name.String(),
				ChannelCount: len(profile.Channels),
			})
		}
	}
	if selected != nil {
		source.ChannelProfile = &model.ChannelProfile{
			ID:           selected.ID.String(),
			Name:         selected.Name.String(),
			ChannelCount: len(selected.Channels),
		}
	}
	return source
}

func (s *Service) xmltvProgramsForChannels(ctx context.Context, rawURL string, channels []model.Channel) ([]model.Program, error) {
	doc, err := s.fetchXMLTV(ctx, rawURL, "custom", nil)
	if err != nil {
		return nil, err
	}
	return programsFromXMLTVDocument(channels, doc), nil
}

func programsFromXMLTVDocument(channels []model.Channel, doc xmltv.Document) []model.Program {
	matcher := matching.NewIndex(doc)
	channelByGuideID := map[string]string{}
	for _, channel := range channels {
		if channel.GuideID != "" {
			channelByGuideID[channel.GuideID] = channel.ID
			channelByGuideID[strings.ToLower(strings.TrimSpace(channel.GuideID))] = channel.ID
		}
		if matched, ok := matcher.Match(m3u.Entry{GuideID: channel.GuideID, Name: channel.Name}); ok {
			channelByGuideID[matched.ID] = channel.ID
			channelByGuideID[strings.ToLower(strings.TrimSpace(matched.ID))] = channel.ID
		}
	}
	programs := make([]model.Program, 0, len(doc.Programmes))
	for _, programme := range doc.Programmes {
		channelID := channelByGuideID[programme.Channel]
		if channelID == "" {
			channelID = channelByGuideID[strings.ToLower(strings.TrimSpace(programme.Channel))]
		}
		if channelID == "" {
			continue
		}
		programs = appendGuideProgram(programs, mapping.MapXMLTVProgramme(channelID, programme))
	}
	return programs
}

func programsForM3UEntries(entries []m3u.Entry, channels []model.Channel, doc xmltv.Document) []model.Program {
	matcher := matching.NewIndex(doc)
	programsByGuideID := make(map[string][]xmltv.Programme, len(doc.Channels))
	for _, programme := range doc.Programmes {
		key := strings.ToLower(strings.TrimSpace(programme.Channel))
		programsByGuideID[key] = append(programsByGuideID[key], programme)
	}

	programs := make([]model.Program, 0, len(doc.Programmes))
	for index, entry := range entries {
		if index >= len(channels) {
			break
		}
		matchedChannel, ok := matcher.Match(entry)
		if !ok {
			continue
		}
		for _, programme := range programsByGuideID[strings.ToLower(strings.TrimSpace(matchedChannel.ID))] {
			programs = appendGuideProgram(programs, mapping.MapXMLTVProgramme(channels[index].ID, programme))
		}
	}
	return programs
}

func (s *Service) preservedPrograms(ctx context.Context, settings config.Settings, channels []model.Channel) ([]model.Program, error) {
	snapshot := s.store.Current()
	if snapshot.ConfigKey != config.CatalogCacheKey(settings) {
		return nil, nil
	}
	channelIDs := make(map[string]bool, len(channels))
	for _, channel := range channels {
		channelIDs[channel.ID] = true
	}
	if snapshot.Guide != nil {
		complete := true
		for _, id := range snapshot.Guide.Channels {
			if id != "" && !channelIDs[id] {
				complete = false
				break
			}
		}
		if complete {
			return nil, nil
		}
		ids := make([]string, 0, len(channelIDs))
		for id := range channelIDs {
			ids = append(ids, id)
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		programs, err := snapshot.ProgramQuery(ctx, ids, math.MinInt64, math.MaxInt64)
		if err != nil {
			return nil, err
		}
		return programs, nil
	}
	programs := make([]model.Program, 0, len(snapshot.Catalog.Programs))
	for _, program := range snapshot.Catalog.Programs {
		if channelIDs[program.ChannelID] {
			programs = append(programs, program)
		}
	}
	return programs, nil
}

func (s *Service) preservedContent(settings config.Settings) model.ContentState {
	snapshot := s.store.Current()
	if snapshot.ConfigKey != config.CatalogCacheKey(settings) {
		return model.ContentState{}
	}
	return snapshot.Catalog.Content
}

func mergePreservedContent(fresh, preserved model.ContentState) model.ContentState {
	fresh.VODCategories = preserved.VODCategories
	fresh.SeriesCategories = preserved.SeriesCategories
	fresh.VODItems = preserved.VODItems
	fresh.SeriesItems = preserved.SeriesItems
	return fresh
}

func sortChannelsByLineupNumber(channels []model.Channel) {
	sort.SliceStable(channels, func(i, j int) bool {
		leftNumber, leftOK := leadingChannelNumber(channels[i].Number)
		rightNumber, rightOK := leadingChannelNumber(channels[j].Number)
		if leftOK && rightOK && leftNumber != rightNumber {
			return leftNumber < rightNumber
		}
		if leftOK != rightOK {
			return leftOK
		}
		left := strings.TrimSpace(strings.ToLower(channels[i].Number))
		right := strings.TrimSpace(strings.ToLower(channels[j].Number))
		if left != "" && right != "" && left != right {
			return left < right
		}
		return false
	})
}

func leadingChannelNumber(value string) (float64, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	end := 0
	dotSeen := false
	for end < len(value) {
		ch := value[end]
		if ch >= '0' && ch <= '9' {
			end++
			continue
		}
		if ch == '.' && !dotSeen {
			dotSeen = true
			end++
			continue
		}
		break
	}
	if end == 0 || value[:end] == "." {
		return 0, false
	}
	number, err := strconv.ParseFloat(value[:end], 64)
	return number, err == nil
}

func firstPresent(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func loadXtreamAppCatalog(ctx context.Context, client xtreamAppCatalogClient, includeExtended bool) model.ContentState {
	content := model.ContentState{}
	if categories, err := client.LiveCategories(ctx); err == nil {
		content.LiveCategories = make([]model.Category, 0, len(categories))
		for _, category := range categories {
			content.LiveCategories = append(content.LiveCategories, mapping.MapLiveCategory(category))
		}
	}
	if !includeExtended {
		return content
	}
	if categories, err := client.VODCategories(ctx); err == nil {
		content.VODCategories = make([]model.Category, 0, len(categories))
		for _, category := range categories {
			content.VODCategories = append(content.VODCategories, mapping.MapVODCategory(category))
		}
	}
	if streams, err := client.VODStreams(ctx); err == nil {
		content.VODItems = make([]model.VODItem, 0, len(streams))
		for _, stream := range streams {
			content.VODItems = append(content.VODItems, mapping.MapVODItem(stream))
		}
	}
	if categories, err := client.SeriesCategories(ctx); err == nil {
		content.SeriesCategories = make([]model.Category, 0, len(categories))
		for _, category := range categories {
			content.SeriesCategories = append(content.SeriesCategories, mapping.MapSeriesCategory(category))
		}
	}
	if series, err := client.Series(ctx); err == nil {
		content.SeriesItems = make([]model.SeriesItem, 0, len(series))
		for _, item := range series {
			content.SeriesItems = append(content.SeriesItems, mapping.MapSeriesItem(item))
		}
	}
	return content
}

func hasTightDeadline(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ok && time.Until(deadline) < 45*time.Second
}

func (s *Service) RefreshEPGNow(ctx context.Context, settings config.Settings, nowUnix int64) error {
	if err := settings.Validate(); err != nil {
		return err
	}
	if usesDispatcharrAPI(settings) {
		if err := s.syncNow(ctx, settings, nowUnix, syncOptions{exactGuide: true}); err != nil {
			if s.recordEPGFailure(ctx, nowUnix, err) {
				_ = s.persistSnapshot()
			}
			return err
		}
		return nil
	}
	if _, err := epgURL(settings); err != nil {
		return s.syncNow(ctx, settings, nowUnix, syncOptions{exactGuide: true})
	}
	if err := s.refreshEPG(ctx, settings, nowUnix); err != nil {
		if s.recordEPGFailure(ctx, nowUnix, err) {
			_ = s.persistSnapshot()
		}
		return err
	}
	return nil
}

func (s *Service) RefreshGuideOnlyNow(ctx context.Context, settings config.Settings, nowUnix int64) error {
	if err := settings.Validate(); err != nil {
		return err
	}
	current := s.store.Current()
	if current.ConfigKey != "" && current.ConfigKey != config.CatalogCacheKey(settings) {
		return s.SyncNow(ctx, settings, nowUnix)
	}
	if usesDispatcharrAPI(settings) {
		programs, err := s.dispatcharrGuidePrograms(ctx, settings, nowUnix)
		if err != nil {
			if s.recordEPGFailure(ctx, nowUnix, err) {
				_ = s.persistSnapshot()
			}
			return err
		}
		return s.replacePrograms(programs, nowUnix)
	}
	if _, err := epgURL(settings); err != nil {
		return s.SyncNow(ctx, settings, nowUnix)
	}
	if err := s.refreshEPG(ctx, settings, nowUnix); err != nil {
		if s.recordEPGFailure(ctx, nowUnix, err) {
			_ = s.persistSnapshot()
		}
		return err
	}
	return nil
}

func (s *Service) ForceSyncNow(ctx context.Context, settings config.Settings, nowUnix int64) error {
	if err := settings.Validate(); err != nil {
		return err
	}
	if err := s.syncNow(ctx, settings, nowUnix, syncOptions{exactGuide: true}); err != nil {
		if s.recordEPGFailure(ctx, nowUnix, err) {
			_ = s.persistSnapshot()
		}
		return err
	}
	return nil
}

func (s *Service) dispatcharrGuidePrograms(ctx context.Context, settings config.Settings, nowUnix int64) ([]model.Program, error) {
	client := s.dispatcharrFactory(settings)
	if err := requireDispatcharrMinimumVersion(ctx, client); err != nil {
		return nil, err
	}
	upstreamChannels, err := client.Channels(ctx)
	if err != nil {
		return nil, err
	}
	profiles, _ := client.ChannelProfiles(ctx)
	_, allowedChannels, err := selectedChannelProfiles(settings.ChannelProfiles, settings.ChannelProfile, profiles)
	if err != nil {
		return nil, err
	}
	allowedGroups := selectedChannelGroups(settings.ChannelGroups)

	channelByGuideID := map[string]string{}
	channelByUpstreamID := map[string]string{}
	for _, upstream := range upstreamChannels {
		if upstream.HiddenFromOutput {
			continue
		}
		if allowedChannels != nil && !allowedChannels[upstream.ID.String()] {
			continue
		}
		if allowedGroups != nil && !allowedGroups[upstream.EffectiveGroupID.String()] {
			continue
		}
		channel := mapping.MapDispatcharrChannel(upstream, client.LiveStreamURL(upstream.UUID.String()))
		if channel.GuideID != "" {
			channelByGuideID[channel.GuideID] = channel.ID
		}
		if upstream.EffectiveEPGDataID.String() != "" {
			channelByGuideID[upstream.EffectiveEPGDataID.String()] = channel.ID
		}
		if upstream.UUID.String() != "" {
			channelByGuideID[upstream.UUID.String()] = channel.ID
		}
		if upstream.ID.String() != "" {
			channelByUpstreamID[upstream.ID.String()] = channel.ID
		}
	}

	programs := make([]model.Program, 0)
	programIndex := map[string]int{}
	var guideErr error
	if upstreamPrograms, err := client.Programs(ctx); err == nil {
		for _, upstream := range upstreamPrograms {
			channelID := channelByGuideID[upstream.TVGID.String()]
			if channelID == "" {
				continue
			}
			program := mapDispatcharrProgram(client, channelID, upstream)
			if !mapping.KeepGuideProgram(program) {
				continue
			}
			if idx, exists := programIndex[program.ID]; exists {
				programs[idx] = mergeDispatcharrProgram(programs[idx], program)
				continue
			}
			programIndex[program.ID] = len(programs)
			programs = append(programs, program)
		}
	} else {
		guideErr = err
	}

	if !hasTightDeadline(ctx) {
		start, end := dispatcharrGuideSearchWindow(nowUnix)
		if upstreamPrograms, err := client.SearchPrograms(ctx, start, end); err == nil {
			programs = appendDispatcharrSearchPrograms(client, programs, programIndex, upstreamPrograms, channelByUpstreamID)
		} else if guideErr == nil {
			guideErr = err
		}
	}
	if len(programs) == 0 && guideErr != nil {
		return nil, guideErr
	}
	return programs, nil
}

func mapDispatcharrProgram(client DispatcharrClient, channelID string, upstream dispatcharr.Program) model.Program {
	program := mapping.MapDispatcharrProgram(channelID, upstream)
	program.ImageURL = client.AbsoluteURL(program.ImageURL)
	return program
}

func appendDispatcharrSearchPrograms(client DispatcharrClient, programs []model.Program, programIndex map[string]int, upstreamPrograms []dispatcharr.ProgramSearchResult, channelByUpstreamID map[string]string) []model.Program {
	for _, upstream := range upstreamPrograms {
		seenChannels := map[string]struct{}{}
		for _, channel := range upstream.Channels {
			channelID := channelByUpstreamID[channel.ID.String()]
			if channelID == "" {
				continue
			}
			if _, seen := seenChannels[channelID]; seen {
				continue
			}
			seenChannels[channelID] = struct{}{}
			program := mapDispatcharrProgram(client, channelID, upstream.Program)
			if !mapping.KeepGuideProgram(program) {
				continue
			}
			if idx, exists := programIndex[program.ID]; exists {
				programs[idx] = mergeDispatcharrProgram(programs[idx], program)
				continue
			}
			programIndex[program.ID] = len(programs)
			programs = append(programs, program)
		}
	}
	return programs
}

// mergeDispatcharrProgram enriches a slim /api/epg/grid/ program with
// metadata from /api/epg/programs/search/ (custom_properties artwork,
// categories, and guide flags) while preserving any fields already set.
func mergeDispatcharrProgram(existing, enriched model.Program) model.Program {
	if existing.SubTitle == "" {
		existing.SubTitle = enriched.SubTitle
	}
	if existing.Summary == "" {
		existing.Summary = enriched.Summary
	}
	if existing.ImageURL == "" {
		existing.ImageURL = enriched.ImageURL
	}
	if len(enriched.Categories) > 0 {
		existing.Categories = mergeUniqueStrings(existing.Categories, enriched.Categories)
	}
	existing.IsNew = existing.IsNew || enriched.IsNew
	existing.IsRepeat = existing.IsRepeat || enriched.IsRepeat
	existing.IsPremiere = existing.IsPremiere || enriched.IsPremiere
	existing.IsFlaggedLive = existing.IsFlaggedLive || enriched.IsFlaggedLive
	return existing
}

func mergeUniqueStrings(existing, extra []string) []string {
	seen := make(map[string]struct{}, len(existing)+len(extra))
	merged := make([]string, 0, len(existing)+len(extra))
	for _, item := range existing {
		key := strings.ToLower(strings.TrimSpace(item))
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		merged = append(merged, strings.TrimSpace(item))
	}
	for _, item := range extra {
		key := strings.ToLower(strings.TrimSpace(item))
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		merged = append(merged, strings.TrimSpace(item))
	}
	return merged
}

func usesDispatcharrAPI(settings config.Settings) bool {
	mode := settings.EffectiveSourceMode()
	return mode == config.SourceModeDirectLogin || mode == config.SourceModeAPIKey
}

func appendGuideProgram(programs []model.Program, program model.Program) []model.Program {
	if !mapping.KeepGuideProgram(program) {
		return programs
	}
	return append(programs, program)
}

func syncHealth(nowUnix int64, programCount int) model.SyncHealth {
	health := model.SyncHealth{LastSuccessUnix: nowUnix}
	if programCount > 0 {
		health.EPGStatus = "ok"
		health.EPGProgramCount = programCount
		health.EPGLastSuccessUnix = nowUnix
	}
	return health
}

func (s *Service) syncHealthForOperation(settings config.Settings, nowUnix int64, programCount int, options syncOptions) model.SyncHealth {
	if !options.channelsOnly {
		return syncHealth(nowUnix, programCount)
	}
	current := s.store.Current()
	if current.ConfigKey != config.CatalogCacheKey(settings) {
		return model.SyncHealth{LastSuccessUnix: nowUnix}
	}
	health := current.Health
	health.LastSuccessUnix = nowUnix
	health.LastFailureUnix = 0
	health.LastError = ""
	health.EPGProgramCount = programCount
	return health
}

func epgURL(settings config.Settings) (string, error) {
	if settings.SourceMode == config.SourceModeM3UXMLTV && strings.TrimSpace(settings.EPGXMLURL) != "" {
		return strings.TrimSpace(settings.EPGXMLURL), nil
	}
	if settings.SourceMode == config.SourceModeXtream && strings.TrimSpace(settings.EPGXMLURL) != "" {
		return strings.TrimSpace(settings.EPGXMLURL), nil
	}
	baseURL, username, password := epgConnectionSettings(settings)
	if baseURL == "" || username == "" || password == "" {
		return "", fmt.Errorf("epg connection settings are required")
	}
	endpoint, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("parse epg base url: %w", err)
	}
	endpoint.Path = "/xmltv.php"
	query := endpoint.Query()
	query.Set("username", username)
	query.Set("password", password)
	endpoint.RawQuery = query.Encode()
	return endpoint.String(), nil
}

func epgConnectionSettings(settings config.Settings) (string, string, string) {
	if settings.SourceMode == config.SourceModeDirectLogin {
		return settings.DispatcharrURL, settings.DispatcharrUser, settings.DispatcharrPass
	}
	if settings.SourceMode == config.SourceModeXtream {
		return settings.XtreamBaseURL, settings.XtreamUsername, settings.XtreamPassword
	}
	return "", "", ""
}

func (s *Service) refreshEPG(ctx context.Context, settings config.Settings, nowUnix int64) error {
	rawURL, err := epgURL(settings)
	if err != nil {
		return err
	}
	doc, err := s.fetchXMLTV(withSourceHosts(ctx, settings), rawURL, "epg", nil)
	if err != nil {
		return err
	}

	snapshot := s.store.Current()
	programs := programsFromXMLTVDocument(snapshot.Catalog.Channels, doc)
	return s.replacePrograms(programs, nowUnix)
}
