// S-3 "This game": while the viewer watches a channel that is matched to a
// sports game, the player's More menu lists every channel carrying that game,
// so a viewer can hop between the home, away and alternate feeds in one tap.
//
// The list lives in the More menu rather than the sports drawer because the
// drawer is an admin opt-in (sportsFirstPlayerEnabled) and also hidden behind
// its own toggle; the More menu is where every viewer already looks for
// channel-level actions (Recent channels, Last channel). The drawer keeps its
// own "Current event feeds" rail for viewers who use it.
//
// Nothing here matches channels to games. The server already attaches its
// channel matches to each event in /api/sports, each with a confidence of
// "high", "medium" or "low". The rule is the spec's "medium or better": a row
// is offered when the server reports "high" or "medium" for that channel.
// Guide-derived (EPG) matches carry no label at all; the server counts those as
// playable at its own minimum score (sportsPlayableChannelMatch), so they pass
// at 28, not at the player's 60, which is a stricter gate used by the sports
// drawer and is not applied here. When a channel airs back-to-back
// games, the one on air now wins (see thisGamePickEvent). This file only shapes
// the matches into menu rows. No stream URL or credential is ever read: rows
// carry channel ids, names, numbers and logos only.
//
// The payload is the prepared one (never a provider refresh). It is re-read
// quietly when the More menu opens and it is older than a minute: no toast, no
// error state left on state.sports, and a retry after 1 minute, then 5.
//
// Pure helpers sit above the "Glue" marker (they use no DOM and no `state`);
// scripts/player-this-game.test.mjs loads them on their own.

// ---------------------------------------------------------------------------
// 1. Pure helpers
// ---------------------------------------------------------------------------

const THIS_GAME_MAX_ROWS = 8;
const THIS_GAME_STALE_MS = 60 * 1000;
// A channel the loaded payload does not list is not re-checked until the
// payload is this old; most channels carry no game and need no refetch.
const THIS_GAME_UNLISTED_RECHECK_MS = 30 * 60 * 1000;
const THIS_GAME_BACKOFF_MS = [60 * 1000, 5 * 60 * 1000];

// The server's own minimum score for a match (sportsChannelMinimumScore).
const THIS_GAME_UNLABELLED_MIN_SCORE = 28;

// "Medium or better" is the server's confidence label for this channel. An
// unlabelled (guide-derived) match counts when it clears the server's minimum.
function thisGameMediumOrBetter(feed) {
  if (!feed || !feed.id) return false;
  const confidence = String(feed.confidence || "").toLowerCase();
  if (confidence === "high" || confidence === "medium") return true;
  if (confidence === "low") return false;
  return Number(feed.score || 0) >= THIS_GAME_UNLABELLED_MIN_SCORE;
}

// A short secondary line: the feed label when the matcher knows one (Home
// feed, Likely away, Alternate, ...), then the match confidence when it is
// worth saying. "Live" is the ranker's placeholder trait, not a feed label.
function thisGameFeedLabel(feed) {
  const parts = [];
  const add = function(text) {
    text = String(text || "").trim();
    if (text && parts.indexOf(text) === -1) parts.push(text);
  };
  if (feed && feed.sportsPreferred) add("Preferred");
  (feed && Array.isArray(feed.sportsTraits) ? feed.sportsTraits : []).forEach(function(trait) {
    if (trait !== "Live" && parts.length < 3) add(trait);
  });
  const confidence = String(feed && feed.confidence || "").toLowerCase();
  if (confidence === "medium") add("Medium match");
  else if (confidence === "high" && parts.length === 0) add("High match");
  return parts.slice(0, 3).join(" · ");
}

