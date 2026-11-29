package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/cache"
	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/model"
)

// The player's "This game" list reads the channel matches that /api/sports
// already returns for each event, and offers a channel when the server's
// confidence for it is "high" or "medium" (or, unlabelled, at the server's
// minimum score). These tests pin the contract that list depends on, so a
// server change cannot quietly widen it.

func TestThisGameListContractKeepsOnlyMediumOrBetterMatches(t *testing.T) {
	now := time.Date(2026, time.November, 29, 20, 0, 0, 0, time.UTC)
	selected := selectSportsEvents([]SportsEvent{{
		ID: "game", LeagueID: "nba", Live: true, StartUnix: now.Add(-30 * time.Minute).Unix(),
		Channels: []SportsChannelMatch{
			{ID: "home", Name: "Home feed", Confidence: "high", Score: 120},
			{ID: "away", Name: "Away feed", Confidence: "medium", Score: 80},
			{ID: "guess", Name: "Ancillary guess", Confidence: "low", Score: 70},
			{ID: "legacy", Name: "No confidence recorded", Score: 75},
			{ID: "weak", Name: "No confidence, weak score", Score: 10},
		},
	}}, now)
	if len(selected) != 1 {
		t.Fatalf("expected the game to stay in the payload: %+v", selected)
	}
	got := []string{}
	for _, match := range selected[0].Channels {
		got = append(got, match.ID)
	}
	if strings.Join(got, ",") != "home,away,legacy" {
		t.Fatalf("only medium-or-better matches may reach the player, got %v", got)
	}
}

func TestThisGameListContractThroughRouteMarksCurrentChannelAndLeaksNothing(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	const secretStream = "http://provider.invalid/live/viewer-user/s3cr3t-pass/4242.ts"
	store := cache.NewStore()
	store.SetAdminSettings(json.RawMessage(`{"sportsEnabled":true}`))
	if err := store.Replace(cache.Snapshot{ConfigKey: "source-a", Catalog: model.CatalogState{
		Source: model.LiveTVSource(model.SourceModeXtream),
		Channels: []model.Channel{
			{ID: "home", Name: "NBA | Boston Celtics @ New York Knicks HOME", Number: "201", LogoURL: "https://img.example/home.png", StreamURL: secretStream, CategoryID: "nba", CategoryName: "NBA"},
			{ID: "away", Name: "NBA | Boston Celtics @ New York Knicks AWAY", Number: "202", StreamURL: secretStream, CategoryID: "nba", CategoryName: "NBA"},
			{ID: "other", Name: "NHL | Buffalo Sabres @ Pittsburgh Penguins", Number: "300", StreamURL: secretStream, CategoryID: "nhl", CategoryName: "NHL"},
		},
		Programs: []model.Program{
			{ID: "p1", ChannelID: "home", Title: "Boston Celtics at New York Knicks", StartUnix: now.Add(-30 * time.Minute).Unix(), EndUnix: now.Add(2 * time.Hour).Unix()},
			{ID: "p2", ChannelID: "away", Title: "Boston Celtics at New York Knicks", StartUnix: now.Add(-30 * time.Minute).Unix(), EndUnix: now.Add(2 * time.Hour).Unix()},
		},
	}}); err != nil {
		t.Fatal(err)
	}
	server := NewHTTPRoutesServer(store)
	server.sportsProvider = staticSportsProvider{events: []SportsEvent{{
		ID: "espn:game", ProviderSource: "ESPN", LeagueID: "nba", LeagueName: "NBA", Name: "Boston Celtics at New York Knicks",
		Home: SportsTeam{Name: "New York Knicks"}, Away: SportsTeam{Name: "Boston Celtics"},
		Live: true, Status: "in", StartUnix: now.Add(-30 * time.Minute).Unix(),
	}}}
	server.rebuildSportsPayload(false)

	response, err := server.handleSports(context.Background(), &pluginv1.HandleHTTPRequest{Method: http.MethodGet, Headers: map[string]string{"X-Silo-User-Role": "user"}})
	if err != nil || response.GetStatusCode() != http.StatusOK {
		t.Fatalf("sports response: %v %v", response.GetStatusCode(), err)
	}
	body := string(response.GetBody())
	for _, secret := range []string{secretStream, "s3cr3t-pass", "viewer-user", "provider.invalid"} {
		if strings.Contains(body, secret) {
			t.Fatalf("sports payload leaked %q", secret)
		}
	}
	var payload struct {
		Events []struct {
			ID       string                   `json:"id"`
			Channels []map[string]interface{} `json:"channels"`
		} `json:"events"`
	}
	if err := json.Unmarshal(response.GetBody(), &payload); err != nil {
		t.Fatal(err)
	}
	var channels []map[string]interface{}
	for _, event := range payload.Events {
		if event.ID == "espn:game" {
			channels = event.Channels
		}
	}
	if len(channels) < 2 {
		t.Fatalf("both feeds of the game must be listed: %+v", payload.Events)
	}
	allowed := map[string]bool{"id": true, "name": true, "categoryName": true, "logoUrl": true, "reason": true, "evidence": true, "confidence": true, "score": true}
	found := map[string]bool{}
	for _, channel := range channels {
		for key := range channel {
			if !allowed[key] {
				t.Fatalf("channel match exposes unexpected field %q: %+v", key, channel)
			}
		}
		// The player offers a channel labelled "high" or "medium". Guide-derived
		// matches carry no label, only a score at or above the server minimum
		// (28), and the player accepts those on the same terms.
		confidence, _ := channel["confidence"].(string)
		score, _ := channel["score"].(float64)
		if confidence == "low" || (confidence == "" && score < sportsChannelMinimumScore) {
			t.Fatalf("channel %v is below medium confidence: %v (score %v)", channel["id"], confidence, score)
		}
		if id, _ := channel["id"].(string); id != "" {
			found[id] = true
		}
	}
	// The viewer's current channel is part of the list, so the player can mark it.
	if !found["home"] || !found["away"] || found["other"] {
		t.Fatalf("expected exactly the two feeds of this game, got %v", found)
	}
}
