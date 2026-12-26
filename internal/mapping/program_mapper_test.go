package mapping

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/dispatcharr"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/xmltv"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/upstream/xtream"
)

func TestMapXtreamProgramProducesStableProgramModel(t *testing.T) {
	t.Parallel()

	program := MapXtreamProgram("xtream:1001", xtream.EPGListing{ID: "epg-1", Title: "Morning News", Description: "Top headlines.", StartTimestamp: "1700000000", StopTimestamp: "1700003600"})
	if program.ID != "program:epg-1" {
		t.Fatalf("expected program id, got %q", program.ID)
	}
	if program.ChannelID != "xtream:1001" || program.Title != "Morning News" || program.Summary != "Top headlines." {
		t.Fatalf("unexpected program mapping: %+v", program)
	}
	if program.StartUnix != 1700000000 || program.EndUnix != 1700003600 {
		t.Fatalf("unexpected program timing: %+v", program)
	}
}

func TestMapDispatcharrProgramPreservesRichSearchCategories(t *testing.T) {
	t.Parallel()

	var upstream dispatcharr.Program
	if err := json.Unmarshal([]byte(`{"id":"epg-1","title":"WNBA Basketball: Indiana Fever at Chicago Sky","start_time":"2026-08-25T20:00:00Z","end_time":"2026-08-25T22:00:00Z","custom_properties":{"categories":["Sports event","Basketball"]}}`), &upstream); err != nil {
		t.Fatalf("decode Dispatcharr rich program: %v", err)
	}
	program := MapDispatcharrProgram("dispatcharr:espn", upstream)
	if len(program.Categories) != 2 || program.Categories[0] != "Sports event" || program.Categories[1] != "Basketball" {
		t.Fatalf("expected Dispatcharr sports categories to survive mapping, got %+v", program.Categories)
	}
}

func TestMapDispatcharrProgramPreservesProgramArtwork(t *testing.T) {
	t.Parallel()

	// Fixture mirrors Dispatcharr's ProgramSearchResultSerializer contract and
	// XMLTV custom_properties extraction (icon plus images[{url,type}]).
	payload, err := os.ReadFile("testdata/dispatcharr-program-search-artwork.json")
	if err != nil {
		t.Fatalf("read Dispatcharr program search fixture: %v", err)
	}
	var result dispatcharr.ProgramSearchResult
	if err := json.Unmarshal(payload, &result); err != nil {
		t.Fatalf("decode Dispatcharr artwork program: %v", err)
	}
	program := MapDispatcharrProgram("dispatcharr:music", result.Program)
	if program.ImageURL != "https://images.example/backdrop.jpg" {
		t.Fatalf("expected the landscape program image to survive mapping, got %q", program.ImageURL)
	}
}

