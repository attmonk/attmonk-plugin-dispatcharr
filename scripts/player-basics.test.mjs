import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

// F-3 player basics. The pure helpers sit above the "Glue" marker in
// player_basics.js; the glue is exercised against small stubs.
const source = fs.readFileSync(new URL('../internal/plugin/ui/player_basics.js', import.meta.url), 'utf8');
const player = fs.readFileSync(new URL('../internal/plugin/ui/player.js', import.meta.url), 'utf8');
const app = fs.readFileSync(new URL('../internal/plugin/ui/app.js', import.meta.url), 'utf8');
const glueAt = source.indexOf('// 2. Glue');
assert.ok(glueAt > 0, 'player_basics.js keeps its pure/glue marker');
const PURE_NAMES = ['playerZapTarget', 'playerLastChannelAfterSwitch', 'playerResolveChannelNumber', 'createPlayerNumberEntry', 'playerSleepDeadline', 'playerSleepRemainingMs', 'playerSleepFormat', 'playerPlaybackKind', 'playerSpeedRequest', 'playerStreamInfo', 'playerKeyAction'];

function pure() {
  const ctx = vm.createContext({ setTimeout, clearTimeout });
  vm.runInContext(source.slice(0, glueAt), ctx);
  return vm.runInContext('({' + PURE_NAMES.join(',') + '})', ctx);
}
const P = pure();

function clock() {
  let now = 0, next = 1;
  const timers = new Map();
  return {
    setTimer(fn, ms) { const id = next++; timers.set(id, { fn, at: now + ms }); return id; },
    clearTimer(id) { timers.delete(id); },
    advance(ms) {
      const target = now + ms;
      for (;;) {
        const due = [...timers.entries()].filter(([, t]) => t.at <= target).sort((a, b) => a[1].at - b[1].at)[0];
        if (!due) break;
        timers.delete(due[0]); now = due[1].at; due[1].fn();
      }
      now = target;
    },
    pending() { return timers.size; }
  };
}
const channels = [{ id: 'a', number: '1', name: 'One' }, { id: 'b', number: '2', name: 'Two' }, { id: 'c', number: '10', name: 'Ten' }];

test('zapping steps through the displayed order and wraps at both ends', () => {
  assert.equal(P.playerZapTarget(channels, 'a', 1).id, 'b');
  assert.equal(P.playerZapTarget(channels, 'c', 1).id, 'a', 'wraps past the end');
  assert.equal(P.playerZapTarget(channels, 'a', -1).id, 'c', 'wraps past the start');
  assert.equal(P.playerZapTarget(channels, 'b', -1).id, 'a');
});

test('zapping follows the filtered list order, not the full lineup', () => {
  const filtered = [channels[2], channels[0]]; // e.g. a category or favorites order: Ten, One
  assert.equal(P.playerZapTarget(filtered, 'c', 1).id, 'a');
  assert.equal(P.playerZapTarget(filtered, 'a', 1).id, 'c');
  assert.equal(P.playerZapTarget(filtered, 'a', -1).id, 'c');
  assert.equal(P.playerZapTarget(filtered, 'c', -1).id, 'a');
});

test('zapping edge cases: channel not in list, single channel, empty list', () => {
  assert.equal(P.playerZapTarget(channels, 'zzz', 1).id, 'a');
  assert.equal(P.playerZapTarget(channels, 'zzz', -1).id, 'c');
  assert.equal(P.playerZapTarget([channels[0]], 'a', 1), null);
  assert.equal(P.playerZapTarget([], 'a', 1), null);
});

test('last channel remembers the previous channel only on a real switch', () => {
  assert.equal(P.playerLastChannelAfterSwitch('a', 'b', ''), 'a');
  assert.equal(P.playerLastChannelAfterSwitch('b', 'a', 'a'), 'b', 'toggles back and forth');
  assert.equal(P.playerLastChannelAfterSwitch('a', 'a', 'x'), 'x', 'retry keeps the memory');
  assert.equal(P.playerLastChannelAfterSwitch(undefined, 'a', ''), '');
});

