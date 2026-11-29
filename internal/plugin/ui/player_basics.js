// Part of the composed app.js bundle (order: ui_assets.go playerAppScriptParts).
// Player basics pack (roadmap F-3): channel up/down and last-channel recall,
// numeric channel entry, sleep timer, stream-info overlay and playback speed.
//
// Layout of this file:
//   1. Pure helpers (playerZap*, createPlayerNumberEntry, playerSleep*,
//      playerStreamInfo, playerSpeed*, playerKeyAction). They take plain
//      values, touch no DOM and no `state`, so they are unit tested in node
//      (scripts/player-basics.test.mjs) and are meant to be ported as-is.
//   2. DOM/state glue that wires them to the player (everything after the
//      "Glue" marker). This is the only part that knows about `state`.
//      All markup built here escapes dynamic text with escapeHTML.
// Audio-sync offset (F-3 item 6) is deliberately not implemented: neither
// hls.js nor mpegts.js exposes an audio offset, and the only workaround
// (routing the element through a Web Audio DelayNode) silences cross-origin
// media and cannot delay video, so it cannot be done cleanly.

const PLAYER_NUMBER_COMMIT_MS = 2000;
const PLAYER_NUMBER_MAX_DIGITS = 5;
const PLAYER_SLEEP_MINUTES = [15, 30, 60, 90];
const PLAYER_SPEEDS = [0.5, 0.75, 1, 1.25, 1.5, 2];

// ---------------------------------------------------------------------------
// 1. Pure helpers
// ---------------------------------------------------------------------------

// playerZapTarget returns the channel one step from currentID in `channels`
// (already in displayed order), wrapping at both ends. step > 0 is channel up
// (next in the list), step < 0 is channel down. When the current channel is
// not in the list (opened from search, say) up lands on the first channel and
// down on the last. A list with no other channel returns null.
function playerZapTarget(channels, currentID, step) {
  const list = Array.isArray(channels) ? channels.filter(Boolean) : [];
  if (!list.length) return null;
  const direction = step < 0 ? -1 : 1;
  const index = list.findIndex(function(channel) { return String(channel.id) === String(currentID); });
  if (index < 0) return direction > 0 ? list[0] : list[list.length - 1];
  const target = list[(index + direction + list.length) % list.length];
  return String(target.id) === String(currentID) ? null : target;
}

// playerLastChannelAfterSwitch returns the id to remember for "last channel"
// after tuning nextID while previousID was playing. Re-tuning the same channel
// (retry) keeps the existing memory.
function playerLastChannelAfterSwitch(previousID, nextID, lastID) {
  if (!previousID || String(previousID) === String(nextID)) return lastID ? String(lastID) : "";
  return String(previousID);
}

// playerNormalizeChannelNumber makes "007" and "7" compare equal; non-numeric
// numbers (for example "5.1") compare as trimmed text.
function playerNormalizeChannelNumber(value) {
  const text = String(value === null || value === undefined ? "" : value).trim();
  return /^\d+$/.test(text) ? text.replace(/^0+(?=\d)/, "") : text;
}

// playerResolveChannelNumber returns the first channel in `channels` whose
// number equals the typed digits, or null.
function playerResolveChannelNumber(channels, digits) {
  const wanted = playerNormalizeChannelNumber(digits);
  if (!wanted) return null;
  const list = Array.isArray(channels) ? channels : [];
  for (let index = 0; index < list.length; index += 1) {
    const channel = list[index];
    if (channel && playerNormalizeChannelNumber(channel.number) === wanted) return channel;
  }
  return null;
}

