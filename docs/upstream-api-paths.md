# Upstream API paths

For admins who put Dispatcharr, an Xtream server, an M3U/XMLTV host or Sportarr behind an SSO
proxy or reverse proxy. This lists every outbound request the plugin makes, so you can allow them.
Every path comes from the code; the **Source** column is the file and line that builds it.
Paths marked **Browser** are loaded by the viewer's browser, not by the plugin.

Hostnames below are placeholders such as `https://dispatcharr.example`. If your server lives under a
path prefix (`https://example.test/dispatcharr/`), the plugin keeps the prefix for Dispatcharr and for
Xtream's `player_api.php`, `live/` and `movie/` paths. The one exception is the Xtream guide
(`/xmltv.php`), which replaces the prefix (see the [Xtream](#xtream) table).

Contents: [What must bypass SSO](#what-must-bypass-sso) · [Dispatcharr](#dispatcharr) ·
[Xtream](#xtream) · [M3U and XMLTV](#m3u-and-xmltv) · [Sportarr](#sportarr) ·
[Other public services](#other-public-services)

## What must bypass SSO

The plugin runs inside Silo Server and calls its providers **server-side**. It has no browser
session with them, sends no cookies and cannot complete an interactive login. Anything an SSO proxy
would answer with a redirect to a login page has to be let through, or accept a credential the
plugin can send. The paths to allow are:

- **Dispatcharr:** everything under `/api/` in the [Dispatcharr tables](#dispatcharr). The plugin
  authenticates these itself: `Authorization: Bearer <JWT>` after a login, or `X-API-Key` plus
  `Authorization: ApiKey` in API key mode. A proxy that wants its own `Authorization` header or
  cookie on these paths will break them.
- **Dispatcharr streams:** `/proxy/ts/stream/<uuid>` and `/proxy/vod/movie/<uuid>` are requested
  with **no credentials at all**, so they cannot sit behind a proxy that demands them. They are
  fetched both by the plugin and by browsers (see below).
- **Xtream:** `/player_api.php`, `/xmltv.php`, `/live/…` and `/movie/…`. Credentials travel in the
  query string or the path, so no header-based proxy auth can be added.
- **M3U and XMLTV:** the exact playlist and guide URLs you configured, plus every stream URL inside
  the playlist.
- **Sportarr:** nothing to configure. The plugin uses the public Sportarr API only and has no
  setting for another address (see [Sportarr](#sportarr)).

**Browsers also contact some provider URLs directly.** The plugin does not proxy these when the URL
carries no secret. It either redirects the browser to the provider (HTTP 302) or hands the URL to
the page, and the browser loads it with whatever cookies it has for that host:

- `/proxy/ts/stream/<uuid>` on Dispatcharr. The player page asks the plugin for
  `/dispatcharr/stream?channel_id=…`, and the plugin answers 302 to this URL, or returns the URL as
  JSON for `?resolve=json` (`internal/plugin/stream_proxy.go:88`). This applies to Dispatcharr
  Direct Connect and API key mode, where the stream URL holds no credentials. Xtream and
  credentialed M3U URLs are relayed by the plugin instead.
- `/proxy/vod/movie/<uuid>` on Dispatcharr, the same way, from `/dispatcharr/vod/stream`.
- Channel logos, VOD posters and programme images (`<img>` loads from the provider's URL).
- A Dispatcharr recording's file link, which opens in a new tab with no `Authorization` header.
- The ECM page, if an admin sets an ECM URL: the admin page embeds it in an `<iframe>`
  (`internal/plugin/ui/admin.js:943`). That URL is whatever the admin typed.

If an SSO proxy blocks these, logos go missing, live and movie playback fail, and the recording
**Playback** button shows the proxy's login page. Allow them for your users' browsers, or put the
art behind a host that does not require sign-in. The plugin also tells the Silo host which stream
hosts to allow and whether a stream is `redirect` or `server` mode
(`internal/plugin/livetv_contract.go:60`, `:121`). The host may fetch the stream URL itself, so
allow these paths from the Silo host as well as from browsers. What the host does with that answer
is outside this repo.

**Symptoms of SSO getting in the way.** The Dispatcharr and Xtream API clients follow a redirect
only if it stays on the host you configured (same host name, ignoring case and a trailing dot). A
login redirect on that host usually ends as an HTML page. The Dispatcharr client reports
"dispatcharr returned HTML instead of JSON from `<endpoint>`"
(`internal/upstream/dispatcharr/client.go:72`). The one exception is the version check, which
treats an HTML answer as "unknown version" and carries on (`internal/app/sync.go:438`). Xtream
reports a JSON decode error. A redirect to another host, such as an identity provider's login page,
is refused with "redirect to a different host refused". Request errors drop the URL
(`sharedhttp.RedactErrorURL`, for example `internal/upstream/xtream/client.go:140`), so the
message names the endpoint, not your host.

## Dispatcharr

Dispatcharr needs version 0.27.1 or newer (`internal/config/settings.go:14`). The client sends
`Accept: application/json` and `User-Agent: Silo Dispatcharr Plugin`
(`internal/upstream/dispatcharr/client.go:437`). Each request has a 30-second limit. List endpoints
are paginated: the plugin follows each `next` link, but only to the same scheme and host
(`internal/upstream/dispatcharr/client.go:223`, `:627`).

Both Dispatcharr source modes, **Direct Connect** (login) and **API key**, go through this one
client. The Xtream and M3U/XMLTV modes do not call these paths.

### Authentication

| Mode | What the plugin sends | Source |
| --- | --- | --- |
| Direct login | `POST /api/accounts/token/` with a JSON body of username and password. Then `Authorization: Bearer <access token>` on each request. | `internal/upstream/dispatcharr/client.go:486`, `:608` |
| API key | `X-API-Key: <key>` **and** `Authorization: ApiKey <key>` on every request. No login call. | `internal/upstream/dispatcharr/client.go:598` |
| Token renewal | On a 401, `POST /api/accounts/token/refresh/` with a JSON body of the refresh token, then a fresh login if that fails. The failed request is retried once. | `internal/upstream/dispatcharr/client.go:538`, `:579` |

Credentials are never sent in a Dispatcharr URL. Stream, logo and recording-file requests carry no
credentials (see the second table).

### API calls

`GET` unless stated.

| Method and path | Query / body | What it is for, and when | Source |
| --- | --- | --- | --- |
| `POST /api/accounts/token/` | JSON `username`, `password` | Direct login only. Before the first call, and after a failed refresh. | `internal/upstream/dispatcharr/client.go:486` |
| `POST /api/accounts/token/refresh/` | JSON `refresh` | Direct login only. After a 401. | `internal/upstream/dispatcharr/client.go:538` |
| `/api/accounts/users/me/` | | The admin page's "Test connection" and its save check. Also, during sync, when Dispatcharr has no channel profiles; and when the Recordings tab asks whether the account may schedule (permission level 10 or higher). | `internal/upstream/dispatcharr/client.go:47`, `:102`; `internal/plugin/routes.go:1262`, `:1264`, `:857`; `internal/app/sync.go:142` |
| `/api/core/version/` | | Version check at the start of every catalog sync, channel refresh and guide refresh. An HTML answer is tolerated, so a proxy login page does not fail this one call. | `internal/upstream/dispatcharr/client.go:52`; `internal/app/sync.go:114`, `:435`, `:888` |
| `/api/channels/channels/` | paginated | Channel list on every sync and guide refresh. Also each time a recording is scheduled, to find the channel's Dispatcharr ID. | `internal/upstream/dispatcharr/client.go:87`; `internal/app/sync.go:119`, `:891`; `internal/plugin/routes.go:1708` |
| `/api/channels/groups/` | paginated | Channel groups (Live TV categories), on catalog sync and channel refresh. | `internal/upstream/dispatcharr/client.go:92`; `internal/app/sync.go:125` |
| `/api/channels/profiles/` | paginated | Channel profiles, on every sync and guide refresh. API key mode fails the sync if this is refused; Direct login tolerates it unless a profile is selected. | `internal/upstream/dispatcharr/client.go:97`; `internal/app/sync.go:130`, `:895` |
| `/api/epg/grid/` | | Guide programmes, on every catalog sync and guide refresh. | `internal/upstream/dispatcharr/client.go:109`; `internal/app/sync.go:207`, `:932` |
| `/api/epg/programs/search/` | `start_after`, `start_before` (RFC 3339, UTC; one hour back to seven days ahead), `page_size=500`, `page=<n>` | Guide programmes for that window, after the grid. Skipped when under 45 seconds of the request deadline remain. | `internal/upstream/dispatcharr/client.go:115`, `:142`; `internal/app/sync.go:28`, `:223`, `:951` |
| `/api/vod/categories/` | paginated | VOD and series categories. Full catalog sync only, not the channel or guide refresh. | `internal/upstream/dispatcharr/client.go:153`; `internal/app/sync.go:229` |
| `/api/vod/movies/` | paginated | VOD movies. Full catalog sync only. | `internal/upstream/dispatcharr/client.go:158`; `internal/app/sync.go:239` |
| `/api/vod/series/` | paginated | Series list. Full catalog sync only. | `internal/upstream/dispatcharr/client.go:163`; `internal/app/sync.go:247` |
| `/api/channels/recordings/` | paginated | The Recordings tab. | `internal/upstream/dispatcharr/client.go:168`; `internal/plugin/routes.go:831` |
| `POST /api/channels/recordings/` | JSON recording (`channel`, `start_time`, `end_time`, `custom_properties`) | A viewer schedules a recording. Direct and API key modes only. | `internal/upstream/dispatcharr/client.go:172`; `internal/plugin/routes.go:919` |
| `PATCH /api/channels/recordings/<id>/` | JSON `{"status":"cancelled"}` | An admin stops a recording. | `internal/upstream/dispatcharr/client.go:180`; `internal/plugin/routes.go:946` |
| `DELETE /api/channels/recordings/<id>/` | | An admin deletes a recording. | `internal/upstream/dispatcharr/client.go:188`; `internal/plugin/routes.go:968` |

The Silo manifest schedules a full catalog sync at startup, a channel refresh every 24 hours and a
guide refresh every 6 hours (`manifest.json`, `dispatcharr-sync`, `dispatcharr-refresh-channels`,
`dispatcharr-refresh-epg`). Admins can also trigger a refresh from the admin page
(`internal/plugin/refresh_coordinator.go:251`). The channel refresh calls the version, channel,
group and profile endpoints (plus `users/me` when there are no profiles); the guide refresh calls
version, channels, profiles and the two EPG endpoints.

### Streams, logos and recording files

None of these send credentials.

| Method and path | Who requests it | What it is for | Source |
| --- | --- | --- | --- |
| `GET /proxy/ts/stream/<channel-uuid>` | **Browser** (302 from the plugin's `/dispatcharr/stream`), or the Silo host | Live playback. The plugin may add `output_profile`, `output_format` or `output` from the viewer's request. | `internal/upstream/dispatcharr/client.go:192`; `internal/plugin/routes.go:401`, `:1944`; `internal/plugin/stream_proxy.go:88` |
| `GET /proxy/ts/stream/<channel-uuid>` | Plugin (server) | Relay sessions, Live Rewind and "compatible playback" (FFmpeg) fetch the stream themselves with a plain `GET`. Dispatcharr Direct and API key only for Rewind. The client refuses private addresses except your configured hosts. | `internal/plugin/media.go:15`; `internal/plugin/timeshift_routes.go:42`, `:69`; `internal/plugin/transcode_routes.go:54`, `:60` |
| `GET /proxy/vod/movie/<movie-uuid>` | **Browser** (302 from `/dispatcharr/vod/stream`) | Movie playback. Not relayed, because the URL carries no secret. | `internal/upstream/dispatcharr/client.go:204`; `internal/plugin/routes.go:414`; `internal/plugin/stream_proxy.go:88` |
| `GET /api/channels/logos/<logo-id>/cache/` | **Browser** | Channel logo, when Dispatcharr gives no logo URL of its own. | `internal/upstream/dispatcharr/client.go:196`; `internal/app/sync.go:178`; `internal/plugin/ui/app.js:1157` |
| Logo, poster and programme image URLs from Dispatcharr (absolute, or a path resolved against your Dispatcharr URL) | **Browser** | Channel logos, VOD and series posters, programme art. | `internal/upstream/dispatcharr/client.go:212`; `internal/app/sync.go:178`, `:243`, `:251` |
| `GET /api/channels/recordings/<id>/file/`, or the `output_file_url` / `file_url` Dispatcharr returns for the recording | **Browser** (new tab) | The recording's **Playback** button. | `internal/plugin/routes.go:1784`; `internal/plugin/ui/app.js:4483` |

The plugin builds `/proxy/vod/series/<series-uuid>` (`internal/upstream/dispatcharr/client.go:208`)
and stores it on each series item, but no plugin route requests it: `/dispatcharr/vod/stream`
resolves movie items only (`internal/plugin/routes.go:1648`).

If a provider answers a stream request with an HLS playlist and the plugin has to relay it, the
plugin also fetches each segment and key URL the playlist names through
`/dispatcharr/stream/asset` tickets (`internal/plugin/stream_proxy.go:228`). Dispatcharr's
`/proxy/ts/stream/…` is MPEG-TS, so this applies only if you point a channel at an HLS source.

## Xtream

Every call is a `GET` and carries the **username and password in the URL**: in the query string
for the API, in the path for streams. Request errors leave the URL out, but your proxy's access
log will see them. The Xtream client sends no `Authorization` header and no `User-Agent` of its own,
so Go's default (`Go-http-client/…`) goes out (`internal/upstream/xtream/client.go:133`).

| Path | Query | What it is for, and when | Source |
| --- | --- | --- | --- |
| `/player_api.php` | `username`, `password`, `action=get_live_categories` | The admin page's "Test connection" and its save check; live categories on every Xtream sync. | `internal/upstream/xtream/client.go:40`, `:117`; `internal/plugin/routes.go:1266`; `internal/app/sync.go:777` |
| `/player_api.php` | `…&action=get_live_streams` | Channel list on every Xtream sync. | `internal/upstream/xtream/client.go:48`; `internal/app/sync.go:276` |
| `/player_api.php` | `…&action=get_vod_categories` | VOD categories. Full sync only, not the channel refresh. | `internal/upstream/xtream/client.go:56`; `internal/app/sync.go:786` |
| `/player_api.php` | `…&action=get_vod_streams` | VOD list. Full sync only. | `internal/upstream/xtream/client.go:64`; `internal/app/sync.go:792` |
| `/player_api.php` | `…&action=get_series_categories` | Series categories. Full sync only. | `internal/upstream/xtream/client.go:72`; `internal/app/sync.go:798` |
| `/player_api.php` | `…&action=get_series` | Series list. Full sync only. | `internal/upstream/xtream/client.go:80`; `internal/app/sync.go:804` |
| `/player_api.php` | `…&action=get_short_epg&stream_id=<id>` | Guide for one channel. On a full sync with no XMLTV URL configured, the plugin makes **one request per live channel**, eight at a time, so expect thousands of calls. Skipped when under 45 seconds of the deadline remain. | `internal/upstream/xtream/client.go:86`; `internal/app/sync.go:317`, `:356`, `:388` |
| `/xmltv.php` | `username`, `password` | Whole-provider guide, on the 6-hourly guide refresh when you set no XMLTV URL. Replaces any path prefix on your Xtream URL. If you set an XMLTV URL, that URL is used instead. | `internal/app/sync.go:1033`, `:1048`, `:1066` |
| `/live/<username>/<password>/<stream_id>.ts` | | Live playback. Always `.ts`. The plugin relays it, because the credentials are in the path, so the browser never sees this URL. | `internal/upstream/xtream/client.go:95`; `internal/plugin/routes.go:1630`; `internal/plugin/stream_proxy.go:42`, `:98` |
| `/movie/<username>/<password>/<stream_id>.<ext>` | | VOD playback, with `.mp4` when the provider gives no container extension. Relayed. | `internal/upstream/xtream/client.go:104`; `internal/plugin/routes.go:1660` |

The plugin does **not** request `/series/…` or `/timeshift/…` paths: it lists series but has no
Xtream episode playback or catch-up. Xtream logo and poster URLs (`stream_icon`, `cover`) come from
the provider and are loaded by the browser.

The relay refuses a continuous MPEG-TS stream or a file over 32 MiB and answers `stream_requires_hls`
(422) instead. Playlists are limited to 8 MiB (`internal/plugin/stream_proxy.go:34`).

## M3U and XMLTV

You supply both URLs. The plugin has no fixed paths here: it requests whatever you configured, and
the token usually lives in that URL. Requests are plain `GET`s with no auth headers and no
`User-Agent`.

How the plugin makes these requests differs by client:

- **M3U, XMLTV and "Test connection" fetches** use a dial-guarded client. They **ignore
  `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`** (the plugin connects directly, because a proxy would
  bypass the address check) and follow **at most 3 redirects**. Like the stream relay, they refuse
  loopback, private and link-local addresses after DNS resolution, redirects included. The hosts of
  the URLs your active source mode uses may be private, so a playlist or guide on your LAN still
  works: the M3U and XMLTV URLs in M3U/XMLTV mode, and the XMLTV URL in Xtream mode. The stream
  relay uses the same list, plus your Dispatcharr or Xtream server. A URL left over from another
  mode is not exempt. A redirect from one of these hosts to any other private address is refused
  (`internal/app/source_fetch.go`). Connection and lookup failures are reported only as
  "connection failed" or "host not found", without the host name or the address.
- **The Dispatcharr and Xtream API clients** keep the standard Go proxy behaviour, so they honour
  `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`, and they may reach a private address because your
  server is usually on the LAN. They **refuse a redirect to any host other than the configured one**
  (`internal/upstream/samehost/samehost.go`). The redirect limit there is Go's default of 10.

| Request | What it is for, and when | Source |
| --- | --- | --- |
| `GET <M3U URL>` | Playlist, on every catalog sync and channel refresh. Capped at 256 MiB, with a 5-minute limit. | `internal/app/service.go:90`, `:109`; `internal/app/sync.go:69` |
| `GET <XMLTV URL>` | XMLTV guide, on every catalog sync and guide refresh. Capped at 256 MiB. Also used in Xtream mode when set. | `internal/app/service.go:139`; `internal/app/sync.go:90`, `:307`, `:1066` |
| `GET <M3U URL>` and `GET <XMLTV URL>` with `Range: bytes=0-0` | The admin page's "Test connection" and its save check. A 2xx or 3xx answer passes, with a 12-second limit. The URLs typed into the form count as configured. | `internal/plugin/routes.go` (`testConnectionURL`) |
| `GET <stream URL from the playlist>` | Live playback. Each playlist entry is an `http` or `https` URL on any host. If the URL looks credentialed (userinfo, `/user/pass/id` paths, or a `token`, `password` or similar query key), the plugin relays it; otherwise the browser is redirected to it. | `internal/upstream/m3u/parser.go:29`; `internal/plugin/stream_proxy.go:115`, `:193` |
| `tvg-logo` URLs from the playlist and `<icon src>` URLs from the guide | **Browser** loads them directly. | `internal/upstream/m3u/parser.go:46`; `internal/upstream/xmltv/parser.go:31` |

Stream hosts named by a playlist must resolve to public addresses. Only the host of the sources you
configured (Dispatcharr, Xtream, M3U) may be private (`internal/plugin/stream_proxy.go:175`).

## Sportarr

The sports hub calls the public Sportarr API for events, teams, leagues and artwork. It uses
`https://sportarr.net/api/public/v1` and **there is no setting or environment variable to change
it** (`internal/plugin/sports_sportarr.go:18`, `:204`). Where a path starts at the server root, the
plugin removes a trailing `/api/public/v1` from the base to find the root (`:810`).

Requests are `GET`s with `Accept: application/json`, `User-Agent: Silo-Dispatcharr/1.0` and
`Cache-Control: no-cache, no-store`, with an 8-second limit. **There is no authentication of any
kind.** The plugin retries a request twice on a 429 or 5xx, honouring `Retry-After`
(`internal/plugin/sports_sportarr.go:319`). Requests run on demand when viewers open the sports
hub or a team, and results are cached.

| Path (relative to the base URL unless noted) | Query | What it is for, and when | Source |
| --- | --- | --- | --- |
| `/events` | `from`, `to` (UTC dates, one day back to three days ahead), `page`, `page_size=100` | Event list for the sports hub, up to 20 pages. | `internal/plugin/sports_sportarr.go:218`, `:301` |
| `/teams/<id>` | | Team details, cached 24 hours per team. | `internal/plugin/sports_sportarr.go:879` |
| `/leagues/<id>` | | League details, cached 24 hours per league. | `internal/plugin/sports_sportarr.go:915` |
| `<root>/api/v2/json/list/teams/<league-id>` | | League roster, when a viewer opens a league's teams. | `internal/plugin/sports_sportarr.go:615` |
| `<root>/api/v2/json/schedule/previous/team/<team-id>` | | A team's recent results. | `internal/plugin/sports_sportarr.go:441` |
| `<root>/api/v2/json/search/team/<name>` | | Team lookup by name, when a result needs a team ID. | `internal/plugin/sports_sportarr.go:563` |
| `<root>/api/v1/images/entity/event/<event-id>` | `completed_only=true` | Event artwork lookup, cached. | `internal/plugin/sports_sportarr.go:788` |

## Other public services

These are third-party public services, not providers you host. They are listed so an
egress-filtering proxy can allow them. None carries credentials. The ESPN requests use Go's default
HTTP client, so they honour `HTTP_PROXY` and `HTTPS_PROXY`; the stream relay, Rewind and
conversion clients ignore them.

| Request | What it is for | Source |
| --- | --- | --- |
| `GET https://site.api.espn.com/apis/site/v2/sports/<league>/scoreboard` with `limit=1000`, `dates=<YYYYMMDD>`, and `groups=80` or `groups=50` for college football and basketball | Live box scores, two days per game. | `internal/plugin/sports_stats.go:398`, `:444` |
| `GET https://site.api.espn.com/apis/site/v2/sports/<league>/summary?event=<id>` | Live box score detail. | `internal/plugin/sports_stats.go:480` |
| `GET https://site.api.espn.com/apis/site/v2/sports/<league>/news` with `limit=25`, optional `team=<id>` | Sports news. | `internal/plugin/sports_news.go:460` |
| `GET https://site.api.espn.com/apis/site/v2/sports/<league>/teams` with `limit=1000`, and `…/teams/<id>`, `…/teams/<id>/schedule`, `…/teams/<id>/statistics?seasontype=2` | Team lists, details, schedules and statistics. | `internal/plugin/sports_news.go:520`, `:606`, `:261`, `:672` |
| `GET https://site.api.espn.com/apis/v2/sports/<league>/standings`, optionally `level=3` | Standings. | `internal/plugin/sports_news.go:161`, `:403` |
| `GET <artwork URL>` on any public `http` or `https` host | Sports artwork cache. The plugin serves the cached copy to browsers at `/dispatcharr/api/sports/image`. Public addresses only, 10-second limit, 8 MiB cap, `Accept: image/…`, no cookies, no proxy. | `internal/plugin/sports_images.go:57`, `:322` |

`<league>` is the `ESPNPath` of a league in `sportsLeagueRegistry` (for example `baseball/mlb`,
`soccer/eng.1`, `racing/f1`) at `internal/plugin/sports_leagues.go:24`, `:35`.

Browsers still load some public sports logos **directly** instead of through the artwork cache:
the CEBL, FIBA, ICC and LPL logos, `sportarr.net/static/…` and TheSportsDB badges, ESPN CDN, flag
and Game Thumbs images (`internal/plugin/sports_images.go:175`, `:180`;
`internal/plugin/sports_identity.go:12`). These are third-party CDNs, not your providers, so SSO does
not apply, but a content security policy or egress filter on the viewer's side must allow them.
