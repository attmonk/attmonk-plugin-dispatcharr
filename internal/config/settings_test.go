package config

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	sdkconfig "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/config"
)

func TestValidate_XtreamRequiresCredentials(t *testing.T) {
	t.Parallel()

	cfg := Settings{SourceMode: SourceModeXtream}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected validation error for missing xtream credentials")
	}
}

func TestValidate_DirectLoginRequiresDispatcharrCredentials(t *testing.T) {
	t.Parallel()

	cfg := Settings{SourceMode: SourceModeDirectLogin}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected validation error for missing Dispatcharr credentials")
	}
}

func TestValidate_M3UXMLTVRequiresURLs(t *testing.T) {
	t.Parallel()

	cfg := Settings{SourceMode: SourceModeM3UXMLTV}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected validation error for missing playlist and epg urls")
	}
}

func TestValidate_EPGRequiredForV1(t *testing.T) {
	t.Parallel()

	cfg := Settings{
		SourceMode: SourceModeM3UXMLTV,
		M3UURL:     "https://example.com/playlist.m3u",
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected validation error when epg url is missing")
	}
}

func TestValidate_XtreamConfigPasses(t *testing.T) {
	t.Parallel()

	cfg := Settings{
		SourceMode:      SourceModeXtream,
		XtreamBaseURL:   "https://dispatcharr.example.com",
		XtreamUsername:  "demo",
		XtreamPassword:  "secret",
		LiveTVEnabled:   true,
		ChannelRefreshH: DefaultChannelRefreshHours,
		EPGRefreshH:     DefaultEPGRefreshHours,
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid settings, got %v", err)
	}
}

func TestValidate_ExplicitSourceModeWinsOverLegacyAPIKey(t *testing.T) {
	t.Parallel()

	cfg := Settings{
		SourceMode:        SourceModeXtream,
		DispatcharrAPIKey: "legacy-key",
		XtreamBaseURL:     "https://provider.example.com",
		XtreamUsername:    "demo",
		XtreamPassword:    "secret",
		ChannelRefreshH:   DefaultChannelRefreshHours,
		EPGRefreshH:       DefaultEPGRefreshHours,
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid settings, got %v", err)
	}
}

func TestValidate_LegacyAPIKeyInfersAPIKeyBeforeDirectLogin(t *testing.T) {
	t.Parallel()

	cfg := Settings{
		DispatcharrURL:    "https://dispatcharr.example.com",
		DispatcharrAPIKey: "admin-api-key",
		ChannelRefreshH:   DefaultChannelRefreshHours,
		EPGRefreshH:       DefaultEPGRefreshHours,
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid API key settings, got %v", err)
	}
	if cfg.SourceMode != SourceModeAPIKey {
		t.Fatalf("expected API key source mode, got %q", cfg.SourceMode)
	}
}

func TestValidate_DirectLoginConfigPasses(t *testing.T) {
	t.Parallel()

	cfg := Settings{
		SourceMode:      SourceModeDirectLogin,
		DispatcharrURL:  "https://dispatcharr.example.com",
		DispatcharrUser: "demo",
		DispatcharrPass: "secret",
		LiveTVEnabled:   true,
		ChannelRefreshH: DefaultChannelRefreshHours,
		EPGRefreshH:     DefaultEPGRefreshHours,
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid settings, got %v", err)
	}
}

func TestGlobalConfigSchema_ContainsExpectedFields(t *testing.T) {
	t.Parallel()

	schema := GlobalConfigSchema()
	if len(schema) != 2 {
		t.Fatalf("expected two config schema entries, got %d", len(schema))
	}

	byKey := map[string]bool{}
	for _, item := range schema {
		byKey[item.GetKey()] = true
	}

	for _, key := range []string{"connection", "category_settings"} {
		if !byKey[key] {
			t.Fatalf("expected schema key %q", key)
		}
	}
}

