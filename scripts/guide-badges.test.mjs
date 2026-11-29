import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

const guideSource = fs.readFileSync(new URL('../internal/plugin/ui/guide.js', import.meta.url), 'utf8');
const prefsSource = fs.readFileSync(new URL('../internal/plugin/ui/prefs.js', import.meta.url), 'utf8');

const escapeHTML = value => String(value).replace(/[&<>"']/g, c => ({'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'}[c]));

// guide.js plus prefs.js in one context, the way the browser shares globals.
function context(extra = {}) {
  const ctx = vm.createContext({
    console, Math, Date, JSON, Object, Array, String, Number, Promise, setTimeout, clearTimeout,
    state: {view: 'guide', app: {preferences: null, channels: []}},
    items: value => Array.isArray(value) ? value : [],
    uniqueIDs: values => [...new Set((Array.isArray(values) ? values : []).map(v => String(v || '')).filter(Boolean))],
    escapeHTML,
    providerLiveMarker: 'ᴸᶦᵛᵉ',
    programIsGuidePlaceholder: program => program.title === 'Data not available',
    programEchoesChannel: () => false,
    guideUnavailableLabel: () => 'Unavailable',
    recordingSchedulingEnabled: () => false,
    channelMatchesQuery: () => true,
    timeLabel: value => 't' + value,
    epgCellStyle: () => '',
    icon: () => '',
    document: {hidden: false, addEventListener() {}},
    window: {addEventListener() {}},
    localStorage: {setItem() {}, getItem() { return null; }},
    ...extra
  });
  vm.runInContext(guideSource, ctx);
  vm.runInContext(prefsSource, ctx);
  ctx.saves = 0;
  ctx.savePrefs = () => { ctx.saves++; };
  ctx.state.app.preferences = vm.runInContext('defaultPrefs()', ctx);
  return ctx;
}

// vm-realm arrays are not host-realm arrays, so copy before strict comparison.
const plain = value => JSON.parse(JSON.stringify(value));
const keys = badges => Array.from(badges, badge => badge.key);
const allOn = {new: true, repeat: true, premiere: true, live: true};

test('each badge comes from its own programme field and never from the title', () => {
  const ctx = context();
  assert.deepEqual(keys(ctx.guideProgramBadges({isNew: true}, false, allOn)), ['new']);
  assert.deepEqual(keys(ctx.guideProgramBadges({isRepeat: true}, false, allOn)), ['repeat']);
  assert.deepEqual(keys(ctx.guideProgramBadges({isPremiere: true}, false, allOn)), ['premiere']);
  assert.deepEqual(keys(ctx.guideProgramBadges({isFlaggedLive: true}, false, allOn)), ['live']);
  assert.deepEqual(keys(ctx.guideProgramBadges({isNew: true, isRepeat: true, isPremiere: true, isFlaggedLive: true}, false, allOn)), ['live', 'premiere', 'new', 'repeat']);
  for (const title of ['New Episode', 'Repeat: Pilot', 'Season Premiere', 'LIVE: Match']) {
    assert.deepEqual(plain(ctx.guideProgramBadges({title}, false, allOn)), [], title);
  }
  assert.deepEqual(plain(ctx.guideProgramBadges({isNew: 'yes', isRepeat: 1}, false, allOn)), [], 'only a real boolean flag counts');
  assert.deepEqual(plain(ctx.guideProgramBadges({isNew: 1, isPremiere: 'true', isFlaggedLive: 1}, false, allOn)), [], 'truthy non-booleans are not flags');
  assert.deepEqual(plain(ctx.guideProgramBadges(null, false, allOn)), []);
});

test('an off toggle hides only its own badge and everything is on by default', () => {
  const ctx = context();
  const program = {isNew: true, isRepeat: true, isPremiere: true, isFlaggedLive: true};
  assert.deepEqual(keys(ctx.guideProgramBadges(program, false)), ['live', 'premiere', 'new', 'repeat']);
  assert.deepEqual(keys(ctx.guideProgramBadges(program, false, {})), ['live', 'premiere', 'new', 'repeat']);
  for (const off of ['new', 'repeat', 'premiere', 'live']) {
    const settings = {...allOn, [off]: false};
    const shown = keys(ctx.guideProgramBadges(program, true, settings));
    assert.equal(shown.includes(off), false, off + ' must be hidden');
    assert.equal(shown.length, 3, 'the other badges stay');
  }
  assert.deepEqual(plain(ctx.guideProgramBadges(program, true, {new: false, repeat: false, premiere: false, live: false})), []);
});

test('Live comes from the live flag and the provider marker only', () => {
  const ctx = context();
  assert.deepEqual(keys(ctx.guideProgramBadges({}, true, allOn)), ['live'], 'provider title marker passed by the cell');
  assert.deepEqual(keys(ctx.guideProgramBadges({}, false, allOn)), [], 'not on now and not flagged');
  assert.deepEqual(keys(ctx.guideProgramBadges({isFlaggedLive: true}, false, allOn)), ['live'], 'flagged live, later today');
  assert.deepEqual(keys(ctx.guideProgramBadges({liveMarker: true}, false, allOn)), ['live'], 'provider title marker');
  assert.deepEqual(plain(ctx.guideProgramBadges({isFlaggedLive: true}, true, {...allOn, live: false})), [], 'live toggle off');
});

test('category labels map onto the fixed palette', () => {
  const ctx = context();
  const kind = categories => ctx.guideCategoryKind({categories});
  assert.equal(kind(['Sports event', 'Basketball']), 'sports');
  assert.equal(kind(['Movie']), 'movies');
  assert.equal(kind(['Feature film']), 'movies');
  assert.equal(kind(['News']), 'news');
  assert.equal(kind(['Newsmagazine']), 'news');
  assert.equal(kind(["Children's"]), 'kids');
  assert.equal(kind(['Kids']), 'kids');
  assert.equal(kind(['Drama', 'Sitcom']), 'other');
  assert.equal(kind(['Sports non-event']), 'other', 'sports talk is not a sports event');
  assert.equal(kind(['Drama', 'Sports event']), 'sports', 'a known kind beats other');
  assert.equal(kind(['News', 'Movie']), 'movies');
  assert.equal(kind(['Kids', 'Sports']), 'sports');
  assert.equal(kind([]), '');
  assert.equal(kind(['', '  ']), '');
  assert.equal(ctx.guideCategoryKind({title: 'Evening News'}), '', 'titles never decide');
  assert.equal(ctx.guideCategoryKind(null), '');
});

function cells(ctx, programs, now) {
  ctx.guideWindow = () => ({start: now - 3600, end: now + 7200});
  ctx.programsFor = () => programs;
  ctx.programMatchesQuery = () => true;
  return ctx.renderEPGCells({id: 'channel-1', name: 'Channel'}, 0);
}
// The first cell in a window can be a gap, so read the programme button's label.
const label = markup => (markup.match(/data-guide-focus="program"[^>]*aria-label="([^"]*)"/) || [])[1];

test('guide cells show enabled badges, announce them, and escape every value', () => {
  const now = Math.floor(Date.now() / 1000);
  const ctx = context();
  const program = {id: 'p"1', title: 'Show <b>one</b>', startUnix: now - 600, endUnix: now + 1200, isNew: true, isRepeat: true, isPremiere: true, isFlaggedLive: true, categories: ['<img src=x onerror=alert(1)>']};
  let markup = cells(ctx, [program], now);
  assert.match(markup, /<span class="epg-live-marker" aria-hidden="true">Live<\/span>/);
  assert.match(markup, /<span class="epg-badge epg-badge-premiere" aria-hidden="true">Premiere<\/span>/);
  assert.match(markup, /<span class="epg-badge epg-badge-new" aria-hidden="true">New<\/span>/);
  assert.match(markup, /<span class="epg-badge epg-badge-repeat" aria-hidden="true">Repeat<\/span>/);
  assert.equal(label(markup), 't' + (now - 600) + ' Show &lt;b&gt;one&lt;/b&gt; (Live, Premiere, New, Repeat)');
  assert.equal(markup.includes('<b>'), false);
  assert.equal(markup.includes('<img'), false);
  assert.match(markup, /data-program-detail="p&quot;1"/);

  ctx.setGuideBadgeEnabled('new', false);
  ctx.setGuideBadgeEnabled('live', false);
  markup = cells(ctx, [program], now);
  assert.equal(markup.includes('epg-badge-new'), false);
  assert.equal(markup.includes('epg-live-marker'), false);
  assert.match(label(markup), / \(Premiere, Repeat\)$/);
  ctx.setGuideBadgeEnabled('new', true);
  assert.match(cells(ctx, [program], now), /epg-badge-new/);
});

test('Live shows for a flagged programme, not just because it is on now', () => {
  const now = Math.floor(Date.now() / 1000);
  const ctx = context();
  const onNow = {id: 'a', title: 'On Now', startUnix: now - 300, endUnix: now + 600};
  const later = {id: 'b', title: 'Later', startUnix: now + 900, endUnix: now + 1800};
  const flaggedLater = {id: 'c', title: 'Flagged Later', startUnix: now + 1800, endUnix: now + 2700, isFlaggedLive: true};
  assert.equal(cells(ctx, [onNow], now).includes('epg-live-marker'), false, 'the live tint already shows what is on now');
  assert.match(cells(ctx, [onNow], now), /class="epg-cell program live/);
  assert.equal(cells(ctx, [later], now).includes('epg-live-marker'), false);
  assert.match(cells(ctx, [flaggedLater], now), /epg-live-marker/);
  assert.match(label(cells(ctx, [later], now)), /Later$/);
});

test('provider live marker in a title keeps its single Live badge and announcement', () => {
  const now = Math.floor(Date.now() / 1000);
  const ctx = context();
  const program = {id: 'm', title: 'Evening Match ' + ctx.providerLiveMarker, startUnix: now + 900, endUnix: now + 1800};
  const markup = cells(ctx, [program], now);
  assert.equal((markup.match(/epg-live-marker/g) || []).length, 1);
  assert.match(label(markup), /Evening Match \(Live\)$/);
});

test('category colours are off by default, then add a class, a visible label and an announcement', () => {
  const now = Math.floor(Date.now() / 1000);
  const ctx = context();
  const program = {id: 'g', title: 'Game', startUnix: now + 900, endUnix: now + 1800, categories: ['Sports event']};
  let markup = cells(ctx, [program], now);
  assert.equal(markup.includes('has-cat'), false);
  assert.equal(markup.includes('epg-cat-label'), false);
  ctx.setGuideCategoryColors(true);
  markup = cells(ctx, [program], now);
  assert.match(markup, /epg-cell program has-cat cat-sports/);
  assert.match(markup, /<span class="epg-cat-label" aria-hidden="true">Sports<\/span>/);
  assert.match(label(markup), /Game \(Sports\)$/, 'colour is never the only signal');
  const uncategorised = cells(ctx, [{id: 'u', title: 'Plain', startUnix: now + 900, endUnix: now + 1800}], now);
  assert.equal(uncategorised.includes('has-cat'), false);
  const placeholder = cells(ctx, [{id: 'x', title: 'Data not available', startUnix: now + 900, endUnix: now + 1800, categories: ['News'], isNew: true}], now);
  assert.equal(placeholder.includes('has-cat') || placeholder.includes('epg-badge'), false, 'placeholders get neither');
});

test('badge and colour preferences default to on and off, store only deviations and sync per key', () => {
  const ctx = context();
  assert.deepEqual(plain(ctx.guideBadgeSettings()), allOn);
  assert.equal(ctx.guideCategoryColorsEnabled(), false);

  ctx.setGuideBadgeEnabled('repeat', false);
  assert.deepEqual(JSON.parse(JSON.stringify(ctx.state.app.preferences.guideBadges)), {repeat: false});
  assert.equal(ctx.guideBadgeEnabled('repeat'), false);
  assert.equal(ctx.guideBadgeEnabled('new'), true);
  ctx.setGuideBadgeEnabled('repeat', true);
  assert.deepEqual(JSON.parse(JSON.stringify(ctx.state.app.preferences.guideBadges)), {});
  ctx.setGuideBadgeEnabled('hd', false);
  assert.deepEqual(JSON.parse(JSON.stringify(ctx.state.app.preferences.guideBadges)), {}, 'unknown badge keys are ignored');
  ctx.setGuideCategoryColors(true);
  assert.equal(ctx.guideCategoryColorsEnabled(), true);
  assert.equal(ctx.saves, 3, 'each accepted change saves once; the unknown key does not');

  const normalized = vm.runInContext('normalizeGuideBadges({new: false, repeat: true, live: "no", hd: false})', ctx);
  assert.deepEqual(JSON.parse(JSON.stringify(normalized)), {new: false});
  const merged = vm.runInContext('mergePrefs({guideBadges: {premiere: false, junk: false}, guideCategoryColors: "yes"})', ctx);
  assert.deepEqual(JSON.parse(JSON.stringify(merged.guideBadges)), {premiere: false});
  assert.equal(merged.guideCategoryColors, false, 'only a real true enables colours');

  // Two tabs: one turns New off, the other turns Live off. Both survive.
  const diff = vm.runInContext('applyPrefsDiff({guideBadges: {new: false}}, {guideBadges: {}}, {guideBadges: {live: false}})', ctx);
  assert.deepEqual(JSON.parse(JSON.stringify(diff.guideBadges)), {new: false, live: false});
  const back = vm.runInContext('applyPrefsDiff({guideBadges: {new: false, live: false}}, {guideBadges: {new: false}}, {guideBadges: {}})', ctx);
  assert.deepEqual(JSON.parse(JSON.stringify(back.guideBadges)), {live: false}, 'turning a badge back on removes only its key');
});

test('the settings card offers one toggle per badge plus the colour option', () => {
  const appSource = fs.readFileSync(new URL('../internal/plugin/ui/app.js', import.meta.url), 'utf8');
  const start = appSource.indexOf('function guideDisplaySettingsHTML()');
  const end = appSource.indexOf('function renderProfileSettings()');
  assert.ok(start >= 0 && end > start);
  const ctx = context();
  vm.runInContext(appSource.slice(start, end), ctx);
  let html = vm.runInContext('guideDisplaySettingsHTML()', ctx);
  for (const key of ['live', 'premiere', 'new', 'repeat']) {
    assert.match(html, new RegExp('data-guide-badge="' + key + '" checked'));
  }
  assert.match(html, /data-guide-category-colors>/, 'colours start unchecked');
  ctx.setGuideBadgeEnabled('new', false);
  ctx.setGuideCategoryColors(true);
  html = vm.runInContext('guideDisplaySettingsHTML()', ctx);
  assert.match(html, /data-guide-badge="new">/);
  assert.match(html, /data-guide-category-colors checked>/);
  assert.match(appSource, /hasAttribute\("data-guide-badge"\)[\s\S]*setGuideBadgeEnabled/);
  assert.match(appSource, /hasAttribute\("data-guide-category-colors"\)[\s\S]*setGuideCategoryColors/);
});
