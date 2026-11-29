import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

// S-3 "This game". The pure list-building helpers sit above the "Glue" marker
// in player_this_game.js. The glue runs against the real game-finding code
// from sports.js (playerSportsEvents, playerSportsCurrentEvent,
// rankedSportsBroadcasts, ...) so the list is proven to reuse it, with small
// stubs for everything else. The stub menu records the markup the player
// would render in `html`.
const ui = name => fs.readFileSync(new URL('../internal/plugin/ui/' + name, import.meta.url), 'utf8');
const source = ui('player_this_game.js');
const glueAt = source.indexOf('// 2. Glue');
assert.ok(glueAt > 0, 'player_this_game.js keeps its pure/glue marker');

const PURE = ['thisGameMediumOrBetter', 'thisGameFeedLabel', 'thisGameRows', 'thisGameRowSecondary', 'thisGameRowAriaLabel', 'thisGameSignature', 'thisGamePickEvent', 'thisGameChannelListed', 'thisGameFetchDue', 'thisGameBackoffMs'];
function pure() {
  const ctx = vm.createContext({});
  vm.runInContext(source.slice(0, glueAt), ctx);
  const raw = vm.runInContext('({' + PURE.join(',') + '})', ctx);
  // Arrays built inside the vm context have another realm's prototype, which
  // deepStrictEqual rejects; clone structured results into this realm.
  const here = value => value !== null && typeof value === 'object' ? JSON.parse(JSON.stringify(value)) : value;
  return Object.fromEntries(PURE.map(name => [name, (...args) => here(raw[name](...args))]));
}
const P = pure();

function topLevelFunction(file, name) {
  const text = ui(file);
  const start = text.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' exists in ' + file);
  const next = text.indexOf('\nfunction ', start + 1);
  return text.slice(start, next < 0 ? undefined : next);
}

const lineup = [
  { id: 'home', number: '201', name: 'Hawks Home', logoUrl: 'https://img.example/h.png' },
  { id: 'away', number: '202', name: 'Owls Away' },
  { id: 'alt', number: '203', name: 'Alt Cast' },
  { id: 'solo', number: '9', name: 'Solo Sports' },
];
const byId = id => lineup.find(c => c.id === id) || null;
const feed = (id, extra) => Object.assign({ id, name: id, confidence: 'high', score: 120 }, extra);

test('rows keep only medium-or-better matches that exist in the lineup, once each, and mark the current one', () => {
  const rows = P.thisGameRows([
    feed('home', { sportsTraits: ['Home feed'] }),
    feed('away', { confidence: 'medium', score: 80, sportsTraits: ['Likely away'] }),
    feed('alt', { confidence: 'low', score: 90 }),
    feed('alt', { confidence: '', score: 20 }),
    feed('ghost'),
    feed('home'),
  ], 'home', byId);
  assert.deepEqual(rows.map(r => r.id), ['home', 'away']);
  assert.deepEqual(rows.map(r => r.current), [true, false]);
  assert.equal(rows[0].number, '201');
  assert.equal(rows[1].label, 'Likely away · Medium match');
});

test('the rule is the server confidence (medium or high), not the player score of 60', () => {
  const rows = P.thisGameRows([feed('home', { confidence: 'medium', score: 30 }), feed('away', { confidence: 'high', score: 28 })], 'home', byId);
  assert.deepEqual(rows.map(r => r.id), ['home', 'away'], 'medium confidence below score 60 is shown');
  assert.deepEqual(P.thisGameRows([feed('home', { confidence: '', score: 100 }), feed('away', { confidence: '', score: 100 })], 'home', byId).map(r => r.id), ['home', 'away'], 'guide-derived matches have no label; the server keeps them at its minimum score');
  assert.deepEqual(P.thisGameRows([feed('home', { confidence: '', score: 27 }), feed('away', { confidence: '', score: 27 })], 'home', byId), [], 'below the server minimum of 28');
  assert.equal(P.thisGameMediumOrBetter({ id: 'x', confidence: 'MEDIUM', score: 1 }), true);
  assert.equal(P.thisGameMediumOrBetter({ id: 'x', confidence: 'low', score: 500 }), false);
});