test('number entry commits 2s after the last digit and each digit restarts the timer', () => {
  const c = clock(); const committed = []; const shown = [];
  const entry = P.createPlayerNumberEntry({ setTimer: c.setTimer, clearTimer: c.clearTimer, onCommit: v => committed.push(v), onChange: v => shown.push(v) });
  entry.press('1'); c.advance(1500);
  entry.press('0'); c.advance(1999);
  assert.deepEqual(committed, [], 'not yet 2s after the last digit');
  assert.equal(entry.value(), '10');
  c.advance(1);
  assert.deepEqual(committed, ['10']);
  assert.equal(entry.active(), false);
  assert.deepEqual(shown, ['1', '10', ''], 'the buffer is shown as typed, then cleared');
  assert.equal(c.pending(), 0);
});

test('Enter tunes at once and leaves no timer behind', () => {
  const c = clock(); const committed = [];
  const entry = P.createPlayerNumberEntry({ setTimer: c.setTimer, clearTimer: c.clearTimer, onCommit: v => committed.push(v) });
  entry.press('4'); entry.press('2'); c.advance(500);
  assert.equal(entry.commit(), '42');
  assert.deepEqual(committed, ['42']);
  c.advance(5000);
  assert.deepEqual(committed, ['42'], 'the old timer does not commit again');
  assert.equal(entry.commit(), '', 'Enter with nothing buffered does nothing');
});

test('Escape or Back cancels without tuning', () => {
  const c = clock(); const committed = []; let cancelled = 0;
  const entry = P.createPlayerNumberEntry({ setTimer: c.setTimer, clearTimer: c.clearTimer, onCommit: v => committed.push(v), onCancel: () => { cancelled += 1; } });
  entry.press('7'); entry.press('7');
  assert.equal(entry.cancel(), true);
  c.advance(10000);
  assert.deepEqual(committed, []);
  assert.equal(cancelled, 1);
  assert.equal(entry.cancel(), false, 'nothing left to cancel');
});

test('number entry ignores non-digits and caps the buffer', () => {
  const c = clock();
  const entry = P.createPlayerNumberEntry({ setTimer: c.setTimer, clearTimer: c.clearTimer, maxDigits: 3 });
  assert.equal(entry.press('a'), false);
  ['1', '2', '3', '4'].forEach(d => entry.press(d));
  assert.equal(entry.value(), '123');
});

test('an unknown number resolves to nothing; leading zeros match', () => {
  assert.equal(P.playerResolveChannelNumber(channels, '99'), null);
  assert.equal(P.playerResolveChannelNumber(channels, ''), null);
  assert.equal(P.playerResolveChannelNumber(channels, '010').id, 'c');
  assert.equal(P.playerResolveChannelNumber([{ id: 'n', number: 5 }], '5').id, 'n', 'numeric channel numbers match');
});

test('sleep timer: minute options and end-of-programme maths', () => {
  const now = 1_700_000_000_000;
  for (const minutes of [15, 30, 60, 90]) assert.equal(P.playerSleepDeadline(minutes, now), now + minutes * 60000);
  assert.equal(P.playerSleepDeadline(45, now), null, 'only the listed lengths');
  const endUnix = now / 1000 + 1234;
  assert.equal(P.playerSleepDeadline('programme', now, { endUnix }), endUnix * 1000, 'fires exactly at the programme end');
  assert.equal(P.playerSleepDeadline('programme', now, null), null, 'no guide data');
  assert.equal(P.playerSleepDeadline('programme', now, { title: 'x' }), null, 'no end time');
  assert.equal(P.playerSleepDeadline('programme', now, { endUnix: now / 1000 - 5 }), null, 'already over');
  assert.equal(P.playerSleepDeadline('programme', now, { endUnix: now / 1000 }), null, 'ends right now');
  assert.equal(P.playerSleepRemainingMs(now + 5000, now + 2000), 3000);
  assert.equal(P.playerSleepRemainingMs(now, now + 2000), 0, 'never negative');
  assert.equal(P.playerSleepFormat(15 * 60000), '15:00');
  assert.equal(P.playerSleepFormat(14 * 60000 + 59200), '15:00', 'rounds up so it never shows 0:00 early');
  assert.equal(P.playerSleepFormat(9000), '0:09');
  assert.equal(P.playerSleepFormat(90 * 60000), '1:30:00');
  assert.equal(P.playerSleepFormat(0), '0:00');
});