// createPlayerNumberEntry is the digit buffer behind numeric channel entry.
// Each digit restarts a timeoutMs timer; when it fires the buffer is committed.
// commit() (Enter) tunes at once and cancel() (Escape/Back) drops the buffer.
// Timers are injectable so the timing can be tested without waiting.
function createPlayerNumberEntry(options) {
  options = options || {};
  const timeoutMs = options.timeoutMs > 0 ? options.timeoutMs : PLAYER_NUMBER_COMMIT_MS;
  const maxDigits = options.maxDigits > 0 ? options.maxDigits : PLAYER_NUMBER_MAX_DIGITS;
  const setTimer = options.setTimer || function(fn, ms) { return setTimeout(fn, ms); };
  const clearTimer = options.clearTimer || function(id) { clearTimeout(id); };
  let digits = "";
  let timer = null;
  function stopTimer() {
    if (timer !== null) { clearTimer(timer); timer = null; }
  }
  function notify() {
    if (options.onChange) options.onChange(digits);
  }
  function press(digit) {
    if (!/^[0-9]$/.test(String(digit))) return false;
    if (digits.length < maxDigits) {
      digits += String(digit);
      notify();
    }
    stopTimer();
    timer = setTimer(commit, timeoutMs);
    return true;
  }
  function commit() {
    stopTimer();
    if (!digits) return "";
    const value = digits;
    digits = "";
    notify();
    if (options.onCommit) options.onCommit(value);
    return value;
  }
  function cancel() {
    stopTimer();
    if (!digits) return false;
    digits = "";
    notify();
    if (options.onCancel) options.onCancel();
    return true;
  }
  return { press: press, commit: commit, cancel: cancel, value: function() { return digits; }, active: function() { return digits !== ""; } };
}

// playerSleepDeadline returns the epoch-ms moment the sleep timer fires, or
// null when it cannot be set. `option` is 15, 30, 60 or 90 (minutes) or
// "programme" (end of the current programme: program.endUnix, in seconds).
// An unknown or already-passed programme end returns null.
function playerSleepDeadline(option, nowMs, program) {
  if (option === "programme") {
    const endMs = Number(program && program.endUnix) * 1000;
    return Number.isFinite(endMs) && endMs > nowMs ? endMs : null;
  }
  const minutes = Number(option);
  return PLAYER_SLEEP_MINUTES.indexOf(minutes) >= 0 ? nowMs + minutes * 60000 : null;
}

function playerSleepRemainingMs(deadlineMs, nowMs) {
  return Math.max(0, Number(deadlineMs) - Number(nowMs));
}

// playerSleepFormat renders remaining milliseconds as m:ss or h:mm:ss.
function playerSleepFormat(ms) {
  const total = Math.max(0, Math.ceil(Number(ms) / 1000));
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const seconds = total % 60;
  const pad = function(value) { return String(value).padStart(2, "0"); };
  return hours > 0 ? hours + ":" + pad(minutes) + ":" + pad(seconds) : minutes + ":" + pad(seconds);
}

// playerPlaybackKind is "live", "replay", "vod" or "recording". Only the
// non-live kinds can change speed. `info.kind` wins when a caller knows the
// source is VOD or a recording; otherwise a replay channel is "replay".
function playerPlaybackKind(info) {
  info = info || {};
  if (info.kind === "vod" || info.kind === "recording" || info.kind === "replay") return info.kind;
  return info.replay ? "replay" : "live";
}

function playerSpeedAllowed(kind) {
  return kind === "replay" || kind === "vod" || kind === "recording";
}

// playerSpeedRequest validates a speed change: live is refused (rate stays
// 1), everything else is clamped to 0.5x-2x.
function playerSpeedRequest(kind, requested) {
  if (!playerSpeedAllowed(kind)) return { allowed: false, rate: 1 };
  const value = Number(requested);
  if (!Number.isFinite(value) || value <= 0) return { allowed: true, rate: 1 };
  return { allowed: true, rate: Math.min(2, Math.max(0.5, value)) };
}

function playerSpeedLabel(rate) {
  return String(Number(rate)) + "×";
}

// Text that could carry (part of) a stream URL: schemes, hosts, IPs, paths,
// query strings, playlist/segment extensions.
const playerInfoUnsafePattern = /[a-z][a-z0-9+.-]*:|\/|\\|\?|#|=|&|@|%|\bwww\b|\.(?:m3u8|mpd|ts|m4s|mp4|php|com|net|org|tv)\b|\b\d{1,3}(?:\.\d{1,3}){3}\b|localhost/i;

