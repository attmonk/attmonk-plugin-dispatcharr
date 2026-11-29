import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

const source = fs.readFileSync(new URL('../internal/plugin/ui/sports_companion.js', import.meta.url), 'utf8');

// A fresh page context with the few globals the companion reads.
function page(overrides = {}) {
  const values = {sportsStatsDelaySeconds: 0, sportsChannelDelays: {}};
  let saves = 0;
  const context = vm.createContext({
    document: {addEventListener() {}},
    state: {currentChannel: {id: 'ch1'}},
    prefs: () => values,
    savePrefs: () => saves++,
    escapeHTML: text => String(text).replace(/[&<>"']/g, c => ({'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'}[c])),
    sportsTeamName: team => team.name,
    sportsEventStateID: event => event?.id || '',
    items: list => list || [],
    Date, setTimeout, clearTimeout, setInterval, clearInterval,
    ...overrides,
  });
  vm.runInContext(source, context);
  const run = code => vm.runInContext(code, context);
  return {context, values, run, saves: () => saves};
}
const p = page();
const parse = (text, hint) => p.run(`sportsClockParse(${JSON.stringify(text)}, ${!!hint})`);
function buffer(rows, game = 'g') {
  const h = page();
  h.context.rows = rows.map(([period, clock, at]) => ({period, clock, at}));
  h.run(`globalThis.b = new SportsCompanionBuffer(); rows.forEach(r => b.push(${JSON.stringify(game)}, {period: r.period, clock: r.clock}, r.at));`);
  return h.run('b');
}
const delay = (b, period, clock, now) => b.calibrate(period, clock, now);

test('clock parsing: minutes and seconds, tenths, and bare seconds', () => {
  assert.deepEqual({...parse('12:34')}, {seconds: 754, coarse: false});
  assert.equal(parse(' 8:42 ').seconds, 522);
  assert.equal(parse('0:25.5').seconds, 25.5);
  assert.equal(parse('20.5').seconds, 20.5, 'a bare number is seconds on a seconds clock');
  assert.equal(parse('120:05').seconds, 7205);
});

test('clock parsing: soccer minutes and stoppage time', () => {
  assert.deepEqual({...parse("67'")}, {seconds: 4020, coarse: true});
  assert.equal(parse('67', true).seconds, 4020, 'a bare number is minutes when the feed counts minutes');
  assert.equal(parse('45+2').seconds, 47 * 60);
  assert.equal(parse("45'+2'").seconds, 47 * 60, 'the feed spelling matches the typed one');
  assert.equal(parse('90 + 3').seconds, 93 * 60);
  assert.equal(parse('45+2').coarse, true);
});

test('clock parsing rejects impossible and hostile input', () => {
  for (const bad of ['', '   ', 'abc', '12:75', '8:60', '99:99', '1:2:3', '45+', '+2', '45+0', '200+1', '<script>', '8:42<img>', "67.5'", '-1:00', '12:34:56', '9'.repeat(20)])
    assert.equal(parse(bad), null, JSON.stringify(bad));
  assert.equal(parse('61', false), null, 'sixty-one seconds is not a seconds clock');
});

test('count-down clock: delay is time since the observation before the typed clock', () => {
  const b = buffer([[2, '9:00', 1000], [2, '8:40', 31000], [2, '8:10', 61000], [2, '7:40', 91000]]);
  assert.equal(delay(b, 2, '8:30', 121000).delay, 90);
  assert.equal(delay(b, 2, '8:10', 121000).delay, 90, 'the reading itself is bounded by the one before');
  assert.equal(delay(b, 2, '8:50', 121000).delay, 120);
});

test('count-up clock: soccer minute feed and stoppage time', () => {
  const b = buffer([[1, "44'", 1000], [1, "45'+1'", 31000], [1, "45'+3'", 61000]]);
  // 45+2 is not an observed value; it sits between 45+1 and 45+3.
  assert.equal(delay(b, 1, '45+2', 121000).delay, 90);
  assert.equal(delay(b, 1, "45'+2'", 121000).delay, 90);
  assert.equal(delay(b, 1, '45:30', 121000).delay, 120, 'typed seconds round down to the feed minute');
  assert.equal(delay(b, 1, '46', 121000).delay, 120, 'a bare number is minutes on a minute feed; 46 first appeared after the 44 poll');
});

test('count-up clock with seconds', () => {
  const b = buffer([[1, '20:10', 1000], [1, '20:40', 31000], [1, '21:10', 61000]]);
  assert.equal(delay(b, 1, '20:25', 91000).delay, 90);
});

test('a clock across a period boundary is matched', () => {
  // Q1 was last read at 0:20, then Q2 at 11:50 on the next poll.
  const b = buffer([[1, '0:50', 1000], [1, '0:20', 31000], [2, '11:50', 61000], [2, '11:20', 91000]]);
  assert.equal(delay(b, 1, '0:05', 121000).delay, 90, 'end of Q1 happened between the polls');
  assert.equal(delay(b, 2, '12:00', 121000).delay, 90, 'start of Q2 happened between the polls');
  assert.equal(delay(b, 2, '11:35', 121000).delay, 60, 'inside Q2 still uses its own readings');
  assert.equal(delay(b, 1, '0:30', 121000).delay, 120, 'inside Q1 still uses its own readings');
});

test('a soccer half boundary is matched', () => {
  const b = buffer([[1, "45'+2'", 1000], [1, "45'+4'", 31000], [2, "45'", 61000], [2, "46'", 91000]]);
  assert.equal(delay(b, 1, '45+5', 121000).delay, 90);
  assert.equal(delay(b, 2, '45', 121000).delay, 90);
});

test('a typo near a count-up half boundary is refused, not turned into a delay', () => {
  const b = buffer([[1, "45'+2'", 1000], [1, "45'+4'", 31000], [2, "45'", 61000], [2, "46'", 91000]]);
  for (const [period, clock] of [[1, '60'], [1, '45+30'], [2, '10']]) {
    assert.ok(delay(b, period, clock, 121000).error, period + ' ' + clock + ' is not near the boundary');
  }
});

test('a minute-only feed rounds the typed clock down, so a goal in that minute stays hidden', () => {
  const b = buffer([[1, "44'", 1000], [1, "45'", 31000], [1, "46'", 61000]]);
  assert.equal(delay(b, 1, '45:30', 121000).delay, 120, 'compared as 45, first seen after the 44 poll');
});

test('two polls far apart are not used to place a clock', () => {
  const b = buffer([[1, '10:00', 1000], [1, '7:00', 181000]]);
  const result = delay(b, 1, '8:30', 211000);
  assert.ok(result.error && /not in the recent feed yet/.test(result.error), result.error || 'no error');
});

test('a period missed between polls is not matched', () => {
  const b = buffer([[1, '0:20', 1000], [3, '11:50', 31000]]);
  assert.ok(delay(b, 2, '6:00', 61000).error);
});

test('a clock ahead of live is rejected with a clear message and no delay', () => {
  const b = buffer([[2, '9:00', 1000], [2, '8:40', 31000], [2, '8:10', 61000]]);
  const sameBreak = delay(b, 2, '6:00', 91000);
  assert.match(sameBreak.error, /ahead of the live game/);
  assert.equal(sameBreak.field, 'clock');
  assert.equal(sameBreak.delay, undefined);
  const later = delay(b, 3, '11:00', 91000);
  assert.match(later.error, /period is ahead/);
  assert.equal(later.field, 'period');
  const soccer = buffer([[1, "30'", 1000], [1, "31'", 31000]]);
  assert.match(delay(soccer, 1, '80', 61000).error, /ahead of the live game/);
});

test('a stream a moment past the last poll counts as live, not ahead', () => {
  const b = buffer([[2, '9:00', 1000], [2, '8:40', 31000], [2, '8:10', 61000]]);
  // 8:00 is 10s past the last reading, which was 30s ago.
  assert.equal(delay(b, 2, '8:00', 91000).delay, 30);
  // Typed 100s past the last reading, only 30s after it: beyond the slack.
  assert.match(delay(b, 2, '6:30', 91000).error, /ahead/);
});

test('impossible clocks and periods are rejected', () => {
  const b = buffer([[2, '9:00', 1000], [2, '8:40', 31000]]);
  assert.match(delay(b, 2, '8:75', 61000).error, /Enter the clock/);
  assert.equal(delay(b, 2, 'nope', 61000).field, 'clock');
  assert.match(delay(b, 0, '8:50', 61000).error, /Enter the period/);
  assert.match(delay(b, 21, '8:50', 61000).error, /Enter the period/);
  assert.equal(delay(b, '', '8:50', 61000).field, 'period');
  assert.match(delay(b, 2, '40:00', 61000).error, /longer than a period/);
  const up = buffer([[1, "30'", 1000], [1, "31'", 31000]]);
  assert.match(delay(up, 1, '200', 61000).error, /Enter the clock/);
});

test('the delay is clamped to the companion minimum and maximum', () => {
  const run = code => p.run(code);
  assert.equal(run('sportsCompanionClampDelay(-40)'), 0);
  assert.equal(run('sportsCompanionClampDelay(0)'), 0);
  assert.equal(run('sportsCompanionClampDelay(299.6)'), 300);
  assert.equal(run('sportsCompanionClampDelay(900)'), 300);
  assert.equal(run('sportsCompanionClampDelay(NaN)'), 0);
  const b = buffer([[2, '9:00', 1000], [2, '8:40', 31000], [2, '8:10', 61000]]);
  // A reading received "in the future" cannot make the delay negative.
  assert.equal(delay(b, 2, '8:30', 20000).delay, 0);
  // Exactly the maximum is accepted (8:30 was first read after the poll at 31s).
  assert.equal(delay(b, 2, '8:30', 331000).delay, 300);
  assert.equal(delay(b, 2, '8:30', 331001).delay, undefined, 'one second over is refused');
});

test('a stream further behind than the longest delay is refused rather than clamped into spoilers', () => {
  const b = buffer([[2, '9:00', 1000], [2, '8:40', 31000], [2, '8:10', 61000]]);
  const far = delay(b, 2, '8:30', 400000);
  assert.equal(far.delay, undefined);
  assert.match(far.error, /more than 5 minutes behind/);
});

test('a clock older than the recorded history, or a stopped clock, is explained', () => {
  const b = buffer([[2, '9:00', 1000], [2, '8:40', 31000]]);
  assert.match(delay(b, 2, '9:30', 61000).error, /older than the app has recorded/);
  assert.match(delay(b, 1, '5:00', 61000).error, /older than the app has recorded/);
  const stopped = buffer([[2, '8:40', 1000], [2, '8:40', 31000]]);
  assert.match(delay(stopped, 2, '8:40', 61000).error, /not in the recent feed yet/);
});

test('a game with no clock cannot be calibrated and says so', () => {
  const none = buffer([[1, '', 1000], [1, undefined, 31000]]);
  assert.match(delay(none, 1, '8:42', 61000).error, /no running clock/);
});

test('a feed without periods does not ask for one', () => {
  const b = buffer([[0, '9:00', 1000], [0, '8:40', 31000]]);
  assert.equal(b.clockStyle().periods, false);
  assert.equal(delay(b, '', '8:50', 61000).delay, 60);
});

test('a no-clock sport hides calibration and a clock sport offers it', () => {
  const baseball = {id: 'g', sportName: 'Baseball', leagueId: 'mlb', leagueName: 'MLB', home: {name: 'Mets'}, away: {name: 'Braves'}};
  const soccer = {id: 'g', sportName: 'Soccer', leagueId: 'premier-league', leagueName: 'Premier League', home: {name: 'Spurs'}, away: {name: 'Arsenal'}};
  const nba = {id: 'g', sportName: 'Basketball', leagueId: 'nba', leagueName: 'NBA', home: {name: 'Knicks'}, away: {name: 'Celtics'}};
  const h = page();
  h.context.baseball = baseball; h.context.soccer = soccer; h.context.nba = nba;
  // ESPN reports a constant 0:00 for baseball.
  h.run('globalThis.mlb = new SportsCompanionBuffer(); mlb.push("g", {period: 5, clock: "0:00"}, 1000);');
  h.run('globalThis.hoops = new SportsCompanionBuffer(); hoops.push("g", {period: 2, clock: "8:40"}, 1000);');
  h.run('globalThis.empty = new SportsCompanionBuffer();');
  assert.equal(h.run('sportsClockCalibrationOffered(baseball, mlb)'), false);
  assert.equal(h.run('sportsClockCalibrationOffered(nba, hoops)'), true);
  assert.equal(h.run('sportsClockCalibrationOffered(soccer, hoops)'), true);
  assert.equal(h.run('sportsClockCalibrationOffered(nba, empty)'), false, 'no clock reading yet');
  assert.equal(h.run('sportsClockCalibrationOffered(null, hoops)'), false);
  assert.equal(h.run('sportsClockSportHasNoClock({sportName: "Softball"})'), true);
  assert.equal(h.run('sportsClockSportHasNoClock({leagueName: "Major League Baseball", leagueId: "mlb"})'), true);

  // The rendered toolbar: baseball gets a manual-delay note and no button.
  const markup = (event, buf) => { h.context.event = event; h.context.buf = buf; h.run('sportsCompanion.buffer = buf'); return h.run('sportsCompanionMarkup(event, null)'); };
  const base = markup(baseball, h.context.mlb);
  assert.doesNotMatch(base, /data-companion-clock/);
  assert.match(base, /no game clock/);
  assert.match(base, /data-companion-delay[^>]*aria-describedby="companion-clock-note"/);
  assert.match(base, /<option value="300">/, 'the manual delay control stays');
  const hoops = markup(nba, h.context.hoops);
  assert.match(hoops, /data-companion-clock/);
  assert.doesNotMatch(hoops, /no game clock/);
});

test('calibration saves the per-channel delay and leaves everything else alone', () => {
  const h = page({sportsCompanionViewer: undefined});
  h.values.sportsStatsDelaySeconds = 30;
  h.values.sportsChannelDelays = {other: 90};
  h.context.game = {id: 'g'};
  h.run('sportsCompanion.event = game; sportsCompanion.buffer.push("g", {period: 2, clock: "9:00"}, 1000); sportsCompanion.buffer.push("g", {period: 2, clock: "8:40"}, 31000); sportsCompanion.buffer.push("g", {period: 2, clock: "8:10"}, 61000);');
  const result = h.run('sportsCompanionCalibrate("ch1", "g", "", 2, "8:30", 121000)');
  assert.equal(result.delay, 90);
  assert.equal(h.values.sportsChannelDelays.ch1, 90);
  assert.equal(h.values.sportsChannelDelays.other, 90);
  assert.equal(h.values.sportsStatsDelaySeconds, 30, 'the profile default must stay unchanged');
  assert.equal(h.run('sportsCompanionDelay()'), 90, 'the existing delay lookup reads the calibrated value');
  assert.equal(h.saves(), 1);
  assert.equal(h.run('sportsCompanion.syncNote'), 'Delay set to 90s from your clock.');
});

test('a failed calibration changes and saves nothing', () => {
  const h = page();
  h.values.sportsChannelDelays = {ch1: 45};
  h.context.game = {id: 'g'};
  h.run('sportsCompanion.event = game; sportsCompanion.buffer.push("g", {period: 2, clock: "9:00"}, 1000); sportsCompanion.buffer.push("g", {period: 2, clock: "8:40"}, 31000);');
  const calibrate = (channel, game, period, clock) => h.run(`sportsCompanionCalibrate(${JSON.stringify(channel)}, ${JSON.stringify(game)}, "", ${period}, ${JSON.stringify(clock)}, 61000)`);
  assert.match(calibrate('ch1', 'g', 2, '1:00').error, /ahead of the live game/);
  assert.match(calibrate('ch1', 'g', 2, '99:99').error, /Enter the clock/);
  assert.match(calibrate('ch2', 'g', 2, '8:50').error, /game or profile changed/);
  assert.match(calibrate('ch1', 'other-game', 2, '8:50').error, /game or profile changed/);
  assert.equal(h.values.sportsChannelDelays.ch1, 45);
  assert.equal(h.saves(), 0);
  assert.equal(h.run('sportsCompanion.syncNote'), '');
});

test('prototype-polluting channel ids are never used as delay keys', () => {
  const h = page({state: {currentChannel: {id: '__proto__'}}});
  h.context.game = {id: 'g'};
  h.run('sportsCompanion.event = game; sportsCompanion.buffer.push("g", {period: 2, clock: "9:00"}, 1000); sportsCompanion.buffer.push("g", {period: 2, clock: "8:40"}, 31000);');
  const result = h.run('sportsCompanionCalibrate("__proto__", "g", "", 2, "8:50", 61000)');
  assert.ok(result.error);
  assert.equal(h.saves(), 0);
  assert.equal(Object.prototype.polluted, undefined);
});

test('every dynamic string in the toolbar is escaped', () => {
  const h = page();
  h.context.game = {id: 'g', sportName: 'Basketball', home: {name: 'H'}, away: {name: 'A'}};
  h.run('sportsCompanion.event = game; sportsCompanion.buffer.push("g", {period: 2, clock: "8:40"}, 1000); sportsCompanion.syncNote = "<img src=x onerror=alert(1)>";');
  const html = h.run('sportsCompanionMarkup(game, null)');
  assert.doesNotMatch(html, /<img/);
  assert.match(html, /&lt;img src=x onerror=alert\(1\)&gt;/);
});

// A fake DOM, just enough to drive the dialog's keyboard, error and focus rules.
function openDialog({periods = true, coarse = false, sport = 'Soccer'} = {}) {
  const made = {};
  const make = tag => ({
    tag, attrs: {}, listeners: {}, cache: {}, textContent: '', value: '', focused: false, validity: {valid: true},
    setAttribute(k, v) { this.attrs[k] = String(v); },
    addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); },
    focus() { this.focused = true; },
    remove() { delete made[this.id]; },
    close() { this.closed = true; (this.listeners.close || []).forEach(fn => fn()); },
    showModal() { this.open = true; },
    querySelector(sel) { return this.cache[sel] ||= make(sel); },
    querySelectorAll() { return []; },
    set innerHTML(v) { this.html = v; }, get innerHTML() { return this.html; },
  });
  const doc = {addEventListener() {}, createElement: make, body: {appendChild(el) { made[el.id] = el; }}};
  let drawer = 0, rendered = 0;
  const h = page({document: doc, byId: id => made[id] || null, renderPlayerSportsDrawer() { drawer++; }, countRender() { rendered++; }, performance: {now: () => 121000}});
  h.run('renderSportsCompanion = () => countRender();');
  h.context.game = {id: 'g', sportName: sport, home: {name: 'H'}, away: {name: 'A'}};
  const rows = coarse
    ? [[1, "30'", 1000], [1, "31'", 31000], [1, "32'", 61000]]
    : [[2, '9:00', 1000], [2, '8:40', 31000], [2, '8:10', 61000]];
  h.run('sportsCompanion.event = game;');
  for (const [period, clock, at] of rows)
    h.run(`sportsCompanion.buffer.push("g", {period: ${periods ? period : 0}, clock: ${JSON.stringify(clock)}}, ${at});`);
  h.run('openSportsClockCalibration()');
  const dialog = made['sports-clock-dialog'];
  return {h, made, dialog, form: dialog?.cache.form, error: dialog?.cache['#sports-clock-error'], renders: () => [drawer, rendered]};
}
const submit = (form, period, clock) => {
  form.elements = {clock: {value: clock, attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }}};
  if (period !== null) form.elements.period = {value: period, attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }};
  form.listeners.submit[0]({preventDefault() {}});
};