test('picker: a game on air now beats an upcoming one, then soonest start, with the payload order as the tiebreak', () => {
  const now = 10000;
  const c = (id, extra, index, followed) => ({ event: Object.assign({ id }, extra), index, followed: !!followed });
  const pick = (list) => (P.thisGamePickEvent(list, now) || {}).id;
  assert.equal(pick([c('next', { startUnix: now + 60 }, 0), c('now', { startUnix: now - 600, endUnix: now + 3000 }, 1)]), 'now');
  assert.equal(pick([c('later', { startUnix: now + 600 }, 0), c('soon', { startUnix: now + 60 }, 1)]), 'soon');
  assert.equal(pick([c('over', { startUnix: now - 9000, endUnix: now - 100 }, 0), c('next', { startUnix: now + 300 }, 1)]), 'next', 'a game past its scheduled end is a last resort');
  assert.equal(pick([c('over', { startUnix: now - 9000, endUnix: now - 100 }, 0)]), 'over');
  assert.equal(pick([c('a', { startUnix: now - 10 }, 0), c('b', { startUnix: now - 10 }, 1)]), 'a', 'ties keep the payload order');
  assert.equal(pick([c('a', { startUnix: now - 10 }, 0), c('b', { startUnix: now - 10 }, 1, true)]), 'b', 'followed breaks a tie');
  assert.equal(pick([c('noEnd', { startUnix: now - 7200 }, 0)]), 'noEnd', 'no end time means not known to be over');
  assert.equal(P.thisGamePickEvent([], now), null);
});

test('fetch decision: missing or stale payload, skipped for unlisted channels, held back while retrying', () => {
  const base = { now: 1e9, hasPayload: true, loadedAt: 1e9 - 30000, retryAt: 0, listed: true };
  assert.equal(P.thisGameFetchDue(base), false, 'fresh');
  assert.equal(P.thisGameFetchDue(Object.assign({}, base, { loadedAt: 1e9 - 61000 })), true, 'older than 60s');
  assert.equal(P.thisGameFetchDue(Object.assign({}, base, { hasPayload: false })), true, 'nothing loaded');
  assert.equal(P.thisGameFetchDue(Object.assign({}, base, { loadedAt: 1e9 - 61000, listed: false })), false, 'channel has no match in the payload');
  assert.equal(P.thisGameFetchDue(Object.assign({}, base, { loadedAt: 1e9 - 31 * 60000, listed: false })), true, 'but not forever');
  assert.equal(P.thisGameFetchDue(Object.assign({}, base, { hasPayload: false, retryAt: 1e9 + 1 })), false, 'backing off');
  assert.equal(P.thisGameBackoffMs(1), 60000);
  assert.equal(P.thisGameBackoffMs(2), 300000);
  assert.equal(P.thisGameBackoffMs(9), 300000);
  assert.equal(P.thisGameChannelListed([{ channels: [feed('home')] }], 'home'), true);
  assert.equal(P.thisGameChannelListed([{ channels: [feed('home', { confidence: 'low' })] }], 'home'), false);
  assert.equal(P.thisGameChannelListed(null, 'home'), false);
});

test('rows are empty when the game has only this channel, or the current channel is not on the list', () => {
  assert.deepEqual(P.thisGameRows([feed('home')], 'home', byId), []);
  assert.deepEqual(P.thisGameRows([feed('home'), feed('away', { confidence: 'low' })], 'home', byId), []);
  assert.deepEqual(P.thisGameRows([feed('home'), feed('away')], 'solo', byId), []);
  assert.deepEqual(P.thisGameRows([feed('home'), feed('ghost')], 'home', byId), []);
  assert.deepEqual(P.thisGameRows(null, 'home', byId), []);
  assert.deepEqual(P.thisGameRows([feed('home'), feed('away')], 'home', null), []);
});

test('a long list is capped but always keeps the current channel', () => {
  const many = Array.from({ length: 12 }, (_, i) => ({ id: 'c' + i, number: String(i), name: 'C' + i }));
  const rows = P.thisGameRows(many.map(c => feed(c.id)), 'c11', id => many.find(c => c.id === id));
  assert.equal(rows.length, 8);
  assert.ok(rows.some(r => r.id === 'c11' && r.current));
  assert.deepEqual(rows.slice(0, 7).map(r => r.id), ['c0', 'c1', 'c2', 'c3', 'c4', 'c5', 'c6'], 'ranking order is kept');
});