test('stream info never shows a URL, even when given one', () => {
  const url = 'https://tv.example.org:8443/dispatcharr/stream?channel_id=42&token=s3cr3t';
  const info = P.playerStreamInfo({ width: 1920, height: 1080, codec: 'avc1.640028', bitrate: 4_200_000, dropped: 12, total: 3400, url, streamUrl: url, src: url, href: url, manifest: '/media/index.m3u8' });
  assert.deepEqual([...info.rows.map(r => r.label)], ['Resolution', 'Codec', 'Bitrate (est.)', 'Dropped frames']);
  assert.equal(info.rows[1].value, 'H.264 (avc1.640028)');
  assert.equal(info.rows[0].value, '1920×1080');
  assert.equal(info.rows[2].value, '4.2 Mbps');
  assert.equal(info.rows[3].value, '12 of 3400 (0.4%)');
  const blob = JSON.stringify(info);
  for (const part of ['http', 'example', '8443', 'token', 's3cr3t', 'channel_id', 'm3u8', 'dispatcharr', '/media']) assert.ok(!blob.includes(part), 'leaked ' + part);
  // URL-ish text smuggled into a string field is dropped, not trimmed.
  for (const codec of [url, 'tv.example.org', 'host:8443', '192.168.1.20', '/x/y', 'index.m3u8', 'a?b=c', 'user@host', 'cdn.example.io', 'stream.cdn-host.co.uk', 'tv.provider.xyz', 'token_ab12CD34']) {
    assert.equal(P.playerStreamInfo({ codec }).rows.length, 0, 'codec ' + codec + ' must be dropped');
  }
  assert.equal(P.playerStreamInfo({ codec: 'hvc1.2.4.L120.90, mp4a.40.2' }).rows[0].value, 'HEVC (hvc1.2.4.L120.90, mp4a.40.2)');
  assert.equal(P.playerStreamInfo({}).rows.length, 0, 'unknown values are omitted, not guessed');
});

test('playback speed is refused for live and clamped for replay, VOD and recordings', () => {
  assert.deepEqual({ ...P.playerSpeedRequest('live', 2) }, { allowed: false, rate: 1 });
  assert.deepEqual({ ...P.playerSpeedRequest('live', 0.5) }, { allowed: false, rate: 1 });
  assert.equal(P.playerPlaybackKind({ replay: false }), 'live');
  assert.equal(P.playerPlaybackKind({ replay: true }), 'replay');
  for (const kind of ['replay', 'vod', 'recording']) {
    assert.equal(P.playerSpeedRequest(kind, 1.5).rate, 1.5);
    assert.equal(P.playerSpeedRequest(kind, 9).rate, 2);
    assert.equal(P.playerSpeedRequest(kind, 0.1).rate, 0.5);
    assert.equal(P.playerSpeedRequest(kind, 'x').rate, 1);
  }
  assert.equal(P.playerPlaybackKind({ replay: false, kind: 'vod' }), 'vod');
});

function key(k, extra) { return { key: k, keyCode: 0, ctrlKey: false, metaKey: false, altKey: false, repeat: false, ...extra }; }