func TestGlobalConfigSchemaOmitsHostOwnedSchedulingAndDynamicRouteControls(t *testing.T) {
	t.Parallel()

	connection := GlobalConfigSchema()[0]
	for _, removed := range []string{"live_tv_enabled", "channel_refresh_hours", "epg_refresh_hours"} {
		if strings.Contains(connection.GetJsonSchema(), `"`+removed+`"`) {
			t.Fatalf("connection schema exposes unsupported control %q", removed)
		}
		for _, field := range connection.GetAdminForm().GetFields() {
			if field.GetKey() == removed {
				t.Fatalf("admin form exposes unsupported control %q", removed)
			}
		}
	}
}

func TestUserConfigSchema_DeclaresCurrentPreferenceShape(t *testing.T) {
	t.Parallel()

	userSchema := UserConfigSchema()
	if len(userSchema) != 2 {
		t.Fatalf("expected two user config schema entries, got %d", len(userSchema))
	}

	byKey := map[string]bool{}
	for _, item := range userSchema {
		byKey[item.GetKey()] = true
	}
	for _, key := range []string{"preferences", "adminCategorySettings"} {
		if !byKey[key] {
			t.Fatalf("expected user schema key %q", key)
		}
	}

	preferences := mustFindSchema(t, UserConfigSchema(), "preferences")
	var schema map[string]any
	if err := json.Unmarshal([]byte(preferences.GetJsonSchema()), &schema); err != nil {
		t.Fatalf("decode preferences schema: %v", err)
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("expected preferences schema properties, got %q", preferences.GetJsonSchema())
	}
	for _, key := range []string{"favorites", "autoFavorites", "hiddenCategories", "sportsFavoriteTeams", "sportsFavoriteLeagues", "sportsPreferredChannels", "sportsPreferredNetworks", "sportsSpoilersHidden", "sportsPlayerSpoilersHidden", "featuredEvents", "keywordPasses", "recentSearches", "recentChannels", "continueWatching", "playback", "categoryParsing", "profileSelection", "customGroups", "customGroupMemberships", "savedLineups"} {
		if _, ok := properties[key]; !ok {
			t.Fatalf("expected preferences schema to declare %q", key)
		}
	}
	if _, ok := properties["auto_favorites"]; ok {
		t.Fatal("preferences schema should use the camelCase frontend preference keys")
	}
}

func TestUserConfigSchema_AcceptsProfileSelection(t *testing.T) {
	t.Parallel()

	manifest := &pluginv1.PluginManifest{UserConfigSchema: UserConfigSchema()}
	value := map[string]any{
		"profileSelection": map[string]any{
			"mode":       "selected",
			"profileIds": []any{"profile-ny", "profile-arabic"},
		},
	}
	if err := sdkconfig.ValidateManifestUserValue(manifest, "preferences", value); err != nil {
		t.Fatalf("expected profile selection to satisfy the SDK user config schema: %v", err)
	}
}

func TestUserConfigSchema_AcceptsSavedLineups(t *testing.T) {
	t.Parallel()

	manifest := &pluginv1.PluginManifest{UserConfigSchema: UserConfigSchema()}
	value := map[string]any{
		"savedLineups": []any{
			map[string]any{
				"id":              "my-news",
				"name":            "My News",
				"categoryId":      "dynamic:news",
				"hideFinalGroups": true,
			},
		},
	}
	if err := sdkconfig.ValidateManifestUserValue(manifest, "preferences", value); err != nil {
		t.Fatalf("expected saved lineups to satisfy the SDK user config schema: %v", err)
	}
}