test('labels use the feed label, drop the Live placeholder and only mention confidence when useful', () => {
  assert.equal(P.thisGameFeedLabel({ sportsTraits: ['Home feed', 'Major network'], confidence: 'high' }), 'Home feed · Major network');
  assert.equal(P.thisGameFeedLabel({ sportsTraits: ['Live'], confidence: 'high' }), 'High match');
  assert.equal(P.thisGameFeedLabel({ sportsTraits: ['Live'], confidence: 'medium' }), 'Medium match');
  assert.equal(P.thisGameFeedLabel({ sportsTraits: ['Live'], confidence: '' }), '');
  assert.equal(P.thisGameFeedLabel({ sportsPreferred: true, sportsTraits: ['Away feed'], confidence: 'high' }), 'Preferred · Away feed');
  const row = { name: 'Hawks Home', number: '201', label: 'Home feed', current: true };
  assert.equal(P.thisGameRowSecondary(row), 'Ch 201 · Now playing · Home feed');
  assert.equal(P.thisGameRowAriaLabel(row), 'Hawks Home, channel 201, Home feed, now playing');
  assert.equal(P.thisGameRowAriaLabel({ name: 'Owls Away', number: '', label: '', current: false }), 'Owls Away, switch');
});

// A tiny stand-in for the More menu: it parses the buttons out of the markup
// the real renderPlayerMoreMenu produces, so focus handling runs against it.
function parseButtons(html, document) {
  return (html.match(/<button\b[^>]*>/g) || []).map(tag => {
    const attrs = {};
    tag.replace(/([a-z-]+)="([^"]*)"/g, (_, name, value) => { attrs[name] = value; return ''; });
    const el = { attrs, getAttribute: name => (name in attrs ? attrs[name] : null), focus() { document.activeElement = el; el.focused = (el.focused || 0) + 1; } };
    return el;
  });
}