test('the dialog labels its inputs, wires errors to them, and opens as a modal', () => {
  const {dialog} = openDialog();
  const html = dialog.html;
  assert.match(html, /<label for="sports-clock-period">Period, quarter or half<\/label><input id="sports-clock-period"/);
  assert.match(html, /<label for="sports-clock-time">Game clock<\/label><input id="sports-clock-time"/);
  assert.match(html, /id="sports-clock-error" role="status" tabindex="-1"/);
  assert.equal((html.match(/aria-describedby="sports-clock-help sports-clock-error"/g) || []).length, 2);
  assert.equal((html.match(/autofocus/g) || []).length, 1, 'exactly one input takes initial focus');
  assert.match(html, /placeholder="8:42"/);
  assert.match(html, /<button type="button" data-clock-cancel>Cancel<\/button><button type="submit">Sync clock<\/button>/);
  assert.equal(dialog.attrs['aria-labelledby'], 'sports-clock-title');
  assert.equal(dialog.open, true, 'native modal dialog: Escape, focus trap and D-pad focus order come with it');
});

test('the period field is omitted without periods, and soccer shows its own example', () => {
  const none = openDialog({periods: false}).dialog.html;
  assert.doesNotMatch(none, /sports-clock-period/);
  assert.match(none, /name="clock"[^>]*autofocus/, 'the clock takes focus when it is the only field');
  assert.match(openDialog({coarse: true}).dialog.html, /placeholder="67 or 45\+2"/);
});

