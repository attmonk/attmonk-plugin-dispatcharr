# Dispatcharr for Silo

Live TV, guide browsing, sports and Dispatcharr DVR in the ATTMonk Silo fork.
Built with Silo Plugin SDK v0.37.0. Support belongs in this ATTMonk repository;
upstream Silo does not support this integration.

Dispatcharr owns channels, output profiles, source health and recordings. This
plugin presents them in Silo and manages its playback sessions. ECM can be used
upstream for lineup and channel-group curation.

## Setup and source modes

Install the platform's `.silo-plugin.zip`, then configure a source in Dispatcharr
Admin. **Check Connection** tests draft settings without saving, refreshing the
guide or starting playback; blank saved secrets are retained.

| Mode | Configuration | Available features |
| --- | --- | --- |
| Dispatcharr Direct (recommended) | URL and Admin API key from System → Users → Edit User → API & XC | Channels, guide, available catalog and Dispatcharr DVR |
| Direct Connect | URL, username and password | Legacy Direct authentication |
| Xtream Codes | URL, username, password and EPG configuration | Live TV, guide and provider VOD/series metadata; no DVR |
| M3U/XMLTV | Playlist and XMLTV URLs | Live TV and guide |

Direct failures appear in status; they never silently switch source modes.
Without an XMLTV feed, Xtream guide reads use eight bounded `get_short_epg`
workers; failed channels are skipped and counted. Source changes rebuild caches.
The plugin supports one configured Dispatcharr-backed source.

Leave **Channel Profile** blank to import all profiles, or enter one ID/exact
name. Per-user profile selection filters the display, not channel entitlement.
Favorites, recent channels, hidden categories, custom groups and player settings
use Silo's per-user plugin configuration. Adjacent duplicate folder labels can
be collapsed without dropping channels.

## Playback and DVR

The ATTMonk host's authenticated loopback relay keeps live MPEG-TS, HLS playlists,
keys and provider credentials server-side. Shared sessions belong to the user and
profile; stop releases resources and abandoned leases expire after 75 seconds.
Explicit **Station alternatives** map equivalent feeds; lower priority wins and
startup can try another feed before sending bytes. Interrupted streams need
restarting. Credentialed non-HLS legacy file routes return
`stream_requires_hls` (422).

Compatible playback tries source codecs first, then one GPU conversion attempt;
it can also be selected manually. Host FFmpeg and `/dev/dri/renderD128` are
required. Output is H.264/AAC HLS up to 1080p/30 fps and 6 Mbps. Two GPU encoding
slots are shared with Xtream and HDHomeRun; decoding/scaling use the CPU and
there is no software encoder fallback. A viewer/profile gets one converted
channel per plugin. Startup has a 30-second budget.

**Live Rewind** is opt-in and Direct-only. Supported H.264 MPEG-TS is copied;
other supported inputs use GPU conversion. Defaults: 30-minute window, 5 GiB,
2 GiB free-space reserve and 20 copy buffers. Each managed ingest reserves its
own source. Cache administration covers copy and GPU histories.

Any signed-in user can schedule an EPG recording in Direct mode. Stopping or
deleting recordings requires admin access. Dispatcharr owns recording storage
and playback. Xtream and M3U/XMLTV have no DVR through this plugin.

## Refreshes and guide storage

The plugin asks the host to keep it running for sessions and loopback streams.
This requires a host that honors SDK `stay_running`; it does not enable crash
supervision or automatic startup.

Silo owns task cadence. Defaults are startup catalog sync, daily channel refresh
and guide refresh every six hours; administrator triggers take precedence.
Task keys are `dispatcharr-sync`, `dispatcharr-refresh-channels` and
`dispatcharr-refresh-epg`, qualified by Silo as
`plugin:<installation_id>:<task_key>`. Scheduled calls finish with the actual
refresh result. Manual, scheduled and guide-only work share one coordinator.

XMLTV is decoded incrementally with a 256 MiB limit. Failed guide reads, or a
drop below half the previous still-current programme count/channel coverage,
retain the last committed guide and report `status.epgWarning`. Connection or
source-mode changes accept a new guide. Stale metadata remains visible on failure.