function glue(options) {
  options = options || {};
  const clock = { t: 1_800_000_000_000 };
  const game = (id, extra) => Object.assign({
    id, live: true, startUnix: Math.floor(clock.t / 1000) - 1800, home: { name: 'Hawks' }, away: { name: 'Owls' },
    channels: [
      feed('home', { reason: 'Home feed' }),
      feed('away', { confidence: 'medium', score: 80, reason: 'Away feed' }),
      feed('alt', { confidence: 'low', score: 90 }),
    ],
  }, extra);
  const state = {
    view: 'player', moreMenuOpen: true, sportsLoading: false, aspectMode: 'fit',
    currentChannel: byId(options.current || 'home'),
    sports: { events: [game('g1')] }, sportsLoadedAt: clock.t,
  };
  const played = [], toasts = [], appToasts = [], loads = [], network = [];
  const document = { activeElement: null, fullscreenElement: null };
  const menu = {
    html: '', buttons: [], classes: new Set(), renders: 0,
    classList: { contains: c => menu.classes.has(c), toggle: (c, on) => { if (on) menu.classes.add(c); else menu.classes.delete(c); } },
    set innerHTML(html) { menu.html = html; menu.renders += 1; menu.buttons = parseButtons(html, document); },
    contains: el => menu.buttons.includes(el),
    querySelectorAll: () => menu.buttons.slice(),
  };
  const ctx = vm.createContext({
    state, document, console, Date: { now: () => clock.t }, Math, Number, String, Array, Object, Promise, Error, JSON,
    items: v => Array.isArray(v) ? v : [], lower: v => String(v == null ? '' : v).toLowerCase(),
    escapeHTML: v => String(v == null ? '' : v).replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[ch]),
    logoHTML: c => '<img class="logo" src="' + (c.logoUrl || '') + '" alt="">', menuIcon: () => '',
    prefs: () => ({ recentChannels: options.recent || [] }),
    channelByID: byId, channelMatchesProfileSelection: options.profileFilter || (() => true),
    hiddenMap: () => options.hidden || {},
    sportsEnabled: () => options.sportsEnabled !== false, sportsFirstPlayerActive: () => options.sportsFirst === true,
    sportsEventIsLive: e => !!e.live, sportsEventIsFollowed: () => false, sportsScoresHidden: () => true,
    sportsCompanionDelay: () => 0, sportsEventStartSort: () => 0,
    sportsPreferredChannelMap: () => ({}), sportsPreferredNetworkMap: () => ({}), sportsTeamName: t => (t && t.name) || '',
    byId: id => id === 'player-more-menu' ? menu : (id === 'player-more-button' ? { setAttribute() {} } : null),
    updatePlayerChrome() {},
    playerBasicsMenuHTML: () => '<button type="button" data-player-action="sleep-timer">Sleep</button>'
      + '<button type="button" data-player-action="sleep-set" data-sleep-option="15">15</button>'
      + '<button type="button" data-player-action="sleep-set" data-sleep-option="30">30</button>',
    focusPlayerOverlayOpener() {}, showPlayerToast: m => toasts.push(m), showAppToast: m => appToasts.push(m),
    playChannel: (channel, opts) => played.push([channel.id, opts]),
  });
  if (options.realLoad) {
    // The real loadSports against a controllable network and no-op page refreshers.
    Object.assign(ctx, {
      siloUserIsAdmin: () => true, readableError: e => (e && e.message) || '',
      getJSONWithin: url => { network.push(url); return options.fail ? Promise.reject(new Error('offline')) : Promise.resolve({ events: [game('g1')], leagues: [] }); },
      dropPhantomSportsFollows() {}, applySportsFavoritesToPayload() {}, loadSportsLeagueTeams() {}, sportsLeagueByID() {}, loadSportsReplays() {},
      scheduleSportsPoll: () => true, stopSportsPoll() {}, renderRail() {}, renderSportsPage() {}, renderAdminSportsSettings() {},
      updateMyTVSearchSurface() {}, ensureMyTVTeamCatalog() {}, updateSearchPageResults() {}, renderPlayerSportsDrawer() {},
    });
    vm.runInContext(topLevelFunction('sports.js', 'loadSports'), ctx);
  } else {
    ctx.loadSports = (force, prepared, quiet) => { loads.push([force, prepared, quiet]); return Promise.resolve(state.sports); };
  }
  const real = ['uniqueEventChannels', 'playerSportsEventIsLive', 'rankedSportsBroadcasts', 'sportsBroadcastTraits', 'sportsChannelFeedLabel', 'sportsBroadcastNetworkKey']
    .map(n => topLevelFunction('sports.js', n)).join('\n');
  vm.runInContext(real, ctx);
  vm.runInContext(topLevelFunction('player_basics.js', 'playerTuneChannel') + '\n' + topLevelFunction('player_basics.js', 'playerChannelLabel'), ctx);
  vm.runInContext(source.slice(source.indexOf('const THIS_GAME_MAX_ROWS'), source.length), ctx);
  // The real More menu, so placement and the open/closed handling are the shipped ones.
  vm.runInContext(topLevelFunction('player.js', 'renderPlayerMoreMenu'), ctx);
  return { ctx, state, menu, document, played, toasts, appToasts, loads, network, clock, game,
    run: n => vm.runInContext(n, ctx),
    open() { state.moreMenuOpen = true; ctx.renderPlayerMoreMenu(); },
    close() { state.moreMenuOpen = false; ctx.renderPlayerMoreMenu(); },
    flush: async () => { for (let i = 0; i < 6; i++) await new Promise(r => setImmediate(r)); } };
}

const nowUnix = g => Math.floor(g.clock.t / 1000);

function button(id) {
  return { getAttribute: name => name === 'data-this-game-channel' ? id : null };
}

const infoRows = g => Array.from(g.run('playerThisGameInfo')().rows, r => r.id);