func TestUserConfigSchema_DeclaresAdminCategorySettingsShape(t *testing.T) {
	t.Parallel()

	adminSettings := mustFindSchema(t, UserConfigSchema(), "adminCategorySettings")
	var schema map[string]any
	if err := json.Unmarshal([]byte(adminSettings.GetJsonSchema()), &schema); err != nil {
		t.Fatalf("decode admin category settings schema: %v", err)
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("expected admin category settings schema properties, got %q", adminSettings.GetJsonSchema())
	}
	for _, key := range []string{"mode", "delimiter", "virtualGroupLabel", "appDisplayName", "virtualGroupSource", "ecmEnabled", "ecmURL", "allowRecordingsByDefault", "recordingPrePadMinutes", "recordingPostPadMinutes", "recordingComskipEnabled", "onLaterEnabled", "sportsFirstPlayerEnabled", "hlsBufferSeconds", "sportsEnabled", "separateSportsApp", "sportsLibraryIds", "liveRewindEnabled", "liveRewindCacheGB", "liveRewindWindowMinutes", "liveRewindMinFreeGB", "liveRewindMaxChannels", "collapseDuplicateVirtualGroups", "flattenRedundantGroupWrappers", "inferChannelNameGroups", "categoryRenames", "categoryAliases", "featuredEventIds", "eventKeywords"} {
		if _, ok := properties[key]; !ok {
			t.Fatalf("expected admin category settings schema to declare %q", key)
		}
	}
	appDisplayName := properties["appDisplayName"].(map[string]any)
	if appDisplayName["default"] != "Live TV (Dispatcharr)" || appDisplayName["maxLength"] != float64(80) {
		t.Fatalf("expected appDisplayName default and max length, got %+v", appDisplayName)
	}
	if property, ok := properties["sportsFirstPlayerEnabled"].(map[string]any); !ok || property["default"] != false {
		t.Fatalf("expected sportsFirstPlayerEnabled schema default to be false, got %+v", properties["sportsFirstPlayerEnabled"])
	}
	if property, ok := properties["onLaterEnabled"].(map[string]any); !ok || property["default"] != true {
		t.Fatalf("expected onLaterEnabled schema default to be true, got %+v", properties["onLaterEnabled"])
	}
	if property, ok := properties["hlsBufferSeconds"].(map[string]any); !ok || property["default"] != float64(12) || property["minimum"] != float64(5) || property["maximum"] != float64(60) {
		t.Fatalf("expected hlsBufferSeconds schema bounds/default, got %+v", properties["hlsBufferSeconds"])
	}
	if property, ok := properties["flattenRedundantGroupWrappers"].(map[string]any); !ok || property["default"] != true {
		t.Fatalf("expected flattenRedundantGroupWrappers schema default to be true, got %+v", properties["flattenRedundantGroupWrappers"])
	}
	if additionalProperties, ok := schema["additionalProperties"].(bool); !ok || additionalProperties {
		t.Fatalf("expected admin category settings schema to reject unknown keys, got %+v", schema["additionalProperties"])
	}
}

func TestGlobalConfigSchema_AcceptsCompleteAdminSettings(t *testing.T) {
	t.Parallel()

	manifest := &pluginv1.PluginManifest{GlobalConfigSchema: GlobalConfigSchema()}
	value := map[string]any{
		"sportsGuide":                    map[string]any{"enabled": true, "groups": []any{map[string]any{"groupId": "nba", "leagueId": "nba", "mode": "matchup"}}, "overrides": []any{map[string]any{"channelId": "event-feed", "eventId": "espn:one"}, map[string]any{"channelId": "disabled-feed", "disabled": true}}},
		"mode":                           "delimiter",
		"delimiter":                      "pipe",
		"virtualGroupLabel":              "Things",
		"appDisplayName":                 "Live TV (Dispatcharr)",
		"virtualGroupSource":             "profile_group",
		"ecmEnabled":                     false,
		"ecmURL":                         "",
		"allowRecordingsByDefault":       true,
		"onLaterEnabled":                 false,
		"sportsFirstPlayerEnabled":       true,
		"hlsBufferSeconds":               12,
		"sportsEnabled":                  true,
		"separateSportsApp":              false,
		"sportsLibraryIds":               []any{1, 2},
		"liveRewindEnabled":              true,
		"liveRewindCacheGB":              5,
		"liveRewindWindowMinutes":        30,
		"liveRewindMinFreeGB":            2,
		"liveRewindMaxChannels":          20,
		"collapseDuplicateVirtualGroups": true,
		"flattenRedundantGroupWrappers":  true,
		"inferChannelNameGroups":         false,
		"categoryRenames":                []any{},
		"categoryAliases":                []any{},
		"featuredEventIds":               []any{},
		"eventKeywords":                  []any{},
	}
	if err := sdkconfig.ValidateManifestGlobalValue(manifest, "category_settings", value); err != nil {
		t.Fatalf("expected complete admin settings to satisfy the SDK global config schema: %v", err)
	}
}