// Codec strings follow the RFC 6381 grammar: a 3-5 character sample entry such as avc1, hvc1,
// av01 or mp4a, then dot-separated parameters. Anything else, including hostnames and tokens,
// is dropped: only codec text may reach the overlay.
const playerCodecPattern = /^[a-z0-9]{3,5}(?:\.[0-9A-Za-z]{1,10}){0,5}(?:\s*,\s*[a-z0-9]{3,5}(?:\.[0-9A-Za-z]{1,10}){0,5})*$/;
const playerCodecNames = { avc1: "H.264", avc3: "H.264", hvc1: "HEVC", hev1: "HEVC", av01: "AV1", vp09: "VP9", vp08: "VP8", mp4a: "AAC", ac3: "AC-3", ec3: "E-AC-3", opus: "Opus", flac: "FLAC", mp3: "MP3" };

// playerInfoText returns a codec description when value is a well-formed codec string, and ""
// otherwise. Known sample entries get a friendly name, e.g. "avc1.640028" -> "H.264 (avc1.640028)".
function playerInfoText(value) {
  if (typeof value !== "string") return "";
  const text = value.trim();
  if (!text || text.length > 48 || playerInfoUnsafePattern.test(text) || !playerCodecPattern.test(text)) return "";
  // Hostnames such as cdn.example.io fit the grammar's shape, so every listed codec must start
  // with a known sample entry.
  const entries = text.split(",").map(function(part) { return part.trim().split(".")[0].toLowerCase(); });
  if (!entries.every(function(entry) { return Object.prototype.hasOwnProperty.call(playerCodecNames, entry); })) return "";
  return playerCodecNames[entries[0]] + " (" + text + ")";
}

function playerInfoNumber(value) {
  const number = Number(value);
  return Number.isFinite(number) && number > 0 ? number : 0;
}

// playerStreamInfo builds the rows of the stream-info overlay from a snapshot
// of {width, height, codec, bitrate (bits/s), dropped, total}. Only those
// fields are read, so a stream URL passed in under any other key (or inside a
// string field) cannot reach the output: it never shows a URL, even partially.
function playerStreamInfo(snapshot) {
  snapshot = snapshot || {};
  const rows = [];
  const width = Math.round(playerInfoNumber(snapshot.width));
  const height = Math.round(playerInfoNumber(snapshot.height));
  if (width && height) rows.push({ label: "Resolution", value: width + "×" + height });
  const codec = playerInfoText(snapshot.codec);
  if (codec) rows.push({ label: "Codec", value: codec });
  const bitrate = playerInfoNumber(snapshot.bitrate);
  if (bitrate) rows.push({ label: "Bitrate (est.)", value: bitrate >= 1000000 ? (bitrate / 1000000).toFixed(1) + " Mbps" : Math.round(bitrate / 1000) + " kbps" });
  const total = Math.floor(playerInfoNumber(snapshot.total));
  const dropped = Math.max(0, Math.floor(Number(snapshot.dropped) || 0));
  if (total) rows.push({ label: "Dropped frames", value: dropped + " of " + total + " (" + (dropped * 100 / total).toFixed(1) + "%)" });
  return { rows: rows, text: rows.map(function(row) { return row.label + ": " + row.value; }).join("\n") };
}

// playerKeyDigit maps a keydown to "0".."9" or "". Number keys and the numpad
// (NumLock on) report key "0".."9"; some TV remotes only set keyCode.
function playerKeyDigit(key, keyCode) {
  if (/^[0-9]$/.test(key)) return key;
  if (key && key !== "Unidentified") return "";
  if (keyCode >= 48 && keyCode <= 57) return String(keyCode - 48);
  if (keyCode >= 96 && keyCode <= 105) return String(keyCode - 96);
  return "";
}

function playerKeyIsBack(key, keyCode) {
  return key === "Escape" || key === "Backspace" || key === "BrowserBack" || key === "GoBack" || keyCode === 461 || keyCode === 10009;
}

