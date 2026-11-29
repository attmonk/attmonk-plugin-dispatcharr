// Part of the composed app.js bundle (order: ui_assets.go playerAppScriptParts).
// Dispatcharr Admin connection form: API-key QR import, field-level errors and
// the rate-limit countdown. The pure helpers take their inputs as arguments so
// scripts/admin-connection.test.mjs can run them without a browser.

// ---- API key QR ------------------------------------------------------------
// Dispatcharr's API key QR (frontend/src/utils/forms/ApiKeyQrUtils.js) encodes a
// versioned JSON payload: {"v":1,"type":"user_api_key","api_key":...,"base_url":...,
// plus optional identity fields}. Its contract: require type user_api_key and a
// version we understand, then use api_key with base_url. A bare key token is also
// accepted. The key itself is an opaque token of URL-safe characters.
const adminAPIKeyPattern = /^[A-Za-z0-9._~-]{16,200}$/;
const adminQRPayloadVersions = [1];
const adminQRMaxBytes = 8 * 1024 * 1024;
const adminQRMessages = {
  unsupported: "QR scanning isn't supported in this browser; paste the key instead.",
  "not-image": "Choose an image file.",
  "too-large": "That image is too large. Use a screenshot of just the QR code.",
  "no-qr": "No QR code found in that image.",
  "not-key": "That QR code doesn't contain an API key.",
  error: "Could not read that image. Paste the key instead.",
  ok: "API key filled in from the QR code. Test or save the connection to use it."
};
// adminQRPayload reads a scanned QR text into { key, baseUrl }, or null when it
// holds no API key. baseUrl is "" unless the payload names an http(s) origin.
function adminQRPayload(text) {
  const value = String(text == null ? "" : text).trim();
  if (adminAPIKeyPattern.test(value)) return { key: value, baseUrl: "" };
  if (value.charAt(0) !== "{" || value.length > 4096) return null;
  let payload;
  try { payload = JSON.parse(value); } catch (_) { return null; }
  if (!payload || payload.type !== "user_api_key" || adminQRPayloadVersions.indexOf(payload.v) === -1) return null;
  const key = typeof payload.api_key === "string" ? payload.api_key.trim() : "";
  if (!adminAPIKeyPattern.test(key)) return null;
  const base = typeof payload.base_url === "string" ? payload.base_url.trim() : "";
  return { key: key, baseUrl: /^https?:\/\/[^\s/?#]+/i.test(base) ? base.replace(/\/+$/, "") : "" };
}
function adminAPIKeyFromQRText(text) {
  const payload = adminQRPayload(text);
  return payload ? payload.key : "";
}
function adminQRSupported(scope) {
  scope = scope || globalThis;
  return typeof scope.BarcodeDetector === "function" && typeof scope.createImageBitmap === "function";
}
// adminReadAPIKeyFromImage decodes a QR code from an image in the browser and
// returns { status, key }. The image is never uploaded: it goes to the
// browser's own BarcodeDetector and is dropped. key is set only when status is
// "ok".
async function adminReadAPIKeyFromImage(blob, scope) {
  scope = scope || globalThis;
  if (!adminQRSupported(scope)) return { status: "unsupported" };
  if (!blob || !/^image\//i.test(String(blob.type || ""))) return { status: "not-image" };
  if (Number(blob.size) > adminQRMaxBytes) return { status: "too-large" };
  let detector;
  try {
    detector = new scope.BarcodeDetector({ formats: ["qr_code"] });
  } catch (_) {
    return { status: "unsupported" };
  }
  let bitmap = null;
  try {
    bitmap = await scope.createImageBitmap(blob);
    const codes = await detector.detect(bitmap);
    if (!codes || !codes.length) return { status: "no-qr" };
    for (let index = 0; index < codes.length; index += 1) {
      const payload = adminQRPayload(codes[index] && codes[index].rawValue);
      if (payload) return { status: "ok", key: payload.key, baseUrl: payload.baseUrl };
    }
    return { status: "not-key" };
  } catch (_) {
    return { status: "error" };
  } finally {
    if (bitmap && typeof bitmap.close === "function") bitmap.close();
  }
}
// adminImageFromClipboard returns the first image file in a paste event's
// clipboard data, or null when the paste holds none (a normal text paste).
function adminImageFromClipboard(clipboardData) {
  if (!clipboardData) return null;
  const files = clipboardData.files;
  for (let index = 0; files && index < files.length; index += 1) {
    if (/^image\//i.test(String(files[index].type || ""))) return files[index];
  }
  const entries = clipboardData.items;
  for (let index = 0; entries && index < entries.length; index += 1) {
    if (entries[index].kind === "file" && /^image\//i.test(String(entries[index].type || ""))) {
      const file = entries[index].getAsFile();
      if (file) return file;
    }
  }
  return null;
}
function adminQRMessage(status) {
  return adminQRMessages[status] || adminQRMessages.error;
}
function renderAdminQRImport(connection) {
  if (connection.sourceMode !== "api_key") return "";
  const message = state.adminQRMessage || "";
  const live = "<div id=\"admin-qr-status\" class=\"source-qr-status\" role=\"status\">" + escapeHTML(message) + "</div>";
  if (!adminQRSupported()) {
    return "<div class=\"source-field-wide source-qr\"><small>Dispatcharr can show its API key as a QR code.</small>" + (message ? live : "<div id=\"admin-qr-status\" class=\"source-qr-status\" role=\"status\">" + escapeHTML(adminQRMessages.unsupported) + "</div>") + "</div>";
  }
  return "<div class=\"source-field-wide source-qr\"><small>Dispatcharr can show its API key as a QR code. Paste a screenshot of it here (Ctrl or Cmd+V) or choose an image. The image is read in this browser and never uploaded.</small>"
    + "<div class=\"source-qr-actions\"><button type=\"button\" data-admin-connection-action=\"qr-choose\">Choose QR image</button>"
    + "<input type=\"file\" accept=\"image/*\" class=\"sr-only\" tabindex=\"-1\" aria-hidden=\"true\" data-admin-qr-file=\"true\"></div>" + live + "</div>";
}
function setAdminQRMessage(status) {
  state.adminQRMessage = adminQRMessage(status);
  const element = typeof document !== "undefined" && document.getElementById ? document.getElementById("admin-qr-status") : null;
  if (element) element.textContent = state.adminQRMessage;
}
// importAdminAPIKeyFromImage fills the API key field from an image. The key goes
// straight into the password-type field and the form state; it is never logged
// or shown as text.
async function importAdminAPIKeyFromImage(blob) {
  const result = await adminReadAPIKeyFromImage(blob);
  setAdminQRMessage(result.status);
  if (result.status !== "ok") return result;
  const input = document.querySelector(".source-dialog [data-admin-connection-field=\"apiKey\"]");
  if (input) input.value = result.key;
  updateAdminConnectionField("apiKey", { value: result.key });
  // Dispatcharr's QR also names its address; use it only when the admin hasn't typed one.
  if (result.baseUrl && !normalizeAdminConnection(state.adminConnection).baseUrl) {
    const urlInput = document.querySelector(".source-dialog [data-admin-connection-field=\"baseUrl\"]");
    if (urlInput) urlInput.value = result.baseUrl;
    updateAdminConnectionField("baseUrl", { value: result.baseUrl });
  }
  return result;
}
function handleAdminQRPaste(event) {
  if (!state.adminConnectionEditorOpen || state.adminConnectionEditorStep !== "connection") return;
  if (normalizeAdminConnection(state.adminConnection).sourceMode !== "api_key") return;
  // A spreadsheet cell or "Copy image" can put text and an image on the clipboard together.
  // Pasting into a text field then means the text: leave that paste alone.
  const types = event.clipboardData && event.clipboardData.types ? Array.prototype.slice.call(event.clipboardData.types) : [];
  const target = event.target;
  if (types.indexOf("text/plain") !== -1 && target && target.closest && target.closest("input, textarea")) return;
  const file = adminImageFromClipboard(event.clipboardData);
  if (!file) return;
  event.preventDefault();
  importAdminAPIKeyFromImage(file);
}
function handleAdminQRFileChoice(input) {
  const file = input && input.files && input.files[0];
  if (file) importAdminAPIKeyFromImage(file);
  if (input) input.value = "";
}

// ---- Field-level errors ----------------------------------------------------
// state.adminConnectionFieldErrors is null or one failure:
// { code, message, primary, fields }. primary is the field that shows the
// message; fields lists every field marked invalid (a rejected login marks both
// username and password).
const adminConnectionErrorFields = ["baseUrl", "username", "password", "apiKey", "m3uUrl", "epgXmlUrl"];
function adminFieldErrorFromError(error) {
  if (!error || !error.code || !error.field) return null;
  if (adminConnectionErrorFields.indexOf(error.field) < 0) return null;
  const fields = [];
  [error.field].concat(Array.isArray(error.fields) ? error.fields : []).forEach(function(name) {
    if (adminConnectionErrorFields.indexOf(name) >= 0 && fields.indexOf(name) < 0) fields.push(name);
  });
  return { code: String(error.code), message: String(error.serverMessage || ""), primary: error.field, fields: fields };
}
function adminFieldErrorID(field) {
  return "admin-connection-error-" + field;
}
function adminFieldLabelID(field) {
  return "admin-connection-label-" + field;
}
function adminFieldInvalid(group, field) {
  return !!group && group.fields.indexOf(field) >= 0;
}
// Attributes for the input: its name comes from the label text alone, so the
// error text inside the label does not become part of the name.
function adminFieldAttributes(group, field) {
  let attributes = " aria-labelledby=\"" + adminFieldLabelID(field) + "\"";
  if (adminFieldInvalid(group, field)) attributes += " aria-invalid=\"true\" aria-describedby=\"" + adminFieldErrorID(group.primary) + "\"";
  return attributes;
}
function adminFieldErrorHTML(group, field) {
  if (!group || group.primary !== field || !group.message) return "";
  return "<small class=\"field-error\" id=\"" + adminFieldErrorID(field) + "\">" + escapeHTML(group.message) + "</small>";
}
// clearAdminFieldError drops the error when the admin edits any field it marks,
// and updates the open form in place so typing is not interrupted.
function clearAdminFieldError(field) {
  const group = state.adminConnectionFieldErrors;
  if (!adminFieldInvalid(group, field)) return false;
  state.adminConnectionFieldErrors = null;
  if (typeof document === "undefined" || !document.querySelector) return true;
  group.fields.forEach(function(name) {
    const input = document.querySelector(".source-dialog [data-admin-connection-field=\"" + name + "\"]");
    if (!input) return;
    input.removeAttribute("aria-invalid");
    input.removeAttribute("aria-describedby");
  });
  const message = document.getElementById(adminFieldErrorID(group.primary));
  if (message && message.parentNode) message.parentNode.removeChild(message);
  return true;
}
function focusFirstInvalidAdminField() {
  if (typeof document === "undefined") return;
  const field = document.querySelector(".source-dialog [aria-invalid=\"true\"]");
  if (field && typeof field.focus === "function") field.focus();
}
// adminConnectionErrorText is the sentence to show for a failed connection
// request: the server's fixed message when it sent a code, otherwise the
// generic error detail.
function adminConnectionErrorText(error) {
  if (error && error.code && error.serverMessage) return error.serverMessage;
  return adminErrorDetail(error);
}

// ---- Rate-limit countdown --------------------------------------------------
const adminRateLimitDefaultSeconds = 30;
const adminRateLimitMaxSeconds = 3600;
// adminClock is the only place the countdown reads time or schedules ticks, so
// tests can swap it for a fake.
const adminClock = {
  now: function() { return Date.now(); },
  setInterval: function(callback, ms) { return setInterval(callback, ms); },
  clearInterval: function(id) { clearInterval(id); }
};
let adminRateLimitTimer = null;
// adminRetrySeconds turns a Retry-After value into whole seconds, 1..3600, with
// a default when the upstream gave none.
function adminRetrySeconds(value) {
  const seconds = Math.ceil(Number(value));
  if (!isFinite(seconds) || seconds < 1) return adminRateLimitDefaultSeconds;
  return Math.min(seconds, adminRateLimitMaxSeconds);
}
function adminRetryRemaining(untilMs, nowMs) {
  const remaining = Math.ceil((Number(untilMs) - Number(nowMs)) / 1000);
  return isFinite(remaining) && remaining > 0 ? remaining : 0;
}
function adminRateLimitRemaining() {
  return adminRetryRemaining(state.adminConnectionRetryUntil || 0, adminClock.now());
}
// The sentence is announced once, in the visually hidden copy inside the status
// region. The visible copy counts down and is hidden from assistive technology,
// so a screen reader does not read every second.
function adminRateLimitMessageHTML(seconds) {
  return "<span class=\"sr-only\">" + escapeHTML("Dispatcharr is rate-limiting; try again in " + seconds + " s") + "</span>"
    + "<span aria-hidden=\"true\">Dispatcharr is rate-limiting; try again in <span data-admin-countdown=\"true\">" + escapeHTML(String(seconds)) + "</span> s</span>";
}
function stopAdminRateLimitTimer() {
  if (adminRateLimitTimer !== null) adminClock.clearInterval(adminRateLimitTimer);
  adminRateLimitTimer = null;
}
function startAdminRateLimit(retryAfter) {
  stopAdminRateLimitTimer();
  const seconds = adminRetrySeconds(retryAfter);
  state.adminConnectionRetryUntil = adminClock.now() + seconds * 1000;
  state.adminConnectionRateLimited = true;
  adminRateLimitTimer = adminClock.setInterval(tickAdminRateLimit, 1000);
  return seconds;
}
function setAdminTestButtonsDisabled(disabled) {
  if (typeof document === "undefined" || !document.querySelectorAll) return;
  document.querySelectorAll("[data-admin-connection-action=\"test\"], [data-admin-connection-action=\"test-saved\"]").forEach(function(button) {
    button.disabled = disabled;
  });
}
function tickAdminRateLimit() {
  const remaining = adminRateLimitRemaining();
  if (remaining > 0) {
    if (typeof document !== "undefined" && document.querySelectorAll) {
      document.querySelectorAll("[data-admin-countdown]").forEach(function(element) { element.textContent = String(remaining); });
    }
    return;
  }
  stopAdminRateLimitTimer();
  state.adminConnectionRetryUntil = 0;
  if (state.adminConnectionRateLimited) {
    state.adminConnectionRateLimited = false;
    state.adminConnectionStatus = "idle";
    state.adminConnectionMessage = "You can test the connection again.";
    const message = typeof document !== "undefined" && document.getElementById ? document.getElementById("admin-connection-message") : null;
    if (message) {
      message.classList.remove("settings-warning", "hide");
      message.textContent = state.adminConnectionMessage;
    }
  }
  setAdminTestButtonsDisabled(false);
}
// applyAdminConnectionFailure records a failed save or test in state: a rate
// limit starts the countdown, a field-tagged error is attached to its field.
function applyAdminConnectionFailure(action, error) {
  state.adminConnectionFieldErrors = null;
  state.adminConnectionRateLimited = false;
  if (error && error.code === "rate_limited") {
    startAdminRateLimit(error.retryAfter);
    state.adminConnectionStatus = "error";
    state.adminConnectionMessage = "";
    return;
  }
  state.adminConnectionStatus = "error";
  const group = adminFieldErrorFromError(error);
  if (group) {
    // The field carries the specific sentence; the status region only points at it.
    state.adminConnectionFieldErrors = group;
    state.adminConnectionEditorStep = "connection";
    state.adminConnectionMessage = (action === "test" ? "Connection test failed. " : "Could not save source. ") + (group.fields.length > 1 ? "Fix the highlighted fields." : "Fix the highlighted field.");
    return;
  }
  state.adminConnectionMessage = (action === "test" ? "Connection test failed: " : "Could not save source: ") + adminConnectionErrorText(error);
}