// Builds the rows. `feeds` are the event's ranked channel matches, `lookup`
// resolves a channel id to the lineup channel (rows without one cannot be
// tuned and are dropped). Returns [] unless the current channel is in the
// list AND at least one other channel carries the game, so the entry hides
// itself for single-channel games.
function thisGameRows(feeds, currentID, lookup) {
  const current = String(currentID || "");
  const seen = {};
  const rows = [];
  (Array.isArray(feeds) ? feeds : []).forEach(function(feed) {
    if (!thisGameMediumOrBetter(feed)) return;
    const id = String(feed.id);
    if (seen[id]) return;
    const channel = typeof lookup === "function" ? lookup(id) : null;
    if (!channel) return;
    seen[id] = true;
    rows.push({
      id: id,
      channel: channel,
      name: String(channel.name || feed.name || "Channel"),
      number: String(channel.number || ""),
      label: thisGameFeedLabel(feed),
      confidence: String(feed.confidence || ""),
      current: id === current
    });
  });
  if (!rows.some(function(row) { return row.current; })) return [];
  if (rows.length < 2) return [];
  // Keep the current channel inside the cap, however far down the ranking it is.
  if (rows.length > THIS_GAME_MAX_ROWS) {
    const currentRow = rows.filter(function(row) { return row.current; })[0];
    const others = rows.filter(function(row) { return !row.current; }).slice(0, THIS_GAME_MAX_ROWS - 1);
    return rows.filter(function(row) { return row === currentRow || others.indexOf(row) !== -1; });
  }
  return rows;
}

function thisGameRowSecondary(row) {
  return [row.number ? "Ch " + row.number : "", row.current ? "Now playing" : "", row.label].filter(Boolean).join(" · ");
}

// The accessible name states everything the visual row does, in reading order.
function thisGameRowAriaLabel(row) {
  return [row.name, row.number ? "channel " + row.number : "", String(row.label || "").split(" · ").join(", "), row.current ? "now playing" : "switch"].filter(Boolean).join(", ");
}

// Picks the game this channel is airing when several events list it.
// `candidates` are {event, index, followed}, already limited to events whose
// match for this channel is medium or better. Preference: a game that has
// started and not ended (startUnix <= now < endUnix; no endUnix means not
// known to be over), then the one starting soonest, then games past their
// scheduled end (they can overrun, so they stay last-resort). Followed, then
// the payload order, only break ties.
function thisGamePickEvent(candidates, nowUnix) {
  const phase = function(event) {
    const start = Number(event && event.startUnix || 0);
    const end = Number(event && event.endUnix || 0);
    if (start > nowUnix) return 1;
    if (end && end <= nowUnix) return 2;
    return 0;
  };
  const ranked = (Array.isArray(candidates) ? candidates : []).filter(function(item) { return item && item.event; }).slice();
  ranked.sort(function(left, right) {
    const leftPhase = phase(left.event);
    const rightPhase = phase(right.event);
    if (leftPhase !== rightPhase) return leftPhase - rightPhase;
    if (leftPhase === 1) {
      const soonest = Number(left.event.startUnix || 0) - Number(right.event.startUnix || 0);
      if (soonest) return soonest;
    } else if (leftPhase === 2) {
      const latest = Number(right.event.endUnix || 0) - Number(left.event.endUnix || 0);
      if (latest) return latest;
    }
    if (!!left.followed !== !!right.followed) return left.followed ? -1 : 1;
    return Number(left.index || 0) - Number(right.index || 0);
  });
  return ranked.length ? ranked[0].event : null;
}

// True when some event in the payload lists this channel at medium or better.
// It is the cheap "this channel has no sports matches" signal: the channel
// object itself carries no sports flag.
function thisGameChannelListed(events, channelID) {
  const id = String(channelID || "");
  return (Array.isArray(events) ? events : []).some(function(event) {
    return (Array.isArray(event && event.channels) ? event.channels : []).some(function(feed) {
      return thisGameMediumOrBetter(feed) && String(feed.id) === id;
    });
  });
}

// Whether the payload should be re-read now.
//   hasPayload / loadedAt: the loaded payload and when it arrived (ms)
//   retryAt: no fetch before this time (after a failure)
//   listed: the payload already lists this channel at medium or better
function thisGameFetchDue(input) {
  if (input.retryAt && input.now < input.retryAt) return false;
  if (!input.hasPayload) return true;
  const age = input.now - Number(input.loadedAt || 0);
  if (age <= THIS_GAME_STALE_MS) return false;
  if (!input.listed && age < THIS_GAME_UNLISTED_RECHECK_MS) return false;
  return true;
}