// playerKeyAction classifies a keydown for the player basics, or returns null
// when the key is not ours. ctx: {numberEntryActive, arrowZap, pageZap}.
//   digit              -> {type:"digit", digit}
//   Enter/OK (entering)-> {type:"commit"}; Escape/Back (entering) -> {type:"cancel"}
//   ChannelUp, PageUp, ArrowUp*  -> {type:"zap", step:+1}
//   ChannelDown, PageDown, ArrowDown* -> {type:"zap", step:-1}
//   L, MediaLast       -> {type:"last"}
// *only when ctx.arrowZap (focus is not on a control, no overlay is open).
// Modified keys (Ctrl/Meta/Alt) and auto-repeat are ignored.
function playerKeyAction(event, ctx) {
  ctx = ctx || {};
  if (!event || event.ctrlKey || event.metaKey || event.altKey || event.isComposing || event.repeat) return null;
  const key = typeof event.key === "string" ? event.key : "";
  const keyCode = Number(event.keyCode || event.which || 0);
  const digit = playerKeyDigit(key, keyCode);
  if (digit) return { type: "digit", digit: digit };
  if (ctx.numberEntryActive) {
    if (key === "Enter" || key === "Accept") return { type: "commit" };
    if (playerKeyIsBack(key, keyCode)) return { type: "cancel" };
  }
  if (key === "ChannelUp" || (!key && keyCode === 427)) return { type: "zap", step: 1 };
  if (key === "ChannelDown" || (!key && keyCode === 428)) return { type: "zap", step: -1 };
  if (key === "PageUp" && ctx.pageZap !== false) return { type: "zap", step: 1 };
  if (key === "PageDown" && ctx.pageZap !== false) return { type: "zap", step: -1 };
  if (key === "ArrowUp" && ctx.arrowZap) return { type: "zap", step: 1 };
  if (key === "ArrowDown" && ctx.arrowZap) return { type: "zap", step: -1 };
  if (key === "l" || key === "L" || key === "MediaLast") return { type: "last" };
  return null;
}

// ---------------------------------------------------------------------------
// 2. Glue (DOM + `state`)
// ---------------------------------------------------------------------------

// The channels the viewer is browsing, in displayed order. The player view
// itself has no filter, so use the view the player was opened from: Favorites
// keeps its own order; every other browse view (Live, Guide, Home, ...) shows
// the current category and search filter in lineup order.
function playerZapChannels() {
  const context = state.playerReturnContext;
  // A folder or guide narrows the list further (folder filter, group picker), so use the IDs it
  // displayed when the player opened, in that order.
  const snapshot = context && Array.isArray(context.zapIDs) ? context.zapIDs.map(channelByID).filter(Boolean) : [];
  if (snapshot.length) return snapshot;
  return visibleChannels(false, context && context.view === "favorites" ? "favorites" : "live");
}

// playerZapSnapshot records the channel IDs the browse view on screen displays, when it has its
// own filtered list: the guide's rows, or a live folder's filtered channels.
function playerZapSnapshot(view) {
  const source = view === "guide" ? state.guideChannels : (view === "live" ? state.browseChannelIDs : null);
  if (!Array.isArray(source)) return [];
  return source.map(function(entry) { return entry && typeof entry === "object" ? entry.id : entry; }).filter(Boolean);
}

function playerChannelLabel(channel) {
  if (!channel) return "";
  return (channel.number ? channel.number + " · " : "") + (channel.name || "Untitled");
}

function playerTuneChannel(channel) {
  if (!channel) return;
  playChannel(channel, { historyMode: "replace" });
  showPlayerToast(playerChannelLabel(channel));
}

function playerZap(step) {
  if (!state.currentChannel) return false;
  playerCancelNumberEntry();
  const target = playerZapTarget(playerZapChannels(), state.currentChannel.id, step);
  if (!target) {
    showPlayerToast("No other channel to switch to.");
    return false;
  }
  playerTuneChannel(target);
  return true;
}

function playerRecallLastChannel() {
  playerCancelNumberEntry();
  const channel = state.playerLastChannelID ? channelByID(state.playerLastChannelID) : null;
  if (!channel || (state.currentChannel && channel.id === state.currentChannel.id)) {
    showPlayerToast("No previous channel yet.");
    return false;
  }
  playerTuneChannel(channel);
  return true;
}

function playerNumberEntryInstance() {
  if (!state.playerNumberEntry) {
    state.playerNumberEntry = createPlayerNumberEntry({ onChange: renderPlayerNumberEntry, onCommit: playerTuneNumber });
  }
  return state.playerNumberEntry;
}

function playerCancelNumberEntry() {
  if (state.playerNumberEntry) state.playerNumberEntry.cancel();
}

