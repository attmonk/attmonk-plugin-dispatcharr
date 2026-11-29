import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

const read = name => fs.readFileSync(new URL('../internal/plugin/ui/' + name, import.meta.url), 'utf8');
const coreSource = read('core.js');

const hexKey = 'a'.repeat(32) + '0123456789abcdef0123456789abcdef';
const urlSafeKey = 'Qk3_-vZ9.xT~pLm2aBcDeFgHiJkLmNoPq';

// A tiny DOM: elements keyed by id / field name, enough for the helpers that
// touch the open dialog.
function fakeDocument() {
  const inputs = {};
  const byID = {};
  const buttons = [];
  const countdowns = [];
  return {
    inputs, byID, buttons, countdowns,
    getElementById: id => byID[id] || null,
    querySelector(selector) {
      const field = selector.match(/data-admin-connection-field="(\w+)"/);
      if (field) return inputs[field[1]] || null;
      if (selector.includes('[aria-invalid="true"]')) return Object.values(inputs).find(input => input.attrs['aria-invalid'] === 'true') || null;
      return null;
    },
    querySelectorAll(selector) {
      if (selector.includes('data-admin-countdown')) return countdowns;
      if (selector.includes('test')) return buttons;
      return [];
    }
  };
}
function fakeInput() {
  const input = { value: '', attrs: {}, focusCount: 0 };
  input.removeAttribute = name => { delete input.attrs[name]; };
  input.focus = () => { input.focusCount += 1; };
  return input;
}