// 1 minute after the first failure, 5 minutes after every later one.
function thisGameBackoffMs(failures) {
  return THIS_GAME_BACKOFF_MS[Math.min(Math.max(failures, 1), THIS_GAME_BACKOFF_MS.length) - 1];
}

function thisGameSignature(rows) {
  return rows.map(function(row) { return row.id + (row.current ? "*" : ""); }).join("|");
}

// ---------------------------------------------------------------------------
// 2. Glue (DOM + `state`)
// ---------------------------------------------------------------------------

const THIS_GAME_FOCUS_ATTRS = ["data-sleep-option", "data-speed", "data-this-game-channel", "data-channel", "data-audio-index"];

function thisGameState() {
  if (!state.playerThisGame) state.playerThisGame = { readyAtOpen: null, signature: "", failures: 0, retryAt: 0 };
  return state.playerThisGame;
}

function playerThisGameTitle(event) {
  const away = event && event.away && sportsTeamName(event.away);
  const home = event && event.home && sportsTeamName(event.home);
  if (away && home) return away + " at " + home;
  return String(event && (event.shortName || event.name) || "This game");
}

// The game the current channel is airing: the on-air one among the events that
// list this channel at medium or better. Eligibility is the drawer's (live, or
// about to start); playerSportsCurrentEvent is left alone for its other callers.
function playerThisGameEvent() {
  const currentID = String(state.currentChannel.id);
  const candidates = [];
  items(state.sports && state.sports.events).forEach(function(event, index) {
    if (!playerSportsEventIsLive(event)) return;
    const listed = uniqueEventChannels(event.channels).some(function(feed) {
      return String(feed.id || "") === currentID && thisGameMediumOrBetter(feed);
    });
    if (listed) candidates.push({ event: event, index: index, followed: !!sportsEventIsFollowed(event) });
  });
  return thisGamePickEvent(candidates, Math.floor(Date.now() / 1000));
}

// The current game and its rows, or null when the entry must be hidden. Sports-
// first mode already shows these feeds in the drawer's "Current event feeds".
function playerThisGameInfo() {
  if (!state.currentChannel || !sportsEnabled() || sportsFirstPlayerActive() || !state.sports) return null;
  const event = playerThisGameEvent();
  if (!event) return null;
  const currentID = String(state.currentChannel.id);
  // Hidden categories are skipped as in zapping, except the channel being watched.
  const lookup = function(id) {
    const channel = channelByID(id);
    if (!channel) return null;
    if (String(id) !== currentID && channel.categoryId && hiddenMap()[channel.categoryId]) return null;
    return channel;
  };
  const rows = thisGameRows(rankedSportsBroadcasts(event), currentID, lookup);
  return rows.length ? { event: event, rows: rows } : null;
}

// Re-reads the prepared payload quietly when it is missing or older than a
// minute, skipping channels the payload shows no game for, and backing off
// after a failure.
function playerThisGamePrepare() {
  if (!state.currentChannel || !sportsEnabled() || sportsFirstPlayerActive() || state.sportsLoading) return;
  const mine = thisGameState();
  const hasPayload = !!state.sports && Number(state.sportsLoadedAt || 0) > 0;
  if (!thisGameFetchDue({
    now: Date.now(),
    hasPayload: hasPayload,
    loadedAt: state.sportsLoadedAt,
    retryAt: mine.retryAt,
    listed: thisGameChannelListed(items(state.sports && state.sports.events), state.currentChannel.id)
  })) return;
  loadSports(true, true, true).then(function() {
    mine.failures = 0;
    mine.retryAt = 0;
  }, function() {
    mine.failures += 1;
    mine.retryAt = Date.now() + thisGameBackoffMs(mine.failures);
  });
}