// playerBasicsLeave ends everything the player basics started when the viewer leaves the
// player, so nothing fires later in the browse views: buffered digits (which would tune and
// reopen the player), the sleep timer, the stream-info overlay and the playback speed.
function playerBasicsLeave() {
  playerCancelNumberEntry();
  playerSleepClear();
  state.playerStreamInfoOpen = false;
  state.playerSpeed = 1;
}

function playerTuneNumber(digits) {
  if (state.view !== "player") return;
  const channel = playerResolveChannelNumber(playerZapChannels(), digits) || playerResolveChannelNumber(effectiveChannels(false), digits);
  if (!channel) {
    showPlayerToast("No channel " + digits);
    return;
  }
  if (state.currentChannel && channel.id === state.currentChannel.id) {
    showPlayerToast("Already on channel " + digits);
    return;
  }
  playerTuneChannel(channel);
}

// The buffer is shown in an aria-live region that exists before it changes,
// so screen readers announce each digit as it is typed.
function renderPlayerNumberEntry(digits) {
  const root = byId("player-number-entry");
  if (!root) return;
  digits = typeof digits === "string" ? digits : (state.playerNumberEntry ? state.playerNumberEntry.value() : "");
  if (!digits) {
    root.classList.remove("show");
    root.textContent = "";
    return;
  }
  const match = playerResolveChannelNumber(playerZapChannels(), digits);
  root.innerHTML = "<span class=\"sr-only\">Channel </span><span class=\"player-number-digits\">" + escapeHTML(digits) + "</span>"
    + (match ? "<span class=\"player-number-name\">" + escapeHTML(match.name || "") + "</span>" : "");
  root.classList.add("show");
}

function playerKeyTargetIsTextEntry(target) {
  return !!(target && target.closest && target.closest("input, textarea, select, [contenteditable=\"true\"]"));
}

// First hook (before the Escape handler): while digits are buffered, Enter,
// Escape and Back belong to number entry. Returns true when handled.
function handlePlayerNumberEntryKey(event) {
  if (!state.playerNumberEntry || !state.playerNumberEntry.active() || playerKeyTargetIsTextEntry(event.target)) return false;
  const action = playerKeyAction(event, { numberEntryActive: true });
  if (!action || (action.type !== "commit" && action.type !== "cancel")) return false;
  event.preventDefault();
  if (action.type === "commit") state.playerNumberEntry.commit();
  else state.playerNumberEntry.cancel();
  return true;
}

// Second hook (after the typing-in-inputs guard): digits, channel keys and
// last-channel recall. Returns true when handled.
function handlePlayerBasicsKey(event) {
  if (playerKeyTargetIsTextEntry(event.target)) return false;
  const target = event.target;
  const inScrollOverlay = !!(target && target.closest && target.closest(".player-guide-panel, .player-sports-drawer, .player-more-menu"));
  const action = playerKeyAction(event, {
    numberEntryActive: !!(state.playerNumberEntry && state.playerNumberEntry.active()),
    // D-pad Up/Down zap only while the player chrome is hidden and nothing else wants the arrows.
    // With the controls showing, the press falls through to TV spatial navigation (and reveals
    // the controls), so remote users can always reach them. ChannelUp/Down, PageUp/Down and L
    // always zap.
    arrowZap: !!state.playerChromeIdle && !playerShortcutTargetIsControl(target) && !inScrollOverlay && !hasOpenPlayerOverlay() && !state.playerSportsOpen && !sportsFirstPlayerActive(),
    // PageUp/PageDown scroll the guide panel, drawer and menu when focus is in one.
    pageZap: !inScrollOverlay
  });
  if (!action) return false;
  if (action.type === "digit") {
    event.preventDefault();
    playerNumberEntryInstance().press(action.digit);
    return true;
  }
  if (action.type === "zap") {
    event.preventDefault();
    playerZap(action.step);
    return true;
  }
  if (action.type === "last") {
    event.preventDefault();
    playerRecallLastChannel();
    return true;
  }
  return false;
}

// --- Sleep timer ---

function playerSleepActive() {
  return !!(state.playerSleep && state.playerSleep.endsAt);
}

function playerSleepClear() {
  if (state.playerSleep && state.playerSleep.timer) clearTimeout(state.playerSleep.timer);
  state.playerSleep = null;
}