func TestDispatcharrProgramArtworkURLPriority(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		properties dispatcharr.ProgramCustomProperties
		want       string
	}{
		{name: "icon only", properties: dispatcharr.ProgramCustomProperties{Icon: "icon"}, want: "icon"},
		{name: "poster over icon", properties: dispatcharr.ProgramCustomProperties{Icon: "icon", Images: []dispatcharr.ProgramImage{{URL: "poster", Type: "poster"}}}, want: "poster"},
		{name: "backdrop over poster", properties: dispatcharr.ProgramCustomProperties{Images: []dispatcharr.ProgramImage{{URL: "poster", Type: "poster"}, {URL: "backdrop", Type: "backdrop"}}}, want: "backdrop"},
		{name: "landscape alias", properties: dispatcharr.ProgramCustomProperties{Images: []dispatcharr.ProgramImage{{URL: "wide", Type: "landscape"}}}, want: "wide"},
		{name: "blank ignored", properties: dispatcharr.ProgramCustomProperties{Icon: "icon", Images: []dispatcharr.ProgramImage{{URL: "", Type: "backdrop"}}}, want: "icon"},
		{name: "unknown fallback", properties: dispatcharr.ProgramCustomProperties{Images: []dispatcharr.ProgramImage{{URL: "generic", Type: "banner"}}}, want: "generic"},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := dispatcharrProgramArtworkURL(test.properties); got != test.want {
				t.Fatalf("dispatcharrProgramArtworkURL() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestMapXMLTVProgrammePreservesSportsCategories(t *testing.T) {
	t.Parallel()

	doc, err := xmltv.Parse([]byte(`<tv><programme channel="espn.us" start="20260825200000 +0000" stop="20260825230000 +0000"><title>College Football: Alabama at Indiana</title><category>Sports event</category><category>Football</category></programme></tv>`))
	if err != nil || len(doc.Programmes) != 1 {
		t.Fatalf("expected one parsed XMLTV programme, got %+v, %v", doc.Programmes, err)
	}
	program := MapXMLTVProgramme("m3u:espn", doc.Programmes[0])
	if len(program.Categories) != 2 || program.Categories[0] != "Sports event" || program.Categories[1] != "Football" {
		t.Fatalf("expected XMLTV sports categories to survive mapping, got %+v", program.Categories)
	}
}

func TestMapDispatcharrProgramOmitsPlaceholderTitles(t *testing.T) {
	t.Parallel()

	program := MapDispatcharrProgram("dispatcharr:news", dispatcharr.Program{
		ID:        "epg-empty",
		Title:     "Data not available",
		StartTime: "2026-09-21T12:00:00Z",
		EndTime:   "2026-09-21T13:00:00Z",
	})
	if program.Title != "" {
		t.Fatalf("placeholder titles must not be stored as guide data, got %q", program.Title)
	}
	if KeepGuideProgram(program) {
		t.Fatal("placeholder programs must be dropped from the catalog")
	}
}

func TestMapDispatcharrProgramUsesMatchupSubtitleWhenTitleIsGeneric(t *testing.T) {
	t.Parallel()

	program := MapDispatcharrProgram("dispatcharr:espn", dispatcharr.Program{
		ID:        "epg-cfb",
		Title:     "College Football",
		SubTitle:  "Michigan at Iowa",
		StartTime: "2026-09-26T19:30:00Z",
		EndTime:   "2026-09-26T23:00:00Z",
	})
	if program.Title != "Michigan at Iowa" {
		t.Fatalf("generic league title must yield to the matchup subtitle, got %q", program.Title)
	}
	if len(program.Categories) != 1 || program.Categories[0] != "College Football" {
		t.Fatalf("expected the league label to stay available, got %+v", program.Categories)
	}

	episode := MapDispatcharrProgram("dispatcharr:comedy", dispatcharr.Program{
		ID:       "epg-episode",
		Title:    "The Simpsons",
		SubTitle: "Homer vs. the Eighteenth Amendment",
	})
	if episode.Title != "The Simpsons" {
		t.Fatalf("episode subtitles must stay off the programme title, got %q", episode.Title)
	}
}

func TestMapDispatcharrProgramUsesSubtitleWhenTitleIsPlaceholder(t *testing.T) {
	t.Parallel()

	program := MapDispatcharrProgram("dispatcharr:news", dispatcharr.Program{
		ID:        "epg-subtitle",
		Title:     "Data not available",
		SubTitle:  "Nightly News",
		StartTime: "2026-09-21T12:00:00Z",
		EndTime:   "2026-09-21T13:00:00Z",
	})
	if program.Title != "Nightly News" || !KeepGuideProgram(program) {
		t.Fatalf("real subtitles must replace placeholder titles, got %+v", program)
	}
}

func TestMapXMLTVProgrammeOmitsUntitledEntries(t *testing.T) {
	t.Parallel()

	doc, err := xmltv.Parse([]byte(`<tv><programme channel="news.hd" start="20260921120000 +0000" stop="20260921130000 +0000"><title></title></programme></tv>`))
	if err != nil || len(doc.Programmes) != 1 {
		t.Fatalf("expected one parsed XMLTV programme, got %+v, %v", doc.Programmes, err)
	}
	program := MapXMLTVProgramme("m3u:news", doc.Programmes[0])
	if program.Title != "" || KeepGuideProgram(program) {
		t.Fatalf("untitled XMLTV programmes must not become fake guide rows, got %+v", program)
	}
}

func TestMapXMLTVProgrammePreservesProgramIcon(t *testing.T) {
	t.Parallel()

	doc, err := xmltv.Parse([]byte(`<tv><programme channel="music.us" start="20260825200000 +0000" stop="20260825230000 +0000"><title>Festival Special</title><icon src="https://images.example/festival.jpg" /></programme></tv>`))
	if err != nil || len(doc.Programmes) != 1 {
		t.Fatalf("expected one parsed XMLTV programme, got %+v, %v", doc.Programmes, err)
	}
	program := MapXMLTVProgramme("m3u:music", doc.Programmes[0])
	if program.ImageURL != "https://images.example/festival.jpg" {
		t.Fatalf("expected XMLTV programme artwork to survive mapping, got %q", program.ImageURL)
	}
}

func TestMapXMLTVProgrammeCarriesGuideFlags(t *testing.T) {
	t.Parallel()

	doc, err := xmltv.Parse([]byte(`<tv>
  <programme start="20231114221320 +0000" stop="20231114231320 +0000" channel="a">
    <title>Flagged</title><new/><previously-shown/><premiere/><live/>
  </programme>
  <programme start="20231114231320 +0000" stop="20231115001320 +0000" channel="a">
    <title>New Episode</title>
  </programme>
</tv>`))
	if err != nil {
		t.Fatalf("parse xmltv: %v", err)
	}
	flagged := MapXMLTVProgramme("channel:a", doc.Programmes[0])
	if !flagged.IsNew || !flagged.IsRepeat || !flagged.IsPremiere || !flagged.IsFlaggedLive {
		t.Fatalf("expected all four flags, got %+v", flagged)
	}
	plain := MapXMLTVProgramme("channel:a", doc.Programmes[1])
	if plain.IsNew || plain.IsRepeat || plain.IsPremiere || plain.IsFlaggedLive {
		t.Fatalf("badges must come from elements, never from a title that says New, got %+v", plain)
	}
}

func TestMapDispatcharrProgramCarriesGuideFlags(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, custom                        string
		isNew, isRepeat, isPremiere, isLive bool
	}{
		{"all flags", `{"new":true,"previously_shown":true,"premiere":true,"live":true}`, true, true, true, true},
		{"new only", `{"new":true,"premiere_text":"Season premiere"}`, true, false, false, false},
		{"repeat with details", `{"previously_shown":true,"previously_shown_details":{"start":"20230101000000"}}`, false, true, false, false},
		{"lenient values", `{"new":"true","live":1,"premiere":"no","previously_shown":null}`, true, false, false, true},
		{"absent", `{"categories":["News"]}`, false, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var upstream dispatcharr.Program
			body := `{"id":"epg-1","title":"Show","start_time":"2026-08-25T20:00:00Z","end_time":"2026-08-25T21:00:00Z","custom_properties":` + tc.custom + `}`
			if err := json.Unmarshal([]byte(body), &upstream); err != nil {
				t.Fatalf("decode program: %v", err)
			}
			program := MapDispatcharrProgram("dispatcharr:1", upstream)
			if program.IsNew != tc.isNew || program.IsRepeat != tc.isRepeat || program.IsPremiere != tc.isPremiere || program.IsFlaggedLive != tc.isLive {
				t.Fatalf("flags new=%v repeat=%v premiere=%v live=%v, want %+v", program.IsNew, program.IsRepeat, program.IsPremiere, program.IsFlaggedLive, tc)
			}
		})
	}
}