function thisGameSectionHTML(info) {
  const title = playerThisGameTitle(info.event);
  return "<div class=\"player-more-kicker\">This game</div>"
    + "<div class=\"player-this-game-title\">" + escapeHTML(title) + "</div>"
    + "<div class=\"player-this-game\" role=\"group\" aria-label=\"" + escapeHTML("This game: " + title + ". " + info.rows.length + " channels") + "\">"
    + info.rows.map(function(row) {
      return "<button type=\"button\" class=\"player-this-game-row" + (row.current ? " current" : "") + "\" data-player-action=\"this-game-switch\" data-this-game-channel=\"" + escapeHTML(row.id) + "\""
        + (row.current ? " aria-current=\"true\"" : "") + " aria-label=\"" + escapeHTML(thisGameRowAriaLabel(row)) + "\">"
        + logoHTML(row.channel)
        + "<span>" + escapeHTML(row.name) + "<small>" + escapeHTML(thisGameRowSecondary(row)) + "</small></span></button>";
    }).join("")
    + "</div>";
}

// The menu markup for this redraw, as {top, end}. The section leads the menu
// only when its data was ready the moment the menu opened; data that arrives
// later is appended at the end so nothing shifts under the viewer.
function playerThisGameMenuParts() {
  const mine = thisGameState();
  const info = playerThisGameInfo();
  // The first draw after playerThisGameMenuClosed() is the open.
  if (mine.readyAtOpen === null) mine.readyAtOpen = !!info;
  mine.signature = info ? thisGameSignature(info.rows) : "";
  if (!info) return { top: "", end: "" };
  const separator = "<div class=\"player-more-separator\"></div>";
  const section = thisGameSectionHTML(info);
  return mine.readyAtOpen ? { top: section + separator, end: "" } : { top: "", end: separator + section };
}

// Called when the menu is closed, so the next open decides placement afresh.
function playerThisGameMenuClosed() {
  const mine = thisGameState();
  mine.readyAtOpen = null;
  mine.signature = "";
}

function thisGameMenuButtons(menu) {
  return Array.prototype.slice.call(menu.querySelectorAll("button"));
}

// A button's identity across a redraw: its action plus whichever data
// attribute tells it apart from its siblings (sleep option, speed, channel).
function thisGameFocusKey(element) {
  const key = { action: element.getAttribute("data-player-action") || "", attr: "", value: "" };
  for (const attr of THIS_GAME_FOCUS_ATTRS) {
    const value = element.getAttribute(attr);
    if (value !== null && value !== undefined) {
      key.attr = attr;
      key.value = String(value);
      break;
    }
  }
  return key;
}

function thisGameFindFocusTarget(buttons, key, index) {
  const match = buttons.filter(function(button) {
    const other = thisGameFocusKey(button);
    return other.action === key.action && other.attr === key.attr && other.value === key.value;
  })[0];
  return match || buttons[Math.min(index, buttons.length - 1)] || null;
}

// Sports data can arrive after the menu was opened. Redraw only while the menu
// is open and the list actually changed, and put focus back on the control that
// had it (by identity, then by position) so a keyboard or remote user stays put.
function playerThisGameRefreshMenu() {
  if (state.view !== "player" || !state.moreMenuOpen) return;
  const info = playerThisGameInfo();
  if ((info ? thisGameSignature(info.rows) : "") === thisGameState().signature) return;
  const menu = byId("player-more-menu");
  if (!menu) return;
  const active = document.activeElement;
  const index = active ? thisGameMenuButtons(menu).indexOf(active) : -1;
  const key = index >= 0 ? thisGameFocusKey(active) : null;
  renderPlayerMoreMenu();
  if (!key) return;
  const target = thisGameFindFocusTarget(thisGameMenuButtons(menu), key, index);
  if (target) target.focus();
}

// Returns true when `action` belongs to "This game". Switching is the normal
// channel switch used by zapping: it replaces history instead of adding to it.
function handlePlayerThisGameAction(action, button) {
  if (action !== "this-game-switch") return false;
  const id = button && button.getAttribute("data-this-game-channel");
  state.moreMenuOpen = false;
  renderPlayerMoreMenu();
  focusPlayerOverlayOpener("player-more-button");
  if (!id || (state.currentChannel && String(state.currentChannel.id) === String(id))) return true;
  const channel = channelByID(id);
  if (!channel) {
    showPlayerToast("That channel is no longer available.");
    return true;
  }
  playerTuneChannel(channel);
  return true;
}