function playerSleepSummary() {
  if (!playerSleepActive()) return "Off";
  return playerSleepFormat(playerSleepRemainingMs(state.playerSleep.endsAt, Date.now())) + " left";
}

// The countdown ticks in place so the open menu keeps focus.
function playerSleepUpdateLabels() {
  const label = document.querySelector("[data-sleep-remaining]");
  if (label) label.textContent = playerSleepSummary();
}

function setPlayerSleepTimer(option) {
  const program = state.currentChannel ? liveProgram(state.currentChannel) : null;
  const now = Date.now();
  const endsAt = playerSleepDeadline(option, now, program);
  if (!endsAt) {
    showPlayerToast(option === "programme" ? "The end of this programme is not known." : "Sleep timer could not be set.");
    return false;
  }
  playerSleepClear();
  state.playerSleep = { endsAt: endsAt, option: String(option), totalMs: endsAt - now, warned: false, timer: null };
  showPlayerToast("Sleep timer set: playback stops in " + playerSleepFormat(endsAt - now) + ".");
  playerSleepTick();
  return true;
}

function cancelPlayerSleepTimer() {
  if (!playerSleepActive()) return;
  playerSleepClear();
  showPlayerToast("Sleep timer off.");
}

function playerSleepTick() {
  const sleep = state.playerSleep;
  if (!sleep) return;
  if (sleep.timer) clearTimeout(sleep.timer);
  const remaining = playerSleepRemainingMs(sleep.endsAt, Date.now());
  if (remaining <= 0) {
    playerSleepFire();
    return;
  }
  playerSleepUpdateLabels();
  // One spoken warning, only when the timer was set for longer than a minute.
  if (!sleep.warned && remaining <= 60000 && sleep.totalMs > 60000) {
    sleep.warned = true;
    showPlayerToast("Sleep timer: 1 minute left.");
  }
  sleep.timer = setTimeout(playerSleepTick, Math.min(1000, remaining));
}

// Fires once: stop playback (and the watch session), keep the channel so the
// viewer can resume, and show that the timer ended.
function playerSleepFire() {
  playerSleepClear();
  // The timer outlives a channel change, and a visit to the browse views.
  // With the player closed there is nothing to stop.
  if (state.view !== "player") return;
  state.playerSleepEnded = true;
  stopPlayback();
  stopCurrentWatch("sleep_timer");
  closePlayerPopovers();
  renderPlayerSleepEnded();
  updateCenterPlayButton();
  const resume = document.querySelector("#player-sleep-ended [data-player-action=\"sleep-resume\"]");
  if (resume && typeof resume.focus === "function") resume.focus();
}

function renderPlayerSleepEnded() {
  const panel = byId("player-sleep-ended");
  if (!panel) return;
  if (!state.playerSleepEnded) {
    panel.classList.add("hidden");
    panel.textContent = "";
    return;
  }
  const channel = state.currentChannel;
  panel.innerHTML = "<strong>Sleep timer ended</strong><p>Playback stopped" + (channel && channel.name ? " on " + escapeHTML(channel.name) : "") + ".</p>"
    + "<div class=\"player-error-actions\"><button type=\"button\" class=\"player-error-primary\" data-player-action=\"sleep-resume\">" + icon("play") + "<span>Keep watching</span></button>"
    + "<button type=\"button\" data-player-action=\"back\">" + icon("arrow-left") + "<span>Back</span></button></div>";
  panel.classList.remove("hidden");
}

function playerSleepResume() {
  state.playerSleepEnded = false;
  renderPlayerSleepEnded();
  if (state.currentChannel) playChannel(state.currentChannel, { historyMode: "none" });
}

// --- Stream info ---