func TestUserConfigSchema_DeclaresEventKeywordRuleOptions(t *testing.T) {
	t.Parallel()

	adminSettings := mustFindSchema(t, UserConfigSchema(), "adminCategorySettings")
	var schema map[string]any
	if err := json.Unmarshal([]byte(adminSettings.GetJsonSchema()), &schema); err != nil {
		t.Fatalf("decode admin category settings schema: %v", err)
	}
	properties := schema["properties"].(map[string]any)
	eventKeywords := properties["eventKeywords"].(map[string]any)
	items := eventKeywords["items"].(map[string]any)
	ruleProperties := items["properties"].(map[string]any)

	for _, key := range []string{"excludeKeywords", "eventSeries", "groupWindowMinutes"} {
		if _, ok := ruleProperties[key]; !ok {
			t.Fatalf("expected event keyword rule schema to declare %q", key)
		}
	}
	if property := ruleProperties["eventSeries"].(map[string]any); property["default"] != false {
		t.Fatalf("expected eventSeries default false, got %+v", property["default"])
	}
	if property := ruleProperties["groupWindowMinutes"].(map[string]any); property["default"] != float64(60) || property["minimum"] != float64(15) || property["maximum"] != float64(360) {
		t.Fatalf("expected groupWindowMinutes bounds/default, got %+v", property)
	}
}

func TestGlobalConfigSchema_SecretsAndStatusFields(t *testing.T) {
	t.Parallel()

	schema := GlobalConfigSchema()
	connection := mustFindSchema(t, schema, "connection")

	if !strings.Contains(connection.GetJsonSchema(), "writeOnly") {
		t.Fatalf("expected connection schema to declare writeOnly secret fields, got %q", connection.GetJsonSchema())
	}

	if connection.GetRequired() {
		t.Fatal("expected legacy connection schema to remain optional now that Dispatcharr Admin owns the source")
	}
}

func TestGlobalConfigSchema_UsesObjectSchemasForConfigurePayloads(t *testing.T) {
	t.Parallel()

	connection := mustFindSchema(t, GlobalConfigSchema(), "connection")
	var schema map[string]any
	if err := json.Unmarshal([]byte(connection.GetJsonSchema()), &schema); err != nil {
		t.Fatalf("decode connection schema: %v", err)
	}
	if schema["type"] != "object" {
		t.Fatalf("expected connection schema to be object-shaped, got %q", connection.GetJsonSchema())
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("expected connection schema properties, got %q", connection.GetJsonSchema())
	}
	for _, key := range []string{"source_mode", "base_url", "api_key", "channel_profile", "username", "password", "m3u_url", "epg_xml_url"} {
		if _, ok := properties[key]; !ok {
			t.Fatalf("expected connection schema property %q", key)
		}
	}
}

func TestGlobalConfigSchema_ProvidesAdminFormsForSiloUI(t *testing.T) {
	t.Parallel()

	connection := mustFindSchema(t, GlobalConfigSchema(), "connection")

	if connection.GetAdminForm() == nil || len(connection.GetAdminForm().GetFields()) != 8 {
		t.Fatalf("expected connection admin form fields, got %+v", connection.GetAdminForm())
	}

	if connection.GetAdminForm().GetFields()[0].GetControl().String() != "ADMIN_FORM_CONTROL_SELECT" {
		t.Fatalf("expected source mode field control, got %s", connection.GetAdminForm().GetFields()[0].GetControl().String())
	}
	if len(connection.GetAdminForm().GetFields()[0].GetOptions()) != 4 {
		t.Fatalf("expected direct/api-key/xtream/m3u options, got %+v", connection.GetAdminForm().GetFields()[0].GetOptions())
	}
	if connection.GetAdminForm().GetFields()[2].GetControl().String() != "ADMIN_FORM_CONTROL_PASSWORD" {
		t.Fatalf("expected api key field control, got %s", connection.GetAdminForm().GetFields()[2].GetControl().String())
	}
	fieldKeys := map[string]bool{}
	for _, field := range connection.GetAdminForm().GetFields() {
		fieldKeys[field.GetKey()] = true
	}
	for _, key := range []string{"base_url", "channel_profile", "username", "password", "m3u_url", "epg_xml_url"} {
		if !fieldKeys[key] {
			t.Fatalf("expected admin form field %q", key)
		}
	}
}