function makeContext() {
  const document = fakeDocument();
  const state = {
    adminConnection: null, adminConnectionEditorOpen: true, adminConnectionEditorStep: 'lineup',
    adminConnectionStatus: 'idle', adminConnectionMessage: '', adminConnectionFieldErrors: null,
    adminConnectionRetryUntil: 0, adminConnectionRateLimited: false, adminQRMessage: ''
  };
  const calls = { post: [], topbar: 0 };
  const ctx = vm.createContext({
    console, Date, Math, JSON, Object, Array, String, Number, Promise, isFinite, setInterval, clearInterval,
    state, document, calls,
    items: value => Array.isArray(value) ? value : [],
    uniqueIDs: values => [...new Set(values)],
    lower: value => String(value || '').toLowerCase(),
    escapeHTML: value => String(value ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;'),
    icon: () => '<svg></svg>',
    byId: id => document.byID[id] || null,
    adminErrorDetail: error => 'generic:' + (error && error.message),
    renderAdminTopbarActions() { calls.topbar += 1; },
    renderAdminPage() {},
    postJSON: async (url, body) => { calls.post.push([url, body]); return { ok: true }; }
  });
  vm.runInContext(read('admin_connection.js'), ctx);
  vm.runInContext(read('admin.js'), ctx);
  // admin.js declares the real renderers; replace them so no DOM is needed.
  ctx.renderAdminPage = () => {};
  ctx.renderAdminTopbarActions = () => { calls.topbar += 1; };
  return ctx;
}

function fakeClock(ctx) {
  const clock = { time: 1_000_000, callback: null, cleared: 0 };
  const real = vm.runInContext('adminClock', ctx);
  real.now = () => clock.time;
  real.setInterval = callback => { clock.callback = callback; return 7; };
  real.clearInterval = () => { clock.cleared += 1; clock.callback = null; };
  clock.advance = seconds => { clock.time += seconds * 1000; if (clock.callback) clock.callback(); };
  return clock;
}

// ---- QR ----------------------------------------------------------------------
test('QR text is accepted only when it looks like a bare API key', () => {
  const ctx = makeContext();
  assert.equal(ctx.adminAPIKeyFromQRText(hexKey), hexKey);
  assert.equal(ctx.adminAPIKeyFromQRText(urlSafeKey), urlSafeKey);
  assert.equal(ctx.adminAPIKeyFromQRText('  ' + hexKey + '\n'), hexKey, 'surrounding whitespace is trimmed');
  for (const bad of ['', null, undefined, 'short', 'a'.repeat(15), 'a'.repeat(201),
    'https://dispatcharr.example.com/?key=' + hexKey, 'WIFI:T:WPA;S:net;P:password123456;;',
    '{"apiKey":"' + hexKey + '"}', hexKey + ' ' + hexKey, 'key with spaces in the middle 1234', hexKey + '\n' + hexKey]) {
    assert.equal(ctx.adminAPIKeyFromQRText(bad), '', 'must reject ' + JSON.stringify(bad));
  }
});

function image(type = 'image/png', size = 1000) { return { type, size }; }
function detectorScope(detect, options = {}) {
  const seen = { constructed: 0, detectInputs: [], closed: 0, formats: null };
  const scope = {
    BarcodeDetector: function(config) {
      if (options.constructorThrows) throw new TypeError('unsupported format');
      seen.constructed += 1; seen.formats = config.formats;
      this.detect = async input => { seen.detectInputs.push(input); return detect(input); };
    },
    createImageBitmap: async blob => ({ blob, close() { seen.closed += 1; } })
  };
  return { scope, seen };
}

test('without BarcodeDetector the QR import says so and decodes nothing', async () => {
  const ctx = makeContext();
  for (const scope of [{}, { BarcodeDetector: function() {} }, { createImageBitmap() {} }]) {
    assert.equal(ctx.adminQRSupported(scope), false);
    assert.deepEqual({ ...await ctx.adminReadAPIKeyFromImage(image(), scope) }, { status: 'unsupported' });
  }
  assert.equal(ctx.adminQRMessage('unsupported'), "QR scanning isn't supported in this browser; paste the key instead.");
  // The form shows the same sentence instead of a file button.
  const html = ctx.renderAdminQRImport({ sourceMode: 'api_key' });
  assert.ok(html.includes("QR scanning isn't supported in this browser; paste the key instead."));
  assert.ok(!html.includes('type="file"'));
  assert.equal(ctx.renderAdminQRImport({ sourceMode: 'direct_login' }), '', 'only the API key mode offers QR import');
});

test('QR decoding reports each failure and fills only a valid key', async () => {
  const ctx = makeContext();
  const { scope, seen } = detectorScope(() => [{ rawValue: 'not a key' }, { rawValue: hexKey }]);
  const ok = await ctx.adminReadAPIKeyFromImage(image(), scope);
  assert.equal(ok.status, 'ok');
  assert.equal(ok.key, hexKey, 'skips a non-key code and takes the next one');
  assert.deepEqual([...seen.formats], ['qr_code']);
  assert.equal(seen.closed, 1, 'the decoded bitmap is released');

  assert.equal((await ctx.adminReadAPIKeyFromImage(image(), detectorScope(() => []).scope)).status, 'no-qr');
  const notKey = await ctx.adminReadAPIKeyFromImage(image(), detectorScope(() => [{ rawValue: 'https://example.com/page' }]).scope);
  assert.equal(notKey.status, 'not-key');
  assert.equal(notKey.key, undefined);
  assert.equal(ctx.adminQRMessage('not-key'), "That QR code doesn't contain an API key.");
  assert.equal((await ctx.adminReadAPIKeyFromImage(image('text/plain'), detectorScope(() => []).scope)).status, 'not-image');
  assert.equal((await ctx.adminReadAPIKeyFromImage(null, detectorScope(() => []).scope)).status, 'not-image');
  assert.equal((await ctx.adminReadAPIKeyFromImage(image('image/png', 9 * 1024 * 1024), detectorScope(() => []).scope)).status, 'too-large');
  assert.equal((await ctx.adminReadAPIKeyFromImage(image(), detectorScope(() => { throw new Error('decode failed'); }).scope)).status, 'error');
  assert.equal((await ctx.adminReadAPIKeyFromImage(image(), detectorScope(() => [], { constructorThrows: true }).scope)).status, 'unsupported');
});

test('the decoded image goes only to the local detector', async () => {
  const ctx = makeContext();
  let fetched = 0;
  const { scope, seen } = detectorScope(() => [{ rawValue: hexKey }]);
  scope.fetch = () => { fetched += 1; };
  scope.XMLHttpRequest = function() { fetched += 1; };
  const blob = image();
  await ctx.adminReadAPIKeyFromImage(blob, scope);
  assert.equal(fetched, 0);
  assert.equal(seen.detectInputs.length, 1);
  assert.equal(seen.detectInputs[0].blob, blob);
});

test('a pasted image is found in the clipboard and a text paste is left alone', () => {
  const ctx = makeContext();
  const file = image('image/png');
  assert.equal(ctx.adminImageFromClipboard({ files: [file], items: [] }), file);
  assert.equal(ctx.adminImageFromClipboard({ files: [], items: [{ kind: 'file', type: 'image/jpeg', getAsFile: () => file }] }), file);
  assert.equal(ctx.adminImageFromClipboard({ files: [], items: [{ kind: 'string', type: 'text/plain' }] }), null);
  assert.equal(ctx.adminImageFromClipboard({ files: [image('application/pdf')], items: [] }), null);
  assert.equal(ctx.adminImageFromClipboard(null), null);
});

test('importing a key fills the form state and never shows the key', async () => {
  const ctx = makeContext();
  const input = fakeInput();
  ctx.document.inputs.apiKey = input;
  ctx.document.byID['admin-qr-status'] = { textContent: '' };
  ctx.state.adminConnection = { sourceMode: 'api_key', baseUrl: 'https://d.example.com' };
  const { scope } = detectorScope(() => [{ rawValue: hexKey }]);
  ctx.BarcodeDetector = scope.BarcodeDetector;
  ctx.createImageBitmap = scope.createImageBitmap;
  const result = await ctx.importAdminAPIKeyFromImage(image());
  assert.equal(result.status, 'ok');
  assert.equal(input.value, hexKey);
  assert.equal(ctx.state.adminConnection.apiKey, hexKey);
  const status = ctx.document.byID['admin-qr-status'].textContent;
  assert.ok(!status.includes(hexKey), 'the status text must not contain the key');
  assert.match(status, /filled in from the QR code/);
  // The key field is a password input.
  const html = ctx.renderAdminConnectionFields(ctx.normalizeAdminConnection({ sourceMode: 'api_key', apiKey: hexKey }));
  assert.match(html, /<input type="password"[^>]*data-admin-connection-field="apiKey"/);
});

// ---- Field-level errors ---------------------------------------------------------
test('a coded error attaches to its field and the fields it marks', () => {
  const ctx = makeContext();
  const group = ctx.adminFieldErrorFromError({ code: 'invalid_credentials', field: 'password', fields: ['username', 'password', 'bogus'], serverMessage: 'Rejected.' });
  assert.deepEqual(JSON.parse(JSON.stringify(group)), { code: 'invalid_credentials', message: 'Rejected.', primary: 'password', fields: ['password', 'username'] });
  assert.equal(ctx.adminFieldErrorFromError({ code: 'timeout' }), null, 'no field means no field error');
  assert.equal(ctx.adminFieldErrorFromError({ code: 'x', field: 'sourceMode' }), null, 'only the form inputs take errors');
  assert.equal(ctx.adminFieldErrorFromError(new Error('plain')), null);
  assert.equal(ctx.adminFieldErrorFromError(null), null);
});

test('the form wires aria-invalid and aria-describedby and escapes the message', () => {
  const ctx = makeContext();
  ctx.state.adminConnectionFieldErrors = ctx.adminFieldErrorFromError({ code: 'invalid_credentials', field: 'password', fields: ['username', 'password'], serverMessage: 'Bad <b>"login"</b> & more' });
  const html = ctx.renderAdminConnectionFields(ctx.normalizeAdminConnection({ sourceMode: 'direct_login', baseUrl: 'https://d.example.com', username: 'admin' }));
  const input = name => html.match(new RegExp('<input[^>]*data-admin-connection-field="' + name + '"[^>]*>'))[0];
  for (const name of ['username', 'password']) {
    assert.match(input(name), /aria-invalid="true"/, name + ' is invalid');
    assert.match(input(name), /aria-describedby="admin-connection-error-password"/);
  }
  assert.doesNotMatch(input('baseUrl'), /aria-invalid|aria-describedby/);
  assert.match(input('baseUrl'), /aria-labelledby="admin-connection-label-baseUrl"/);
  // One visible message, on the primary field, escaped.
  assert.equal(html.split('class="field-error"').length - 1, 1);
  assert.ok(html.includes('id="admin-connection-error-password">Bad &lt;b&gt;&quot;login&quot;&lt;/b&gt; &amp; more</small>'));
  assert.ok(!html.includes('<b>'));
  assert.ok(html.indexOf('id="admin-connection-error-password"') > html.indexOf('data-admin-connection-field="password"'));
  // No error state, no markup.
  ctx.state.adminConnectionFieldErrors = null;
  const clean = ctx.renderAdminConnectionFields(ctx.normalizeAdminConnection({ sourceMode: 'direct_login' }));
  assert.doesNotMatch(clean, /aria-invalid|aria-describedby|field-error/);
});

test('editing a marked field clears its error, in the markup and in state', () => {
  const ctx = makeContext();
  const username = fakeInput(); const password = fakeInput();
  username.attrs = { 'aria-invalid': 'true', 'aria-describedby': 'admin-connection-error-password' };
  password.attrs = { 'aria-invalid': 'true', 'aria-describedby': 'admin-connection-error-password' };
  let removed = 0;
  ctx.document.inputs.username = username; ctx.document.inputs.password = password;
  ctx.document.byID['admin-connection-error-password'] = { parentNode: { removeChild() { removed += 1; } } };
  ctx.document.byID['admin-connection-message'] = { classList: { remove() {} }, textContent: '' };
  ctx.state.adminConnection = ctx.normalizeAdminConnection({ sourceMode: 'direct_login' });
  ctx.state.adminConnectionFieldErrors = ctx.adminFieldErrorFromError({ code: 'invalid_credentials', field: 'password', fields: ['username', 'password'], serverMessage: 'Rejected.' });
  ctx.updateAdminConnectionField('baseUrl', { value: 'https://other.example.com' });
  assert.ok(ctx.state.adminConnectionFieldErrors, 'editing an unrelated field keeps the error');
  ctx.updateAdminConnectionField('username', { value: 'someone' });
  assert.equal(ctx.state.adminConnectionFieldErrors, null);
  assert.deepEqual({ ...username.attrs }, {});
  assert.deepEqual({ ...password.attrs }, {});
  assert.equal(removed, 1);
  assert.equal(ctx.state.adminConnection.username, 'someone');
});

test('a failed save moves focus to the first invalid field and keeps the status polite', async () => {
  const ctx = makeContext();
  ctx.state.adminConnection = ctx.normalizeAdminConnection({ sourceMode: 'api_key' });
  const apiKey = fakeInput();
  ctx.document.inputs.apiKey = apiKey;
  const error = Object.assign(new Error('request failed (400): Enter the admin API key.'), { status: 400, code: 'field_required', field: 'apiKey', serverMessage: 'Enter the admin API key.' });
  // The real renderAdminPage rebuilds the dialog; the fake marks the field invalid.
  ctx.renderAdminPage = () => { if (ctx.state.adminConnectionFieldErrors) apiKey.attrs['aria-invalid'] = 'true'; };
  ctx.postJSON = async () => { throw error; };
  await ctx.submitAdminConnection('save');
  assert.equal(ctx.state.adminConnectionStatus, 'error');
  assert.equal(ctx.state.adminConnectionEditorStep, 'connection', 'switches to the step that holds the field');
  assert.equal(ctx.state.adminConnectionFieldErrors.primary, 'apiKey');
  assert.equal(apiKey.focusCount, 1);
  assert.match(ctx.state.adminConnectionMessage, /Fix the highlighted field\./);
  assert.ok(!ctx.state.adminConnectionMessage.includes('Enter the admin API key'), 'the field carries the sentence; the status only points at it');
  // The status region is role=status (polite), not an alert.
  const editor = vm.runInContext('renderAdminConnectionEditor.toString()', ctx);
  assert.match(editor, /role=\\"status\\"/);
  assert.doesNotMatch(editor, /role=\\"alert\\"/);
});

test('an error with no field falls back to the status line with the server sentence', () => {
  const ctx = makeContext();
  ctx.applyAdminConnectionFailure('test', Object.assign(new Error('x'), { code: 'upstream_error', serverMessage: 'The server answered with an error (HTTP 503). Try again shortly.' }));
  assert.equal(ctx.state.adminConnectionFieldErrors, null);
  assert.equal(ctx.state.adminConnectionMessage, 'Connection test failed: The server answered with an error (HTTP 503). Try again shortly.');
  ctx.applyAdminConnectionFailure('save', new Error('request failed (500)'));
  assert.equal(ctx.state.adminConnectionMessage, 'Could not save source: generic:request failed (500)');
});

// ---- requestError ---------------------------------------------------------------
test('requestError turns the route JSON into code, field and a capped retryAfter', async () => {
  const start = coreSource.indexOf('async function requestError');
  const end = coreSource.indexOf('// Dispatcharr-specific error copy', start);
  assert.ok(start > 0 && end > start);
  const ctx = vm.createContext({ Error, JSON, Array, Number, Math, isFinite, Promise });
  vm.runInContext(coreSource.slice(start, end), ctx);
  const respond = (status, body) => ctx.requestError({ status, text: async () => body });
  const json = await respond(429, JSON.stringify({ error: 'Dispatcharr is rate-limiting this request.', code: 'rate_limited', retryAfter: 42 }));
  assert.equal(json.status, 429); assert.equal(json.code, 'rate_limited'); assert.equal(json.retryAfter, 42);
  assert.equal(json.serverMessage, 'Dispatcharr is rate-limiting this request.');
  assert.equal(json.message, 'request failed (429): Dispatcharr is rate-limiting this request.');
  const field = await respond(400, JSON.stringify({ error: 'Enter the username.', code: 'field_required', field: 'username', fields: ['username', 7, 'password'] }));
  assert.equal(field.field, 'username'); assert.deepEqual([...field.fields], ['username', 'password']); assert.equal(field.retryAfter, undefined);
  assert.equal((await respond(429, JSON.stringify({ error: 'x', code: 'rate_limited', retryAfter: 999999 }))).retryAfter, 3600);
  assert.equal((await respond(429, JSON.stringify({ error: 'x', code: 'rate_limited', retryAfter: -3 }))).retryAfter, undefined);
  const text = await respond(502, 'plain upstream text');
  assert.equal(text.code, undefined); assert.equal(text.message, 'request failed (502): plain upstream text');
  const broken = await respond(500, '{not json');
  assert.equal(broken.code, undefined); assert.equal(broken.message, 'request failed (500): {not json');
  const other = await respond(400, '{"error":"no code here"}');
  assert.equal(other.code, undefined);
});

// ---- Countdown ------------------------------------------------------------------
test('retry seconds are whole, at least 1, at most an hour, and default to 30', () => {
  const ctx = makeContext();
  for (const [input, want] of [[42, 42], ['17', 17], [1.2, 2], [0, 30], [-5, 30], [undefined, 30], [null, 30], ['soon', 30], [NaN, 30], [Infinity, 30], [99999, 3600]]) {
    assert.equal(ctx.adminRetrySeconds(input), want, 'adminRetrySeconds(' + String(input) + ')');
  }
  assert.equal(ctx.adminRetryRemaining(10_000, 7_001), 3);
  assert.equal(ctx.adminRetryRemaining(10_000, 9_999), 1);
  assert.equal(ctx.adminRetryRemaining(10_000, 10_000), 0);
  assert.equal(ctx.adminRetryRemaining(10_000, 20_000), 0);
  assert.equal(ctx.adminRetryRemaining(NaN, 0), 0);
});

test('the countdown counts down on a fake clock, disables Test, and ends once', async () => {
  const ctx = makeContext();
  const clock = fakeClock(ctx);
  const testButton = { disabled: true }; const savedTest = { disabled: true };
  ctx.document.buttons.push(testButton, savedTest);
  const counter = { textContent: '3' };
  ctx.document.countdowns.push(counter);
  const message = { textContent: '', classList: { remove() {} } };
  ctx.document.byID['admin-connection-message'] = message;

  ctx.applyAdminConnectionFailure('test', Object.assign(new Error('x'), { status: 429, code: 'rate_limited', retryAfter: 3, serverMessage: 'Dispatcharr is rate-limiting this request.' }));
  assert.equal(ctx.state.adminConnectionStatus, 'error');
  assert.equal(ctx.state.adminConnectionRateLimited, true);
  assert.equal(ctx.adminRateLimitRemaining(), 3);

  // While limited, a test does not reach the server.
  await ctx.submitAdminConnection('test');
  assert.equal(ctx.calls.post.length, 0);

  const seen = [];
  for (let tick = 0; tick < 2; tick += 1) { clock.advance(1); seen.push(counter.textContent); }
  assert.deepEqual(seen, ['2', '1']);
  assert.equal(ctx.adminRateLimitRemaining(), 1);
  assert.equal(ctx.state.adminConnectionRateLimited, true);
  assert.equal(message.textContent, '', 'the status region is not rewritten while counting');

  clock.advance(1);
  assert.equal(ctx.adminRateLimitRemaining(), 0);
  assert.equal(ctx.state.adminConnectionRateLimited, false);
  assert.equal(ctx.state.adminConnectionStatus, 'idle');
  assert.equal(message.textContent, 'You can test the connection again.');
  assert.equal(testButton.disabled, false); assert.equal(savedTest.disabled, false);
  assert.equal(clock.callback, null, 'the timer is cleared at zero');
  assert.equal(clock.cleared >= 1, true);

  await ctx.submitAdminConnection('test');
  assert.equal(ctx.calls.post.length, 1, 'Test works again after the countdown');
});

test('without Retry-After the countdown uses the default, and a new 429 restarts it', () => {
  const ctx = makeContext();
  const clock = fakeClock(ctx);
  ctx.applyAdminConnectionFailure('test', { code: 'rate_limited' });
  assert.equal(ctx.adminRateLimitRemaining(), 30);
  clock.advance(10);
  assert.equal(ctx.adminRateLimitRemaining(), 20);
  ctx.applyAdminConnectionFailure('test', { code: 'rate_limited', retryAfter: 5 });
  assert.equal(ctx.adminRateLimitRemaining(), 5, 'the new wait replaces the old one');
  assert.equal(clock.cleared, 1, 'the earlier timer was stopped');
});

test('the rate-limit message is announced once and the ticking copy is hidden from screen readers', () => {
  const ctx = makeContext();
  const html = ctx.adminRateLimitMessageHTML(42);
  assert.equal(html.split('class="sr-only"').length - 1, 1);
  assert.match(html, /<span class="sr-only">Dispatcharr is rate-limiting; try again in 42 s<\/span>/);
  assert.match(html, /<span aria-hidden="true">Dispatcharr is rate-limiting; try again in <span data-admin-countdown="true">42<\/span> s<\/span>/);
  // The ticking element is only inside the aria-hidden copy.
  assert.equal(html.indexOf('data-admin-countdown') > html.indexOf('aria-hidden="true"'), true);
});

test('the editor renders the countdown message and a disabled Test button', () => {
  const ctx = makeContext();
  fakeClock(ctx);
  ctx.state.adminConnection = ctx.normalizeAdminConnection({ sourceMode: 'api_key' });
  ctx.state.savedAdminConnection = ctx.normalizeAdminConnection({});
  ctx.state.adminConnectionEditorStep = 'connection';
  ctx.applyAdminConnectionFailure('test', { code: 'rate_limited', retryAfter: 12 });
  const html = ctx.renderAdminConnectionEditor();
  assert.match(html, /data-admin-connection-action="test"[^>]* disabled/);
  assert.match(html, /try again in <span data-admin-countdown="true">12<\/span> s/);
  assert.match(html, /data-admin-connection-action="save"(?![^>]* disabled)/, 'Save stays available');
});

test("Dispatcharr's versioned JSON QR payload fills the key, and its address only into an empty field", () => {
  const ctx = makeContext();
  const payload = extra => JSON.stringify({ v: 1, type: 'user_api_key', api_key: hexKey, base_url: 'https://dispatcharr.example:9191/', username: 'admin', first_name: '', last_name: '', email: '', ...extra });
  assert.equal(ctx.adminAPIKeyFromQRText(payload()), hexKey);
  assert.deepEqual({ ...ctx.adminQRPayload(payload()) }, { key: hexKey, baseUrl: 'https://dispatcharr.example:9191' });
  assert.equal(ctx.adminAPIKeyFromQRText(payload({ type: 'wifi' })), '', 'another payload type');
  assert.equal(ctx.adminAPIKeyFromQRText(payload({ v: 2 })), '', 'a version this plugin does not understand');
  assert.equal(ctx.adminAPIKeyFromQRText(payload({ api_key: 'short' })), '', 'a key that is not a key');
  assert.equal(ctx.adminQRPayload(payload({ base_url: 'javascript:alert(1)' })).baseUrl, '', 'only an http(s) address is used');
  assert.equal(ctx.adminAPIKeyFromQRText('{not json'), '');
});

function pasteEvent({ types = [], image = false, target = null } = {}) {
  const file = image ? { type: 'image/png', size: 10 } : null;
  const event = {
    defaultPrevented: false,
    preventDefault() { this.defaultPrevented = true; },
    target,
    clipboardData: { types, files: file ? [file] : [], items: [] }
  };
  return event;
}
const textField = { closest: selector => (/input/.test(selector) ? {} : null) };

test('pasting an image into the API-key step reads the QR; every other paste is left alone', () => {
  const ctx = makeContext();
  let imports = 0;
  ctx.importAdminAPIKeyFromImage = () => { imports += 1; };
  ctx.state.adminConnection = { sourceMode: 'api_key' };
  ctx.state.adminConnectionEditorStep = 'connection';
  const paste = options => { const event = pasteEvent(options); ctx.handleAdminQRPaste(event); return event; };

  assert.equal(paste({ image: true, types: ['Files'] }).defaultPrevented, true, 'an image paste is taken');
  assert.equal(imports, 1);
  assert.equal(paste({ types: ['text/plain'], target: textField }).defaultPrevented, false, 'a text paste is normal');
  assert.equal(paste({ image: true, types: ['text/plain', 'Files'], target: textField }).defaultPrevented, false, 'text plus an image into a field pastes the text');

  ctx.state.adminConnectionEditorOpen = false;
  assert.equal(paste({ image: true, types: ['Files'] }).defaultPrevented, false, 'editor closed');
  ctx.state.adminConnectionEditorOpen = true;
  ctx.state.adminConnectionEditorStep = 'lineup';
  assert.equal(paste({ image: true, types: ['Files'] }).defaultPrevented, false, 'another step');
  ctx.state.adminConnectionEditorStep = 'connection';
  ctx.state.adminConnection = { sourceMode: 'direct_login' };
  assert.equal(paste({ image: true, types: ['Files'] }).defaultPrevented, false, 'not API-key mode');
  assert.equal(imports, 1, 'only the first paste imported');
});