function playerStreamInfoSnapshot() {
  const video = byId("player");
  const snapshot = {};
  if (video) {
    snapshot.width = video.videoWidth;
    snapshot.height = video.videoHeight;
    if (typeof video.getVideoPlaybackQuality === "function") {
      try {
        const quality = video.getVideoPlaybackQuality();
        snapshot.dropped = quality.droppedVideoFrames;
        snapshot.total = quality.totalVideoFrames;
      } catch (_) {}
    }
  }
  try {
    const hls = state.hls;
    const index = hls && (hls.currentLevel >= 0 ? hls.currentLevel : (hls.loadLevel >= 0 ? hls.loadLevel : 0));
    const level = hls && hls.levels && hls.levels[index];
    if (level) {
      snapshot.codec = level.videoCodec || (typeof level.codecs === "string" ? level.codecs.split(",")[0] : "");
      snapshot.bitrate = level.bitrate || level.averageBitrate;
    }
    const ts = state.tsPlayer;
    const media = ts && ts.mediaInfo;
    if (media && !snapshot.codec) snapshot.codec = media.videoCodec;
    const speed = ts && ts.statisticsInfo && ts.statisticsInfo.speed;
    if (!snapshot.bitrate && speed > 0) snapshot.bitrate = speed * 8192;
  } catch (_) {}
  return snapshot;
}

function renderPlayerStreamInfo() {
  const root = byId("player-stream-info");
  if (!root || !state.playerStreamInfoOpen) {
    if (state.playerStreamInfoTimer) {
      clearInterval(state.playerStreamInfoTimer);
      state.playerStreamInfoTimer = null;
    }
    if (root) {
      root.classList.add("hidden");
      root.textContent = "";
    }
    return;
  }
  const info = playerStreamInfo(playerStreamInfoSnapshot());
  root.innerHTML = "<strong>Stream info</strong>" + (info.rows.length
    ? "<dl>" + info.rows.map(function(row) { return "<div><dt>" + escapeHTML(row.label) + "</dt><dd>" + escapeHTML(row.value) + "</dd></div>"; }).join("") + "</dl>"
    : "<p>Waiting for the stream…</p>");
  root.classList.remove("hidden");
  if (!state.playerStreamInfoTimer) state.playerStreamInfoTimer = setInterval(renderPlayerStreamInfo, 1000);
}

function togglePlayerStreamInfo() {
  state.playerStreamInfoOpen = !state.playerStreamInfoOpen;
  renderPlayerStreamInfo();
}

// --- Playback speed ---

function playerCurrentPlaybackKind() {
  return playerPlaybackKind({ replay: isRewindableChannel(state.currentChannel), kind: state.playerPlaybackKind });
}

// Applies the chosen speed, or forces 1x when the source is live. Called when
// a source is attached and when the speed changes.
function playerApplyPlaybackSpeed() {
  const video = byId("player");
  if (!video) return;
  const result = playerSpeedRequest(playerCurrentPlaybackKind(), state.playerSpeed || 1);
  if (!result.allowed) state.playerSpeed = 1;
  video.defaultPlaybackRate = result.rate;
  video.playbackRate = result.rate;
}

function setPlayerSpeed(requested) {
  const result = playerSpeedRequest(playerCurrentPlaybackKind(), requested);
  if (!result.allowed) {
    state.playerSpeed = 1;
    playerApplyPlaybackSpeed();
    showPlayerToast("Speed can't be changed on live TV.");
    return false;
  }
  state.playerSpeed = result.rate;
  playerApplyPlaybackSpeed();
  showPlayerToast("Playback speed " + playerSpeedLabel(result.rate));
  return true;
}

// --- More-menu section and actions ---