func TestCatalogCacheKeyChangesForDifferentSourceSettings(t *testing.T) {
	t.Parallel()

	direct := Settings{
		SourceMode:      SourceModeDirectLogin,
		DispatcharrURL:  "https://dispatcharr.example.com",
		DispatcharrUser: "demo",
	}
	xtream := Settings{
		SourceMode:     SourceModeXtream,
		XtreamBaseURL:  "https://dispatcharr.example.com",
		XtreamUsername: "demo",
	}

	if CatalogCacheKey(direct) == CatalogCacheKey(xtream) {
		t.Fatal("expected source settings to produce different catalog cache keys")
	}
	if CatalogCacheKey(direct) == "" {
		t.Fatal("expected non-empty catalog cache key")
	}
}

func mustFindSchema(t *testing.T, schema []*ConfigSchema, key string) *ConfigSchema {
	t.Helper()
	for _, item := range schema {
		if item.GetKey() == key {
			return item
		}
	}
	t.Fatalf("missing schema %q", key)
	return nil
}

func TestUserConfigSchema_AcceptsGuideBadgePreferences(t *testing.T) {
	t.Parallel()

	manifest := &pluginv1.PluginManifest{UserConfigSchema: UserConfigSchema()}
	accepted := map[string]any{
		"guideBadges":         map[string]any{"new": false, "repeat": true, "premiere": false, "live": true},
		"guideCategoryColors": true,
	}
	if err := sdkconfig.ValidateManifestUserValue(manifest, "preferences", accepted); err != nil {
		t.Fatalf("expected guide badge preferences to satisfy the SDK user config schema: %v", err)
	}
	for name, value := range map[string]map[string]any{
		"unknown badge":   {"guideBadges": map[string]any{"hd": true}},
		"non-bool badge":  {"guideBadges": map[string]any{"new": "yes"}},
		"non-bool colors": {"guideCategoryColors": "on"},
	} {
		if err := sdkconfig.ValidateManifestUserValue(manifest, "preferences", value); err == nil {
			t.Fatalf("%s: expected the schema to reject %v", name, value)
		}
	}
}

func TestValidateReportsTheFieldThatIsMissing(t *testing.T) {
	cases := []struct {
		name string
		cfg  Settings
		want string
	}{
		{"direct url", Settings{SourceMode: SourceModeDirectLogin}, FieldBaseURL},
		{"direct username", Settings{SourceMode: SourceModeDirectLogin, DispatcharrURL: "https://d.example.com"}, FieldUsername},
		{"direct password", Settings{SourceMode: SourceModeDirectLogin, DispatcharrURL: "https://d.example.com", DispatcharrUser: "a"}, FieldPassword},
		{"api key", Settings{SourceMode: SourceModeAPIKey, DispatcharrURL: "https://d.example.com"}, FieldAPIKey},
		{"xtream url", Settings{SourceMode: SourceModeXtream}, FieldBaseURL},
		{"xtream username", Settings{SourceMode: SourceModeXtream, XtreamBaseURL: "https://x.example.com"}, FieldUsername},
		{"xtream password", Settings{SourceMode: SourceModeXtream, XtreamBaseURL: "https://x.example.com", XtreamUsername: "u"}, FieldPassword},
		{"m3u", Settings{SourceMode: SourceModeM3UXMLTV}, FieldM3UURL},
		{"epg", Settings{SourceMode: SourceModeM3UXMLTV, M3UURL: "https://x.example.com/a.m3u"}, FieldEPGXMLURL},
	}
	for _, tc := range cases {
		cfg := tc.cfg
		err := cfg.Validate()
		if err == nil || FieldOf(err) != tc.want {
			t.Errorf("%s: want field %q, got %q (err=%v)", tc.name, tc.want, FieldOf(err), err)
		}
	}
	if FieldOf(nil) != "" || FieldOf(errors.New("x")) != "" {
		t.Error("FieldOf should be empty for non-field errors")
	}
}