test('glue: the menu section names the game, numbers and marks each channel and carries no URL', () => {
  const g = glue();
  g.state.currentChannel = Object.assign({}, g.state.currentChannel, { streamUrl: 'http://provider.invalid/live/u/p/1.ts' });
  g.open();
  const html = g.menu.html;
  assert.ok(html.startsWith('<div class="player-more-kicker">This game</div><div class="player-this-game-title">Owls at Hawks</div>'), 'visible title under the kicker, section on top');
  assert.match(html, /role="group" aria-label="This game: Owls at Hawks\. 2 channels"/);
  assert.equal((html.match(/data-player-action="this-game-switch"/g) || []).length, 2, 'the low-confidence channel is not offered');
  assert.match(html, /Hawks Home<small>Ch 201 · Now playing · Home feed<\/small>/);
  assert.match(html, /Owls Away<small>Ch 202 · Away feed · Medium match<\/small>/);
  assert.equal((html.match(/aria-current="true"/g) || []).length, 1);
  assert.match(html, /aria-label="Owls Away, channel 202, Away feed, Medium match, switch"/);
  assert.match(html, /<img class="logo" src="https:\/\/img\.example\/h\.png"/);
  assert.ok(!/provider\.invalid|streamUrl|token|password/i.test(html), 'no stream URL or credential in the markup');
  assert.ok(!/tabindex/i.test(html), 'rows are plain buttons in the natural tab and D-pad order');
  assert.equal((html.match(/class="player-this-game-row/g) || []).length, 2);
});

test('glue: everything from the lineup and the feed is escaped', () => {
  const g = glue();
  lineup[1].name = '<img src=x onerror=alert(1)>"\'';
  try {
    g.open();
    assert.ok(!g.menu.html.includes('<img src=x'), 'name must be escaped');
    assert.match(g.menu.html, /&lt;img src=x onerror=alert\(1\)&gt;&quot;&#39;/);
  } finally { lineup[1].name = 'Owls Away'; }
});

test('glue: the entry is hidden without a match, with a single channel, or with sports off', () => {
  const shown = g => { g.open(); return g.menu.html.includes('This game'); };
  assert.equal(shown(glue({ current: 'alt' })), false, 'the current channel has no medium-or-better match');
  assert.equal(shown(glue({ current: 'solo' })), false, 'the current channel is not matched to any game');
  assert.equal(shown(glue({ sportsEnabled: false })), false);
  let g = glue(); g.state.sports = null;
  assert.equal(shown(g), false, 'no sports data yet');
  g = glue(); g.state.sports.events[0].channels = [feed('home')];
  assert.equal(shown(g), false, 'the game has only this channel');
  g = glue(); g.state.sports.events[0].channels[1].confidence = 'low';
  assert.equal(shown(g), false, 'the only other channel is a low-confidence guess');
  g = glue(); g.state.sports.events[0].live = false;
  assert.equal(shown(g), false, 'a finished game is not offered, as in the drawer and companion');
  g = glue(); g.state.currentChannel = null;
  assert.equal(g.run('playerThisGameInfo')(), null);
});

test('glue: hidden in sports-first mode, where the drawer already lists the feeds', () => {
  const g = glue({ sportsFirst: true });
  g.open();
  assert.ok(!g.menu.html.includes('This game'));
  assert.equal(g.loads.length, 0, 'and nothing is fetched for it');
  assert.ok(glue().run('playerThisGameInfo')(), 'visible outside sports-first mode');
});

test('glue: with two airings on one channel the one that has started wins, whatever the payload order', () => {
  const g = glue();
  const upcoming = g.game('next', { startUnix: nowUnix(g) + 120, home: { name: 'Bears' }, away: { name: 'Lions' } });
  const started = g.game('now', { startUnix: nowUnix(g) - 600, endUnix: nowUnix(g) + 3000 });
  g.state.sports.events = [upcoming, started];
  assert.equal(g.run('playerThisGameInfo')().event.id, 'now');
  g.state.sports.events = [started, upcoming];
  assert.equal(g.run('playerThisGameInfo')().event.id, 'now');
  started.endUnix = nowUnix(g) - 10;
  assert.equal(g.run('playerThisGameInfo')().event.id, 'next', 'a game past its end loses to the one about to start');
});

test('glue: another game on other channels does not displace this channel\'s game', () => {
  const g = glue();
  g.state.sports.events.unshift({ id: 'other', live: true, home: { name: 'Bears' }, away: { name: 'Lions' }, channels: [feed('solo'), feed('alt')] });
  const info = g.run('playerThisGameInfo')();
  assert.equal(info.event.id, 'g1');
  assert.deepEqual(Array.from(info.rows, r => r.id), ['home', 'away']);
});

test('glue: a channel the viewer profile filters out is excluded', () => {
  const g = glue({ profileFilter: channel => channel.id !== 'away' });
  g.state.sports.events[0].channels.push(feed('alt', { confidence: 'medium', score: 70 }));
  assert.deepEqual(infoRows(g), ['home', 'alt']);
  const none = glue({ profileFilter: channel => channel.id === 'home' });
  assert.equal(none.run('playerThisGameInfo')(), null, 'only the current channel is left, so the entry hides');
});

test('glue: hidden categories are skipped, except for the channel being watched', () => {
  lineup[1].categoryId = 'cat-away'; lineup[0].categoryId = 'cat-home';
  try {
    assert.equal(glue({ hidden: { 'cat-away': true } }).run('playerThisGameInfo')(), null, 'the only other channel is hidden');
    const g = glue({ hidden: { 'cat-away': true } });
    g.state.sports.events[0].channels.push(feed('alt', { confidence: 'medium', score: 70 }));
    assert.deepEqual(infoRows(g), ['home', 'alt']);
    assert.deepEqual(infoRows(glue({ hidden: { 'cat-home': true } })), ['home', 'away'], 'the current channel stays even in a hidden category');
  } finally { delete lineup[1].categoryId; delete lineup[0].categoryId; }
});

test('glue: medium confidence below the player score of 60 is shown', () => {
  const g = glue();
  g.state.sports.events[0].channels = [feed('home', { confidence: 'medium', score: 35 }), feed('away', { confidence: 'medium', score: 30 })];
  assert.deepEqual(infoRows(g), ['home', 'away']);
});

test('glue: tapping a channel uses the normal switch, replaces history and closes the menu', () => {
  const g = glue();
  assert.equal(g.run('handlePlayerThisGameAction')('this-game-switch', button('away')), true);
  assert.equal(g.played.length, 1);
  assert.equal(g.played[0][0], 'away');
  assert.deepEqual(JSON.parse(JSON.stringify(g.played[0][1])), { historyMode: 'replace' });
  assert.equal(g.state.moreMenuOpen, false);
  assert.equal(g.toasts.at(-1), '202 · Owls Away');
});

test('glue: tapping the current channel only closes the menu, and a vanished channel says so', () => {
  const g = glue();
  assert.equal(g.run('handlePlayerThisGameAction')('this-game-switch', button('home')), true);
  assert.equal(g.played.length, 0);
  assert.equal(g.state.moreMenuOpen, false);
  g.state.moreMenuOpen = true;
  assert.equal(g.run('handlePlayerThisGameAction')('this-game-switch', button('ghost')), true);
  assert.equal(g.played.length, 0);
  assert.equal(g.toasts.at(-1), 'That channel is no longer available.');
  assert.equal(g.run('handlePlayerThisGameAction')('sleep-timer', button('x')), false, 'other actions pass through');
});

test('placement: ready when the menu opens leads the menu; data that arrives later is appended at the end', () => {
  const ready = glue();
  ready.open();
  assert.ok(ready.menu.html.startsWith('<div class="player-more-kicker">This game</div>'));
  assert.equal(ready.menu.html.lastIndexOf('This game') < ready.menu.html.indexOf('Playback'), true);

  const late = glue();
  const payload = late.state.sports;
  late.state.sports = null; late.state.sportsLoadedAt = 0;
  late.open();
  assert.ok(!late.menu.html.includes('This game'));
  assert.ok(late.menu.html.startsWith('<div class="player-more-kicker">Playback</div>'));
  late.state.sports = payload; late.state.sportsLoadedAt = late.clock.t;
  late.run('playerThisGameRefreshMenu')();
  assert.ok(late.menu.html.startsWith('<div class="player-more-kicker">Playback</div>'), 'the menu does not shift');
  assert.ok(late.menu.html.indexOf('This game') > late.menu.html.indexOf('Open stream in new tab'), 'the section is after the last control');
  assert.match(late.menu.html, /<div class="player-more-separator"><\/div><div class="player-more-kicker">This game<\/div>/);
  late.close();
  late.open();
  assert.ok(late.menu.html.startsWith('<div class="player-more-kicker">This game</div>'), 'the next open has the data ready, so it leads');
});

test('refresh: no redraw while the menu is closed or when nothing changed', () => {
  const g = glue();
  const saved = g.state.sports;
  g.state.sports = null; g.state.sportsLoadedAt = 0;
  g.open();
  g.state.sports = saved; g.state.sportsLoadedAt = g.clock.t;
  g.close();
  const before = g.menu.renders;
  g.run('playerThisGameRefreshMenu')();
  assert.equal(g.menu.renders, before, 'closed menu is left alone');
  g.open();
  const opened = g.menu.renders;
  g.run('playerThisGameRefreshMenu')();
  assert.equal(g.menu.renders, opened, 'the open menu already shows the current list');
  g.state.view = 'home'; g.state.sports = null;
  g.run('playerThisGameRefreshMenu')();
  assert.equal(g.menu.renders, opened, 'and nothing happens off the player view');
});

test('refresh: focus stays on a recent-channel button and on a sleep option across the redraw', () => {
  for (const [match, label] of [
    [b => b.attrs['data-channel'] === 'solo', 'a recent-channel button'],
    [b => b.attrs['data-sleep-option'] === '30', 'a sleep option'],
    [b => b.attrs['data-player-action'] === 'copy-stream', 'the last control'],
  ]) {
    const g = glue({ recent: ['solo'] });
    const saved = g.state.sports;
    g.state.sports = null; g.state.sportsLoadedAt = 0;
    g.open();
    const focused = g.menu.buttons.find(match);
    assert.ok(focused, label);
    focused.focus();
    g.state.sports = saved; g.state.sportsLoadedAt = g.clock.t;
    g.run('playerThisGameRefreshMenu')();
    assert.match(g.menu.html, /This game/);
    assert.notEqual(g.document.activeElement, focused, 'the old node was replaced');
    assert.ok(g.menu.buttons.includes(g.document.activeElement), label + ': focus is on a new button');
    assert.deepEqual(g.document.activeElement.attrs, focused.attrs, label + ': same control');
  }
});

test('refresh: when the control is gone, focus falls back to the same position', () => {
  const g = glue();
  g.open();
  const index = g.menu.buttons.findIndex(b => b.attrs['data-this-game-channel'] === 'away');
  g.menu.buttons[index].focus();
  g.state.sports.events[0].channels = [feed('home'), feed('alt', { confidence: 'medium', score: 70 })];
  g.run('playerThisGameRefreshMenu')();
  assert.equal(g.menu.buttons.indexOf(g.document.activeElement), index);
  g.document.activeElement = null;
  const calls = g.menu.renders;
  g.state.sports.events[0].channels = [feed('home'), feed('away')];
  g.run('playerThisGameRefreshMenu')();
  assert.equal(g.menu.renders, calls + 1);
  assert.equal(g.document.activeElement, null, 'focus is not stolen when the menu did not have it');
});

test('fetch: a payload older than 60s is re-read quietly, and a fresh one is not', async () => {
  const fresh = glue();
  fresh.open();
  assert.deepEqual(fresh.loads, []);
  const stale = glue();
  stale.clock.t += 61000;
  stale.open();
  assert.deepEqual(stale.loads, [[true, true, true]], 'forced, prepared-only (never a provider refresh), quiet');
  const second = glue();
  second.state.sports = null; second.state.sportsLoadedAt = 0;
  second.open();
  assert.deepEqual(second.loads, [[true, true, true]]);
  const busy = glue(); busy.clock.t += 61000; busy.state.sportsLoading = true; busy.open();
  assert.equal(busy.loads.length, 0, 'one request at a time');
});

test('fetch: a channel the payload shows no game for is not refetched on a stale payload', () => {
  const g = glue({ current: 'solo' });
  g.clock.t += 61000;
  g.open();
  assert.equal(g.loads.length, 0);
  g.clock.t += 30 * 60000;
  g.open();
  assert.equal(g.loads.length, 1, 'rechecked once the payload is old enough');
});

test('fetch: the real loadSports hits the prepared endpoint without ?refresh and records when it loaded', async () => {
  const g = glue({ realLoad: true });
  g.clock.t += 61000;
  g.state.sportsLoadedAt = 0;
  g.state.sports = null;
  g.open();
  await g.flush();
  assert.deepEqual(g.network, ['/dispatcharr/api/sports']);
  assert.equal(g.state.sportsLoadedAt, g.clock.t);
  assert.match(g.menu.html, /This game/);
});

test('fetch: a failed quiet fetch shows no toast, leaves state.sports alone and retries after 1 minute, then 5', async () => {
  const g = glue({ realLoad: true, fail: true });
  const payload = g.state.sports;
  g.clock.t += 61000;
  g.open();
  await g.flush();
  assert.equal(g.network.length, 1);
  assert.deepEqual(g.appToasts, [], 'no "Could not refresh sports." toast');
  assert.equal(g.state.sports, payload, 'the payload is kept');
  assert.equal(g.state.sports.error, undefined, 'and no error is left on it');
  assert.equal(g.state.sportsLoading, false);
  g.clock.t += 59000;
  g.open();
  await g.flush();
  assert.equal(g.network.length, 1, 'still inside the 1 minute backoff');
  g.clock.t += 2000;
  g.open();
  await g.flush();
  assert.equal(g.network.length, 2, 'retried after 1 minute');
  g.clock.t += 299000;
  g.open();
  await g.flush();
  assert.equal(g.network.length, 2, 'the next wait is 5 minutes');
  g.clock.t += 2000;
  g.open();
  await g.flush();
  assert.equal(g.network.length, 3);
  assert.deepEqual(g.appToasts, []);
  // With nothing loaded at all, a failure must not leave an error stub behind either.
  const empty = glue({ realLoad: true, fail: true });
  empty.state.sports = null; empty.state.sportsLoadedAt = 0;
  empty.open();
  await empty.flush();
  assert.equal(empty.state.sports, null);
  assert.deepEqual(empty.appToasts, []);
});

test('fetch: a loud (non-quiet) failure still toasts, as before', async () => {
  const g = glue({ realLoad: true, fail: true });
  await g.run('loadSports')(true, true);
  assert.deepEqual(g.appToasts, ['Could not refresh sports.']);
});

test('wiring: the module is bundled before app.js and the menu, action and data hooks call it', () => {
  const assets = fs.readFileSync(new URL('../internal/plugin/ui_assets.go', import.meta.url), 'utf8');
  const parts = assets.slice(assets.indexOf('var playerAppScriptParts'), assets.indexOf('// playerScriptOrder'));
  assert.ok(parts.indexOf('"ui/player_basics.js"') < parts.indexOf('"ui/player_this_game.js"'));
  assert.ok(parts.indexOf('"ui/player_this_game.js"') < parts.indexOf('"ui/app.js"'));
  const player = ui('player.js');
  const menu = player.slice(player.indexOf('function renderPlayerMoreMenu()'));
  assert.match(menu, /playerThisGamePrepare\(\)/);
  assert.ok(menu.includes('thisGame.top + "<div class=\\"player-more-kicker\\">Playback</div>"'), 'the section leads the More menu when ready at open');
  assert.match(menu, /\+ thisGame\.end;/);
  assert.match(ui('app.js'), /handlePlayerThisGameAction\(action, button\)/);
  assert.match(ui('sports.js'), /playerThisGameRefreshMenu\(\)/);
  for (const name of ['app.js', 'player.js', 'sports.js', 'player_this_game.js']) {
    assert.ok(!/typeof (handlePlayerThisGameAction|playerThisGame\w*|focusPlayerOverlayOpener) === "function"/.test(ui(name)), name + ' has no needless function guards');
  }
  assert.ok(!/streamUrl|stream_url|\.url\b|token/i.test(source), 'the module never reads a stream URL or token');
});