function playerBasicsMenuHTML() {
  const section = state.playerMenuSection || "";
  const last = state.playerLastChannelID ? channelByID(state.playerLastChannelID) : null;
  const option = function(action, attr, label, selected, disabledText) {
    return "<button type=\"button\" data-player-action=\"" + action + "\" " + attr + " aria-pressed=\"" + (selected ? "true" : "false") + "\"" + (disabledText ? " disabled" : "") + ">"
      + "<span class=\"menu-icon\">" + (selected ? icon("check") : "") + "</span><span>" + escapeHTML(label) + (disabledText ? "<small>" + escapeHTML(disabledText) + "</small>" : "") + "</span></button>";
  };
  let html = "<div class=\"player-more-separator\"></div><div class=\"player-more-kicker\">Viewing</div>"
    + "<button type=\"button\" data-player-action=\"last-channel\"" + (last ? "" : " disabled") + ">" + menuIcon("rewind") + "<span>Last channel<small>" + escapeHTML(last ? playerChannelLabel(last) : "None yet") + "</small></span></button>"
    + "<button type=\"button\" data-player-action=\"sleep-timer\" aria-expanded=\"" + (section === "sleep" ? "true" : "false") + "\">" + menuIcon("clock") + "<span>Sleep timer<small data-sleep-remaining>" + escapeHTML(playerSleepSummary()) + "</small></span></button>";
  if (section === "sleep") {
    const program = state.currentChannel ? liveProgram(state.currentChannel) : null;
    const programmeKnown = !!playerSleepDeadline("programme", Date.now(), program);
    html += "<div class=\"player-more-options\" role=\"group\" aria-label=\"Sleep timer length\">"
      + PLAYER_SLEEP_MINUTES.map(function(minutes) { return option("sleep-set", "data-sleep-option=\"" + minutes + "\"", minutes + " minutes", playerSleepActive() && state.playerSleep.option === String(minutes)); }).join("")
      + option("sleep-set", "data-sleep-option=\"programme\"", "End of programme", playerSleepActive() && state.playerSleep.option === "programme", programmeKnown ? "" : "Not in guide data")
      + (playerSleepActive() ? option("sleep-set", "data-sleep-option=\"off\"", "Turn off", false) : "")
      + "</div>";
  }
  html += "<button type=\"button\" data-player-action=\"stream-info\" aria-pressed=\"" + (state.playerStreamInfoOpen ? "true" : "false") + "\">" + menuIcon("eye") + "<span>Stream info<small>" + (state.playerStreamInfoOpen ? "Showing" : "Hidden") + "</small></span></button>";
  if (playerSpeedAllowed(playerCurrentPlaybackKind())) {
    html += "<button type=\"button\" data-player-action=\"speed-menu\" aria-expanded=\"" + (section === "speed" ? "true" : "false") + "\">" + menuIcon("forward") + "<span>Playback speed<small>" + escapeHTML(playerSpeedLabel(state.playerSpeed || 1)) + "</small></span></button>";
    if (section === "speed") {
      html += "<div class=\"player-more-options\" role=\"group\" aria-label=\"Playback speed\">"
        + PLAYER_SPEEDS.map(function(rate) { return option("speed-set", "data-speed=\"" + rate + "\"", playerSpeedLabel(rate), (state.playerSpeed || 1) === rate); }).join("")
        + "</div>";
    }
  }
  return html;
}

function playerRefocusMenuAction(action) {
  const menu = byId("player-more-menu");
  const target = menu && menu.querySelector("[data-player-action=\"" + action + "\"]:not([disabled])");
  if (target && typeof target.focus === "function") target.focus();
}

// Returns true when `action` belongs to the player basics.
function handlePlayerBasicsAction(action, button) {
  if (action === "last-channel") {
    state.moreMenuOpen = false;
    renderPlayerMoreMenu();
    playerRecallLastChannel();
    return true;
  }
  if (action === "sleep-timer" || action === "speed-menu") {
    const section = action === "sleep-timer" ? "sleep" : "speed";
    state.playerMenuSection = state.playerMenuSection === section ? "" : section;
    renderPlayerMoreMenu();
    playerRefocusMenuAction(action);
    return true;
  }
  if (action === "sleep-set") {
    const option = button && button.getAttribute("data-sleep-option");
    state.playerMenuSection = "";
    if (option === "off") cancelPlayerSleepTimer();
    else setPlayerSleepTimer(option === "programme" ? "programme" : Number(option));
    state.moreMenuOpen = false;
    renderPlayerMoreMenu();
    focusPlayerOverlayOpener("player-more-button");
    return true;
  }
  if (action === "speed-set") {
    setPlayerSpeed(Number(button && button.getAttribute("data-speed")));
    renderPlayerMoreMenu();
    playerRefocusMenuAction("speed-menu");
    return true;
  }
  if (action === "stream-info") {
    togglePlayerStreamInfo();
    renderPlayerMoreMenu();
    playerRefocusMenuAction("stream-info");
    return true;
  }
  if (action === "sleep-resume") {
    playerSleepResume();
    return true;
  }
  return false;
}

// Called at the end of renderPlayerPage, which rebuilds the whole player view:
// re-attach everything that lives in `state` rather than in the DOM.
function restorePlayerBasicsUI() {
  renderPlayerNumberEntry();
  renderPlayerSleepEnded();
  renderPlayerStreamInfo();
  playerApplyPlaybackSpeed();
}