The private `catalog-snapshot.sqlite` cache uses WAL on a local filesystem.
Refreshes commit lineup and guide together; health-only updates leave programme
rows alone. Legacy `catalog-snapshot.json` is imported in the background and
kept for rollback. Cache read failures return 503. Sports matching keeps a
derived in-memory index, separate from the persisted guide.

`GET /dispatcharr/api/guide` (alias `/dispatcharr/guide`) returns
`{"programs":[...]}` ordered by start time and programme ID:

| Query | Meaning |
| --- | --- |
| `channel_id`, `channel_ids` | One ID or comma-separated IDs; merged, maximum 2,000 |
| `start`, `end` | Unix seconds; programmes overlapping `[start,end)`; either bound may be omitted |

No filters exports the full guide. Invalid bounds or `start >= end` return 400.
A programme without an end matches by its start time. The app uses windowed
queries and lightweight `/dispatcharr/api/status` polling.

## Sports

Schedules and identities use [Sportarr](https://sportarr.net/docs/api), with
ESPN companion data and [Game Thumbs](https://github.com/sethwv/game-thumbs)
artwork fallbacks. Only confidently matched channels get live/upcoming actions.
Teams provides league/search browsing; My Sports keeps profile-scoped follows
for teams, fighters, leagues and players. Player suggestions use recently
observed team membership rather than assuming an old roster is current.

- **Sports guide** fills missing coverage with clearly marked pregame/game/
  postgame estimates. Provider EPG wins. Group hints and explicit event links
  resolve ambiguous matches; expired links never roll forward to another game.
  `sports-guide.sqlite` retains the last committed overlay. Renamed channels and
  entries over 24 hours old require regeneration.
- **Game companion** shows box scores, statistics and play-by-play where covered.
  Channel delay holds updates for up to five minutes, with profile defaults and
  channel overrides. A new delay buffers before revealing scores; Sync clock
  calibrates from the period/clock visible on your video.
- **Game moments** is opt-in. Delayed scoring, injury and final updates stay quiet
  during paused, rewound, hidden or spoiler-hidden playback. Temporary failures
  retain the last snapshot and create no alerts.
- **Game switching** defaults to Off. Suggest only offers Watch now; automatic
  switching gives five seconds' notice. Cancel snoozes two minutes; Stay here
  locks the channel; manual changes pause suggestions for 90 seconds. Hidden,
  paused, buffering, rewound and warming delayed playback suppress switching.
  Practice uses simulated games without tuning or saving preferences.
- **Sports splits** keep two/four streams and up to eight saved layouts per
  profile, subject to network and source capacity.
- **Sports replays** query only configured Silo Sports libraries accessible to
  the signed-in user. High-confidence matches use normal Silo watch routes;
  the plugin stores no Silo token or media path.

Events also groups guide-driven golf, Formula 1, combat and tennis coverage.
Keyword exclusions avoid replays/studio shows; coverage windows span 15–360
minutes. The plugin never creates or renames Dispatcharr channels.

## Host and access

The host stamps authenticated identity; admin APIs enforce roles independently
of hidden UI controls. Refresh, recording stop/delete and source settings are
admin-only. The app is `/dispatcharr`; health is `/dispatcharr/status` or
`/dispatcharr/api/status`. Route declarations live in [manifest.json](manifest.json).

The optional host Jellyfin bridge exports Live TV separately from the plugin
app. Optional calendar premiere shortcuts/reminders use expected metadata times,
not confirmed regional EPG airings, and work without DVR. They require the
ATTMonk premiere extension; ordinary playback does not.

### Dispatcharr API paths used

If Dispatcharr, an Xtream server or an M3U/XMLTV host sits behind an SSO proxy or reverse
proxy, the plugin's server-side requests must get through it, and some URLs are loaded by
browsers directly. [docs/upstream-api-paths.md](docs/upstream-api-paths.md) lists every path
the plugin calls, with its method, authentication and purpose, for building an allow-list.

## Development and releases

```sh
./scripts/verify-release.sh
go build ./...
go run . manifest
```

CI builds Linux amd64/arm64 and macOS arm64 packages containing `plugin` and
`manifest.json`. A `feat`/`fix` push to `main` automatically releases through the
`attmonk-ci` GitHub App and updates the catalog. Shared release instructions are
in ATTMonk catalog's `RELEASING.md`. License: [AGPL-3.0-or-later](LICENSE).