test('key map: digits, numpad, remote digits, channel keys, page keys, last channel', () => {
  const act = (e, ctx) => P.playerKeyAction(e, ctx);
  for (let d = 0; d <= 9; d++) assert.deepEqual({ ...act(key(String(d))) }, { type: 'digit', digit: String(d) });
  assert.equal(act(key('Unidentified', { keyCode: 53 })).digit, '5', 'remote digit by keyCode');
  assert.equal(act(key('Unidentified', { keyCode: 103 })).digit, '7', 'numpad keyCode');
  assert.equal(act(key('End', { keyCode: 97 })), null, 'numpad 1 with NumLock off is End, not a digit');
  assert.equal(act(key('ChannelUp')).step, 1);
  assert.equal(act(key('ChannelDown')).step, -1);
  assert.equal(act(key('', { keyCode: 427 })).step, 1, 'Tizen CH+');
  assert.equal(act(key('', { keyCode: 428 })).step, -1, 'Tizen CH-');
  assert.equal(act(key('PageUp')).step, 1);
  assert.equal(act(key('PageDown')).step, -1);
  assert.equal(act(key('PageUp'), { pageZap: false }), null, 'leaves paging to a scrolling panel');
  assert.equal(act(key('ArrowUp')), null, 'D-pad arrows only zap when allowed');
  assert.equal(act(key('ArrowUp'), { arrowZap: true }).step, 1);
  assert.equal(act(key('ArrowDown'), { arrowZap: true }).step, -1);
  assert.equal(act(key('l')).type, 'last');
  assert.equal(act(key('MediaLast')).type, 'last');
});

test('key map: Enter/OK and Escape/Back only belong to number entry while digits are buffered', () => {
  const act = (e, ctx) => P.playerKeyAction(e, ctx);
  for (const k of ['Enter', 'Escape', 'Backspace']) assert.equal(act(key(k)), null, k + ' passes through when nothing is buffered');
  assert.equal(act(key('Enter'), { numberEntryActive: true }).type, 'commit');
  for (const e of [key('Escape'), key('Backspace'), key('BrowserBack'), key('GoBack'), key('', { keyCode: 461 }), key('', { keyCode: 10009 })]) assert.equal(act(e, { numberEntryActive: true }).type, 'cancel');
});

test('key map: modified keys and auto-repeat are ignored; existing shortcuts are untouched', () => {
  const act = (e, ctx) => P.playerKeyAction(e, ctx);
  assert.equal(act(key('1', { ctrlKey: true })), null, 'Ctrl+1 stays a browser shortcut');
  assert.equal(act(key('1', { metaKey: true })), null);
  assert.equal(act(key('l', { altKey: true })), null);
  assert.equal(act(key('PageUp', { repeat: true })), null);
  for (const k of [' ', 'k', 'K', 'f', 'F', 'Tab', 'Escape']) assert.equal(act(key(k)), null, k + ' is not a basics key');
});

// ---- glue ----