func TestProgramFlagsSerializeOnlyWhenSet(t *testing.T) {
	t.Parallel()

	plain, err := json.Marshal(MapXMLTVProgramme("c", xmltv.Programme{Title: "Plain", Start: "20231114221320 +0000"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"isNew", "isRepeat", "isPremiere", "isFlaggedLive"} {
		if strings.Contains(string(plain), key) {
			t.Fatalf("%s should be omitted when unset: %s", key, plain)
		}
	}
	flagged, err := json.Marshal(MapXMLTVProgramme("c", xmltv.Programme{Title: "Flagged", Start: "20231114221320 +0000", New: &xmltv.Flag{}, PreviouslyShown: &xmltv.Flag{}, Premiere: &xmltv.Flag{}, Live: &xmltv.Flag{}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"isNew":true`, `"isRepeat":true`, `"isPremiere":true`, `"isFlaggedLive":true`} {
		if !strings.Contains(string(flagged), key) {
			t.Fatalf("missing %s: %s", key, flagged)
		}
	}
}

func TestMapDispatcharrProgramReadsTopLevelGridFlagsAndSubTitle(t *testing.T) {
	t.Parallel()

	var upstream dispatcharr.Program
	body := `{"id":"41458422","title":"Bluey","sub_title":"Sleepytime","description":"Bingo sleeps in her own bed.","start_time":"2026-12-25T06:05:00Z","end_time":"2026-12-25T06:25:00Z","tvg_id":"DisneyJuniorPacific.us","is_new":true,"is_live":true,"is_premiere":true,"is_previously_shown":true,"icon":"https://images.example/bluey.jpg"}`
	if err := json.Unmarshal([]byte(body), &upstream); err != nil {
		t.Fatalf("decode grid program: %v", err)
	}
	program := MapDispatcharrProgram("dispatcharr:kids", upstream)
	if program.Title != "Bluey" || program.SubTitle != "Sleepytime" {
		t.Fatalf("unexpected title/subtitle: %+v", program)
	}
	if program.ImageURL != "https://images.example/bluey.jpg" {
		t.Fatalf("expected top-level icon fallback, got %q", program.ImageURL)
	}
	if !program.IsNew || !program.IsRepeat || !program.IsPremiere || !program.IsFlaggedLive {
		t.Fatalf("expected top-level grid flags to map cleanly, got %+v", program)
	}

	promoted := MapDispatcharrProgram("dispatcharr:espn", dispatcharr.Program{
		ID:       "epg-cfb",
		Title:    "College Football",
		SubTitle: "Michigan at Iowa",
	})
	if promoted.Title != "Michigan at Iowa" || promoted.SubTitle != "" {
		t.Fatalf("promoted matchup subtitle must not duplicate into SubTitle: %+v", promoted)
	}
}