test('an error is announced, focused and marked on the field, and nothing is saved', () => {
  const {h, dialog, form, error} = openDialog();
  submit(form, '2', '1:00');
  assert.match(error.textContent, /ahead of the live game/);
  assert.equal(error.focused, true);
  assert.equal(form.elements.clock.attrs['aria-invalid'], 'true');
  assert.equal(dialog.closed, undefined, 'the dialog stays open so the viewer can correct it');
  assert.equal(h.saves(), 0);
  assert.equal(h.values.sportsChannelDelays.ch1, undefined);
  submit(form, '', '8:30');
  assert.match(error.textContent, /Enter the period/);
  assert.equal(form.elements.period.attrs['aria-invalid'], 'true');
});

test('a good clock saves the delay, closes the dialog and announces the result', () => {
  const {h, made, dialog, form, renders} = openDialog();
  submit(form, '2', '8:30');
  assert.equal(h.values.sportsChannelDelays.ch1, 90);
  assert.equal(dialog.closed, true);
  assert.equal(made['sports-clock-dialog'], undefined, 'the dialog removes itself');
  const live = made['sports-clock-live'];
  assert.equal(live.attrs.role, 'status');
  assert.equal(live.attrs['aria-live'], 'polite');
  assert.deepEqual(renders(), [1, 1]);
});

test('a soccer clock with stoppage time works through the form', () => {
  const h = openDialog({coarse: true});
  submit(h.form, '1', '31+1');
  assert.equal(h.h.values.sportsChannelDelays.ch1, 90, '32 minutes was first read after the poll at 31s');
});

test('the dialog does not open for a sport without a clock', () => {
  assert.equal(openDialog({sport: 'Baseball'}).dialog, undefined);
});
