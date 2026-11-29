package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	DefaultChannelRefreshHours = 24
	DefaultEPGRefreshHours     = 24
	MinimumDispatcharrVersion  = "0.27.1"
)

type SourceMode string

const (
	SourceModeDirectLogin SourceMode = "direct_login"
	SourceModeAPIKey      SourceMode = "api_key"
	SourceModeXtream      SourceMode = "xtream"
	SourceModeM3UXMLTV    SourceMode = "m3u_xmltv"
)

type Settings struct {
	SourceMode        SourceMode
	DispatcharrURL    string
	DispatcharrUser   string
	DispatcharrPass   string
	DispatcharrAPIKey string
	ChannelProfile    string
	ChannelProfiles   []string
	ChannelGroups     []string
	XtreamBaseURL     string
	XtreamUsername    string
	XtreamPassword    string
	M3UURL            string
	EPGXMLURL         string
	LiveTVEnabled     bool
	ChannelRefreshH   int
	EPGRefreshH       int
	ModeSwitchWarning string
	AdminSettings     json.RawMessage
}

func (s Settings) EffectiveSourceMode() SourceMode {
	if s.SourceMode != "" {
		return s.SourceMode
	}
	if strings.TrimSpace(s.DispatcharrAPIKey) != "" {
		return SourceModeAPIKey
	}
	if strings.TrimSpace(s.DispatcharrURL) != "" {
		return SourceModeDirectLogin
	}
	return ""
}

func (s *Settings) Validate() error {
	s.SourceMode = s.EffectiveSourceMode()

	switch s.SourceMode {
	case SourceModeDirectLogin:
		if strings.TrimSpace(s.DispatcharrURL) == "" {
			return fieldError(FieldBaseURL, "dispatcharr url is required")
		}
		if strings.TrimSpace(s.DispatcharrUser) == "" {
			return fieldError(FieldUsername, "dispatcharr username is required")
		}
		if strings.TrimSpace(s.DispatcharrPass) == "" {
			return fieldError(FieldPassword, "dispatcharr password is required")
		}
	case SourceModeAPIKey:
		if strings.TrimSpace(s.DispatcharrURL) == "" {
			return fieldError(FieldBaseURL, "dispatcharr url is required")
		}
		if strings.TrimSpace(s.DispatcharrAPIKey) == "" {
			return fieldError(FieldAPIKey, "dispatcharr api key is required")
		}
	case SourceModeXtream:
		if strings.TrimSpace(s.XtreamBaseURL) == "" {
			return fieldError(FieldBaseURL, "xtream base url is required")
		}
		if strings.TrimSpace(s.XtreamUsername) == "" {
			return fieldError(FieldUsername, "xtream username is required")
		}
		if strings.TrimSpace(s.XtreamPassword) == "" {
			return fieldError(FieldPassword, "xtream password is required")
		}
	case SourceModeM3UXMLTV:
		if strings.TrimSpace(s.M3UURL) == "" {
			return fieldError(FieldM3UURL, "m3u url is required")
		}
		if strings.TrimSpace(s.EPGXMLURL) == "" {
			return fieldError(FieldEPGXMLURL, "epg xml url is required")
		}
	default:
		return fieldError(FieldSourceMode, "source mode is required")
	}

	if s.ChannelRefreshH == 0 {
		s.ChannelRefreshH = DefaultChannelRefreshHours
	}
	if s.EPGRefreshH == 0 {
		s.EPGRefreshH = DefaultEPGRefreshHours
	}
	if s.ChannelRefreshH <= 0 {
		return fmt.Errorf("channel refresh interval must be positive")
	}
	if s.EPGRefreshH <= 0 {
		return fmt.Errorf("epg refresh interval must be positive")
	}

	return nil
}

func CatalogCacheKey(settings Settings) string {
	parts := []string{
		"catalog-v2",
		string(settings.EffectiveSourceMode()),
		strings.TrimSpace(settings.DispatcharrURL),
		strings.TrimSpace(settings.DispatcharrUser),
		strings.TrimSpace(settings.DispatcharrAPIKey),
		strings.TrimSpace(settings.ChannelProfile),
		strings.Join(normalizeStringSelection(settings.ChannelProfiles), ","),
		strings.Join(normalizeStringSelection(settings.ChannelGroups), ","),
		strings.TrimSpace(settings.XtreamBaseURL),
		strings.TrimSpace(settings.XtreamUsername),
		strings.TrimSpace(settings.M3UURL),
		strings.TrimSpace(settings.EPGXMLURL),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func normalizeStringSelection(values []string) []string {
	seen := map[string]bool{}
	normalized := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		normalized = append(normalized, value)
	}
	return normalized
}
