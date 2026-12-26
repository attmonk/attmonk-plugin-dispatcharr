package mapping

import (
	"strings"
	"time"

	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/model"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/dispatcharr"
)

func MapDispatcharrChannel(channel dispatcharr.Channel, streamURL string) model.Channel {
	name := firstNonEmpty(channel.EffectiveName.String(), channel.Name.String())
	number := firstNonEmpty(channel.EffectiveChannelNumber.String(), channel.ChannelNumber.String())
	guideID := firstNonEmpty(channel.EffectiveTVGID.String(), channel.TVGID.String(), channel.UUID.String())
	categoryID := channel.EffectiveGroupID.String()

	return model.Channel{
		ID: model.StableChannelID(model.SourceModeDirectLogin, model.ChannelIdentity{
			UpstreamID: channel.UUID.String(),
			GuideID:    guideID,
			Name:       name,
			LogoURL:    channel.LogoURL.String(),
			StreamURL:  streamURL,
		}),
		SourceID:   model.LiveTVSourceID,
		Name:       name,
		Number:     number,
		GuideID:    guideID,
		LogoURL:    channel.LogoURL.String(),
		StreamURL:  streamURL,
		CategoryID: categoryID,
	}
}

func MapDispatcharrCategory(category dispatcharr.ChannelGroup) model.Category {
	return model.Category{ID: category.ID.String(), Name: category.Name.String(), Kind: "live"}
}

func MapDispatcharrVODCategory(category dispatcharr.VODCategory) model.Category {
	kind := "vod"
	if strings.EqualFold(category.CategoryType.String(), "series") {
		kind = "series"
	}
	return model.Category{ID: category.ID.String(), Name: category.Name.String(), Kind: kind}
}

func MapDispatcharrProgram(channelID string, program dispatcharr.Program) model.Program {
	startUnix := parseDispatcharrTime(program.StartTime.String())
	rawCategories := dedupeGuideCategories(append(append([]string{}, program.Categories...), program.CustomProperties.Categories...))
	title, subTitle, categories := guideDisplayTitleAndSubTitle(program.Title.String(), program.SubTitle.String(), rawCategories)
	artwork := dispatcharrProgramArtworkURL(program.CustomProperties)
	if artwork == "" {
		artwork = dispatcharrProgramArtworkURL(dispatcharr.ProgramCustomProperties{
			Icon:   program.Icon,
			Images: program.Images,
		})
	}
	return model.Program{
		ID: model.StableProgramID(model.ProgramIdentity{
			UpstreamID: program.ID.String() + "|" + channelID,
			ChannelID:  channelID,
			Title:      title,
			StartUnix:  startUnix,
		}),
		ChannelID:  channelID,
		Title:      title,
		SubTitle:   subTitle,
		Summary:    program.Description.String(),
		ImageURL:   artwork,
		Categories: categories,
		StartUnix:  startUnix,
		EndUnix:    parseDispatcharrTime(program.EndTime.String()),

		IsNew:         bool(program.CustomProperties.New) || bool(program.IsNew),
		IsRepeat:      bool(program.CustomProperties.PreviouslyShown) || bool(program.IsPreviouslyShown),
		IsPremiere:    bool(program.CustomProperties.Premiere) || bool(program.IsPremiere),
		IsFlaggedLive: bool(program.CustomProperties.Live) || bool(program.IsLive),
	}
}

func dispatcharrProgramArtworkURL(properties dispatcharr.ProgramCustomProperties) string {
	artwork := properties.Icon.String()
	poster := ""
	for _, image := range properties.Images {
		url := image.URL.String()
		if url == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(image.Type.String())) {
		case "backdrop", "background", "landscape":
			return url
		case "poster":
			if poster == "" {
				poster = url
			}
		default:
			if artwork == "" {
				artwork = url
			}
		}
	}
	return firstNonEmpty(poster, artwork)
}

func MapDispatcharrMovie(movie dispatcharr.Movie, streamURL string) model.VODItem {
	return model.VODItem{
		ID:          "movie:" + firstNonEmpty(movie.UUID.String(), movie.ID.String()),
		Name:        movie.Name.String(),
		CategoryID:  movie.CategoryID.String(),
		PosterURL:   firstNonEmpty(movie.Logo.CacheURL.String(), movie.Logo.URL.String()),
		Rating:      movie.Rating.String(),
		StreamURL:   streamURL,
		Description: movie.Description.String(),
	}
}

func MapDispatcharrSeries(series dispatcharr.Series, streamURL string) model.SeriesItem {
	return model.SeriesItem{
		ID:          "series:" + firstNonEmpty(series.UUID.String(), series.ID.String()),
		Name:        series.Name.String(),
		CategoryID:  series.CategoryID.String(),
		PosterURL:   firstNonEmpty(series.Logo.CacheURL.String(), series.Logo.URL.String()),
		Rating:      series.Rating.String(),
		ReleaseDate: series.Year.String(),
		Description: series.Description.String(),
	}
}

func parseDispatcharrTime(value string) int64 {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	layouts := []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05"}
	for _, layout := range layouts {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			return parsed.Unix()
		}
	}
	return 0
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
