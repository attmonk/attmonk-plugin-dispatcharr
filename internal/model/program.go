package model

import (
	"strconv"

	"github.com/attmonk/silo-plugins/pkg/sportsguide"
)

type ProgramIdentity struct {
	UpstreamID string
	ChannelID  string
	Title      string
	StartUnix  int64
}

type Program struct {
	Generated  *sportsguide.Provenance `json:"generated,omitempty"`
	ID         string                  `json:"id"`
	ChannelID  string                  `json:"channelId"`
	Title      string                  `json:"title"`
	SubTitle   string                  `json:"subTitle,omitempty"`
	Summary    string                  `json:"summary,omitempty"`
	ImageURL   string                  `json:"imageUrl,omitempty"`
	Categories []string                `json:"categories,omitempty"`
	StartUnix  int64                   `json:"startUnix"`
	EndUnix    int64                   `json:"endUnix"`
	// Guide flags, set only when the EPG supplied them (XMLTV <new/>,
	// <previously-shown/>, <premiere/>, <live/>, or the matching fields in
	// Dispatcharr's grid and custom_properties). Never inferred from titles.
	IsNew         bool `json:"isNew,omitempty"`
	IsRepeat      bool `json:"isRepeat,omitempty"`
	IsPremiere    bool `json:"isPremiere,omitempty"`
	IsFlaggedLive bool `json:"isFlaggedLive,omitempty"`
}

func StableProgramID(identity ProgramIdentity) string {
	if normalize(identity.UpstreamID) != "" {
		return "program:" + normalize(identity.UpstreamID)
	}

	return "program:" + stableHash(identity.ChannelID+"|"+normalize(identity.Title)+"|"+strconv.FormatInt(identity.StartUnix, 10))
}