function glue() {
  const nodes = {};
  const node = id => nodes[id] || (nodes[id] = { id, innerHTML: '', textContent: '', cls: new Set(), classList: { add(c) { nodes[id].cls.add(c); }, remove(c) { nodes[id].cls.delete(c); }, toggle() {} } });
  const toasts = []; const played = [];
  const all = [{ id: 'a', number: '1', name: 'One' }, { id: 'b', number: '2', name: 'Two' }, { id: 'c', number: '10', name: 'Ten' }];
  const calls = { visible: [] };
  const state = { view: 'player', playerChromeIdle: true, currentChannel: all[0], playerReturnContext: { view: 'guide' }, playerSpeed: 1, playerStreamInfoOpen: false };
  const video = { playbackRate: 1, defaultPlaybackRate: 1, videoWidth: 1280, videoHeight: 720, getVideoPlaybackQuality: () => ({ droppedVideoFrames: 3, totalVideoFrames: 300 }) };
  const ctx = vm.createContext({
    state, setTimeout, clearTimeout, setInterval: () => 1, clearInterval() {},
    byId: id => (id === 'player' ? video : node(id)),
    escapeHTML: v => String(v).replace(/[&<>"']/g, c => '&#' + c.charCodeAt(0) + ';'),
    showPlayerToast: m => toasts.push(m),
    visibleChannels: (ignoreQuery, view) => { calls.visible.push([ignoreQuery, view]); return view === 'favorites' ? [all[2], all[0]] : all; },
    effectiveChannels: () => all,
    channelByID: id => all.find(c => c.id === id) || null,
    playChannel: (channel, options) => { played.push([channel.id, options]); state.currentChannel = channel; },
    isRewindableChannel: channel => !!(channel && channel.replay),
    icon: n => n, menuIcon: n => n, liveProgram: () => null,
    hasOpenPlayerOverlay: () => false, sportsFirstPlayerActive: () => false,
    playerShortcutTargetIsControl: target => !!(target && target.control)
  });
  vm.runInContext(source, ctx);
  const run = code => vm.runInContext(code, ctx);
  return { state, video, nodes, toasts, played, calls, run, ctx, all };
}
const keyEvent = (k, target, extra) => ({ ...key(k), target: target || {}, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; }, ...extra });

test('glue: channel keys zap in the order of the view the player was opened from', () => {
  const g = glue();
  assert.equal(g.run('handlePlayerBasicsKey')(keyEvent('ChannelUp')), true);
  assert.deepEqual(JSON.parse(JSON.stringify(g.played.pop())), ['b', { historyMode: 'replace' }], 'zapping replaces history instead of stacking entries');
  g.state.playerReturnContext = { view: 'favorites' };
  g.state.currentChannel = g.all[2];
  g.run('handlePlayerBasicsKey')(keyEvent('PageUp'));
  assert.equal(g.played.pop()[0], 'a', 'favorites order Ten, One wraps to One');
  assert.deepEqual(g.calls.visible.at(-1), [false, 'favorites']);
});

test('glue: a folder or guide zaps through exactly the channels it showed, in that order', () => {
  const g = glue();
  g.state.playerReturnContext = { view: 'live', zapIDs: ['c', 'a'] };
  g.state.currentChannel = g.all[2];
  g.run('handlePlayerBasicsKey')(keyEvent('ChannelUp'));
  assert.equal(g.played.pop()[0], 'a', 'the folder showed Ten, One');
  g.run('handlePlayerBasicsKey')(keyEvent('ChannelUp'));
  assert.equal(g.played.pop()[0], 'c', 'and wraps within it, never reaching filtered-out channels');
  g.state.playerReturnContext = { view: 'live', zapIDs: ['gone'] };
  g.state.currentChannel = g.all[0];
  g.run('handlePlayerBasicsKey')(keyEvent('ChannelUp'));
  assert.equal(g.played.pop()[0], 'b', 'a snapshot of unknown channels falls back to the view order');
});

test('glue: the zap snapshot is the guide rows or the live folder list, else empty', () => {
  const g = glue();
  g.state.guideChannels = [g.all[1], g.all[0]];
  assert.deepEqual([...g.run('playerZapSnapshot')('guide')], ['b', 'a'], 'the guide rows are snapshotted');
  g.state.browseChannelIDs = ['c'];
  assert.deepEqual([...g.run('playerZapSnapshot')('live')], ['c']);
  assert.deepEqual([...g.run('playerZapSnapshot')('home')], [], 'views without their own list fall back');
  g.state.browseChannelIDs = undefined;
  assert.deepEqual([...g.run('playerZapSnapshot')('live')], [], 'no list yet means no snapshot');
  g.state.playerReturnContext = { view: 'live', zapIDs: [] };
  g.run('handlePlayerBasicsKey')(keyEvent('ChannelUp'));
  assert.equal(g.played.pop()[0], 'b', 'an empty snapshot falls back to the view order');
});

test('wiring: playChannel records the zap snapshot and renderLivePage stores the displayed IDs', () => {
  const playChannel = player.slice(player.indexOf('async function playChannel('));
  assert.match(playChannel.slice(0, playChannel.indexOf('\n}\n')), /zapIDs: playerZapSnapshot\(state\.view\)/, 'the return context carries the snapshot');
  const live = app.slice(app.indexOf('function renderLivePage('));
  const body = live.slice(0, live.indexOf('\n}\n'));
  assert.equal(body.split('state.browseChannelIDs = filteredChannels.map(').length - 1, 2, 'both the folder and the plain branch store what they display');
});

test('glue: typing in inputs and focused controls do not trigger the keys', () => {
  const g = glue();
  const input = { closest: sel => (/input/.test(sel) ? {} : null) };
  for (const k of ['1', 'ChannelUp', 'PageDown', 'l', 'ArrowUp']) {
    const e = keyEvent(k, input);
    assert.equal(g.run('handlePlayerBasicsKey')(e), false, k);
    assert.equal(e.defaultPrevented, false);
  }
  assert.equal(g.played.length, 0);
  const onButton = { control: true, closest: () => null };
  assert.equal(g.run('handlePlayerBasicsKey')(keyEvent('ArrowUp', onButton)), false, 'D-pad Up on a focused control keeps moving focus');
  assert.equal(g.run('handlePlayerBasicsKey')(keyEvent('ArrowUp', { closest: () => null })), true, 'D-pad Up on the player zaps while the controls are hidden');
  g.state.playerChromeIdle = false;
  assert.equal(g.run('handlePlayerBasicsKey')(keyEvent('ArrowUp', { closest: () => null })), false, 'with the controls showing, D-pad Up goes to spatial navigation');
  assert.equal(g.run('handlePlayerBasicsKey')(keyEvent('ChannelUp', { closest: () => null })), true, 'ChannelUp always zaps');
});

test('glue: PageUp/PageDown inside the guide panel scroll it instead of zapping', () => {
  const g = glue();
  const inPanel = { closest: sel => (/player-guide-panel/.test(sel) ? {} : null) };
  assert.equal(g.run('handlePlayerBasicsKey')(keyEvent('PageDown', inPanel)), false);
  assert.equal(g.played.length, 0);
});

test('glue: digits tune after the timeout, Enter tunes now, Escape cancels, unknown says so', () => {
  const g = glue();
  const press = k => g.run('handlePlayerBasicsKey')(keyEvent(k));
  const tuned = g.run('handlePlayerNumberEntryKey');
  press('2'); press('0');
  assert.match(g.nodes['player-number-entry'].innerHTML, /20/);
  assert.ok(g.nodes['player-number-entry'].cls.has('show'));
  assert.equal(tuned(keyEvent('Escape')), true, 'Escape is consumed by number entry');
  assert.equal(g.nodes['player-number-entry'].textContent, '');
  assert.equal(g.played.length, 0);
  press('9'); press('9');
  assert.equal(tuned(keyEvent('Enter')), true);
  assert.equal(g.played.length, 0, 'no channel 99: tune to nothing');
  assert.equal(g.toasts.at(-1), 'No channel 99');
  press('1'); press('0');
  assert.equal(tuned(keyEvent('Enter')), true);
  assert.equal(g.played.pop()[0], 'c', 'channel 10');
  assert.equal(tuned(keyEvent('Escape')), false, 'Escape passes through once nothing is buffered');
  g.state.playerNumberEntry.cancel();
});

test('glue: stream info output has no URL even when the player holds one', () => {
  const g = glue();
  const url = 'https://tv.example.org/dispatcharr/stream?channel_id=42&token=s3cr3t';
  g.state.playerStreamInfoOpen = true;
  g.state.hls = { currentLevel: 0, levels: [{ videoCodec: 'avc1.640028', bitrate: 3_000_000, url: [url], uri: url, name: url }], url };
  g.state.tsPlayer = { mediaInfo: { videoCodec: url }, url };
  g.video.src = url; g.video.currentSrc = url;
  g.run('renderPlayerStreamInfo')();
  const html = g.nodes['player-stream-info'].innerHTML;
  assert.match(html, /1280×720/); assert.match(html, /avc1\.640028/); assert.match(html, /3\.0 Mbps/); assert.match(html, /3 of 300/);
  for (const part of ['http', 'example', 'token', 's3cr3t', 'channel_id', 'stream?']) assert.ok(!html.includes(part), 'overlay leaked ' + part);
  g.state.playerStreamInfoOpen = false; g.run('renderPlayerStreamInfo')();
  assert.equal(g.nodes['player-stream-info'].textContent, '');
});

test('glue: speed is refused on live and applied on replay', () => {
  const g = glue();
  assert.equal(g.run('setPlayerSpeed')(2), false);
  assert.equal(g.video.playbackRate, 1);
  assert.match(g.toasts.at(-1), /live/i);
  assert.equal(g.run('playerBasicsMenuHTML')().includes('speed-menu'), false, 'live has no speed control');
  g.state.currentChannel = { id: 'r', replay: true };
  assert.equal(g.run('setPlayerSpeed')(1.5), true);
  assert.equal(g.video.playbackRate, 1.5);
  assert.ok(g.run('playerBasicsMenuHTML')().includes('speed-menu'));
  // Switching to a live channel while a speed is set snaps back to 1x.
  g.state.currentChannel = g.all[0];
  g.run('playerApplyPlaybackSpeed')();
  assert.equal(g.video.playbackRate, 1);
  assert.equal(g.state.playerSpeed, 1);
});

test('glue: sleep timer fires once, stops playback and keeps running across a channel change', () => {
  const g = glue();
  let stopped = 0, watch = 0;
  g.ctx.stopPlayback = () => { stopped += 1; };
  g.ctx.stopCurrentWatch = () => { watch += 1; };
  g.ctx.closePlayerPopovers = () => {}; g.ctx.updateCenterPlayButton = () => {};
  g.ctx.renderPlayerMoreMenu = () => {}; g.ctx.focusPlayerOverlayOpener = () => {};
  g.ctx.document = { querySelector: () => null };
  g.state.view = 'player';
  assert.equal(g.run('setPlayerSleepTimer')(15), true);
  g.state.currentChannel = g.all[1]; // zap: the timer is state, not channel
  assert.ok(g.state.playerSleep && g.state.playerSleep.endsAt > Date.now());
  assert.equal(g.run('playerSleepSummary')().endsWith('left'), true);
  g.state.playerSleep.endsAt = Date.now() - 1;
  g.run('playerSleepTick')();
  assert.equal(stopped, 1); assert.equal(watch, 1);
  assert.equal(g.state.playerSleep, null);
  assert.equal(g.state.playerSleepEnded, true);
  assert.match(g.nodes['player-sleep-ended'].innerHTML, /Sleep timer ended/);
  assert.equal(g.run('setPlayerSleepTimer')('programme'), false, 'no guide data: refuses and says so');
  assert.match(g.toasts.at(-1), /not known/);
});

test('glue: leaving the player cancels buffered digits, the sleep timer, stream info and speed', async () => {
  const g = glue();
  const press = k => g.run('handlePlayerBasicsKey')(keyEvent(k));
  g.ctx.renderPlayerMoreMenu = () => {}; g.ctx.document = { querySelector: () => null };
  press('1'); press('0');
  g.run('setPlayerSleepTimer')(15);
  assert.ok(g.state.playerSleep, 'the timer started');
  g.state.playerStreamInfoOpen = true;
  g.state.playerSpeed = 1.5;
  g.state.view = 'guide';
  g.run('playerBasicsLeave')();
  assert.equal(g.state.playerNumberEntry.active(), false, 'leaving clears the digit buffer itself');
  await new Promise(resolve => setTimeout(resolve, 2200));
  assert.equal(g.played.length, 0, 'digits typed before leaving must not tune and reopen the player');
  assert.equal(g.state.playerSleep, null);
  assert.equal(g.state.playerStreamInfoOpen, false);
  assert.equal(g.state.playerSpeed, 1);
});

test('glue: a number commit that lands after the player closed does nothing', () => {
  const g = glue();
  g.state.view = 'guide';
  g.run('playerTuneNumber')('10');
  assert.equal(g.played.length, 0);
});

test('glue: a sleep timer that fires outside the player stops nothing', () => {
  const g = glue();
  let stopped = 0;
  g.ctx.stopPlayback = () => { stopped += 1; }; g.ctx.stopCurrentWatch = () => {};
  g.ctx.renderPlayerMoreMenu = () => {}; g.ctx.document = { querySelector: () => null };
  g.run('setPlayerSleepTimer')(15);
  g.state.view = 'guide';
  g.run('playerSleepFire')();
  assert.equal(stopped, 0, 'with the player closed there is nothing to stop');
  assert.notEqual(g.state.playerSleepEnded, true);
});
