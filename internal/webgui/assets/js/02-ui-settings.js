"use strict";

/* ═══ UI settings (server-persisted blob) ═══ */

var ui = {
  theme: "dark", lang: (typeof BOOT_LANG === "string" && BOOT_LANG) || detectedLanguage(), uiFont: "system", codeFont: "system", uiScale: "auto",
  uiFontCustom: "", codeFontCustom: "",
  notifySound: false, notifyDesktop: false, appBadge: true, sidebarHidden: true, rememberSessionRuntime: true,
  toolsExpanded: false, thinkingExpanded: null, showGenerationSpeed: true, resumeLastSession: false,
  assistantEdit: false, assistantEditModelSees: false,
  accountsTab: "", // Accounts panel: the provider tab last opened ("claude" / "codex")
  keybinds: { panel: "Ctrl+,", sidebar: "Ctrl+B", focus: "/", thinking: "Shift+T", tools: "Shift+E" },
};
var uiBlob = {}; // last blob seen from the server (read-only mirror)
var sidebarCompactMQ = window.matchMedia("(max-width: 1180px)");

// Font choices. Every option must visibly change rendering on a stock
// Windows box — a knob that does nothing breaks the "it just works"
// contract — so the non-Windows families are embedded (fonts.css,
// LICENSES/fonts/) and listed first, before an installed copy.
var UI_FONTS = {
  inter: '"SuperCli Inter", Inter, "Segoe UI", system-ui, sans-serif',
  plex: '"SuperCli IBM Plex Sans", "IBM Plex Sans", "Segoe UI", system-ui, sans-serif',
  // Atkinson Hyperlegible has Latin only: Cyrillic and Greek fall back to Noto Sans.
  atkinson: '"SuperCli Atkinson Hyperlegible", "SuperCli Noto Sans", "Segoe UI", system-ui, sans-serif',
  noto: '"SuperCli Noto Sans", "Noto Sans", "Segoe UI", system-ui, sans-serif',
  system: '-apple-system, "Segoe UI", system-ui, sans-serif',
  segoe: '"Segoe UI", system-ui, sans-serif',
  arial: 'Arial, Helvetica, sans-serif',
  tahoma: 'Tahoma, Geneva, sans-serif',
  georgia: 'Georgia, "Times New Roman", serif',
  aptos: 'Aptos, Calibri, "Segoe UI", sans-serif',
  verdana: 'Verdana, Geneva, sans-serif',
  trebuchet: '"Trebuchet MS", Arial, sans-serif',
};
var CODE_FONTS = {
  system: 'ui-monospace, "Cascadia Mono", Consolas, monospace',
  cascadia: '"Cascadia Mono", "Cascadia Code", Consolas, monospace',
  consolas: 'Consolas, "Lucida Console", monospace',
  courier: '"Courier New", Courier, monospace',
  lucida: '"Lucida Console", Consolas, monospace',
  jetbrains: '"SuperCli JetBrains Mono", "JetBrains Mono", "Cascadia Mono", Consolas, monospace',
  fira: '"SuperCli Fira Code", "Cascadia Mono", Consolas, monospace',
  firalig: '"SuperCli Fira Code Ligatures", "Fira Code", "Cascadia Mono", Consolas, monospace',
  cascadiacode: '"SuperCli Cascadia Code", "Cascadia Code", "Cascadia Mono", Consolas, monospace',
  plexmono: '"SuperCli IBM Plex Mono", "IBM Plex Mono", "Cascadia Mono", Consolas, monospace',
  sourcecode: '"SuperCli Source Code Pro", "Source Code Pro", "Cascadia Mono", Consolas, monospace',
};

// customFontFamily turns a user-typed installed font name into a CSS
// family list with the system stack as fallback. Only letters, digits,
// spaces and . _ - are kept, so the value can never break out of the
// quoted family name; an empty or unusable name means the system stack.
function customFontFamily(name, fallback) {
  var clean = String(name || "").replace(/[^\p{L}\p{N} ._-]/gu, "").replace(/\s+/g, " ").trim().slice(0, 64);
  return clean ? '"' + clean + '", ' + fallback : fallback;
}
function uiFontFamily() {
  if (ui.uiFont === "custom") return customFontFamily(ui.uiFontCustom, UI_FONTS.system);
  return UI_FONTS[ui.uiFont] || UI_FONTS.system;
}
function codeFontFamily() {
  if (ui.codeFont === "custom") return customFontFamily(ui.codeFontCustom, CODE_FONTS.system);
  return CODE_FONTS[ui.codeFont] || CODE_FONTS.system;
}

var pushTimer = null;
// saveUI persists ONLY the keys this client owns (ui.*). The server
// merges them into the existing blob, so server-side keys (last model,
// model cache) can never be wiped by a stale browser state.
function saveUI() {
  var patch = {};
  Object.keys(ui).forEach(function (k) { if (k !== "showGenerationSpeed" && k !== "assistantEdit" && k !== "assistantEditModelSees") patch["ui." + k] = ui[k]; });
  clearTimeout(pushTimer);
  pushTimer = setTimeout(function () {
    jpost("/api/settings", patch).catch(function () {});
  }, 300);
}
function saveBlobKey(key, value) {
  var patch = {};
  patch[key] = value;
  jpost("/api/settings", patch).catch(function () {});
}
function resolvedUIScale() {
  var scale = ({compact:.9, normal:1, large:1.1, xlarge:1.25, huge:1.4})[ui.uiScale];
  if (ui.uiScale === "auto" || !scale) {
    scale = 1;
    if (window.innerWidth >= 3000 && window.innerHeight >= 1500) scale = 1.2;
    else if (window.innerWidth >= 2300 && window.innerHeight >= 1200) scale = 1.12;
    else if (window.innerWidth >= 1800 && window.innerHeight >= 950) scale = 1.06;
  }
  return scale;
}
// A window that has not been laid out yet (a desktop window still being
// created, a hidden or minimized one) reports a 0-sized viewport.
var viewportMeasurable = function () { return window.innerWidth > 0 && window.innerHeight > 0; };
// Poll with a timer, not requestAnimationFrame: an unrendered window (the
// very case we are waiting out) never runs animation frames.
var viewportRetryTimer = 0;
var viewportRetryDelay = 0;
function scheduleViewportRemeasure() {
  if (viewportRetryTimer) return;
  viewportRetryDelay = Math.min(1000, (viewportRetryDelay || 25) * 2);
  viewportRetryTimer = setTimeout(function () {
    viewportRetryTimer = 0;
    applyViewportScale();
  }, viewportRetryDelay);
}
function applyViewportScale() {
  var root = document.documentElement;
  root.dataset.uiScale = ui.uiScale || "auto";
  // Pinning the root box to a 0-sized measurement freezes the whole app at
  // 1px: .stage ends up 0px tall, so the transcript can never be scrolled,
  // and `body { overflow: hidden }` leaves no page scrollbar to fall back
  // on. Stay on the stylesheet's `html, body { height: 100% }` until the
  // window can actually be measured — `resize` is not guaranteed to fire
  // for the first real layout.
  if (!viewportMeasurable()) {
    root.style.removeProperty("zoom");
    root.style.removeProperty("width");
    root.style.removeProperty("height");
    root.style.setProperty("--app-viewport-width", "100vw");
    root.style.setProperty("--app-viewport-height", "100vh");
    root.style.setProperty("--ui-scale", 1);
    scheduleViewportRemeasure();
    return;
  }
  viewportRetryDelay = 0;
  var scale = resolvedUIScale();
  var width = Math.max(1, window.innerWidth / scale);
  var viewportHeight = window.innerHeight;
  if (window.visualViewport && window.innerWidth <= 560) viewportHeight = window.visualViewport.height;
  var height = Math.max(1, viewportHeight / scale);
  root.style.zoom = scale;
  root.style.width = width + "px";
  root.style.height = height + "px";
  root.style.setProperty("--app-viewport-width", width + "px");
  root.style.setProperty("--app-viewport-height", height + "px");
  root.style.setProperty("--ui-scale", scale);
  root.classList.toggle("ui-scale-compact", width <= 1180);
  root.classList.toggle("ui-scale-narrow", width <= 900);
  root.classList.toggle("ui-scale-mobile", width <= 600);
}
function applyGenerationSpeedVisibility() {
  document.documentElement.classList.toggle("generation-speed-hidden", ui.showGenerationSpeed === false);
}
// Shared config.toml switches (assistant_edit*); Copy stays visible.
function applyAssistantEditVisibility() {
  document.documentElement.classList.toggle("assistant-edit-off", ui.assistantEdit !== true);
}
function applyUI() {
  applyGenerationSpeedVisibility();
  applyAssistantEditVisibility();
  document.documentElement.dataset.theme = ui.theme || "dark";
  document.documentElement.style.setProperty("--sans", uiFontFamily());
  document.documentElement.style.setProperty("--mono", codeFontFamily());
  applyViewportScale();
  $("#shell").classList.toggle("sidebar-hidden", !!ui.sidebarHidden);
  applyI18n();
  if (typeof refreshRunLabels === "function") refreshRunLabels();
  if (typeof activeModelID !== "undefined" && !activeModelID) $("#model-name").textContent = t("model.none");
  if (typeof promptQueue !== "undefined") renderPromptQueue();
}
window.addEventListener("resize", function () {
  applyViewportScale();
});
// Second signal: some embedders (desktop window, restored-from-minimized)
// resize the page without delivering a window `resize` event.
if (window.visualViewport) {
  window.visualViewport.addEventListener("resize", function () {
    applyViewportScale();
  });
}
async function loadUI() {
  var settingsSnapshot;
  var legacyUI = {};
  try { legacyUI = JSON.parse(localStorage.getItem("supercli-ui") || "{}"); Object.assign(ui, legacyUI); } catch (e) {}
  // The server already painted the saved theme (data-theme on <html>):
  // keep it on the first apply instead of the default or a stale copy.
  var servedTheme = document.documentElement && document.documentElement.dataset && document.documentElement.dataset.theme;
  if (servedTheme) ui.theme = servedTheme;
  // Likewise the language the server rendered the page in.
  if (typeof BOOT_LANG === "string" && BOOT_LANG) ui.lang = BOOT_LANG;
  applyUI();
  try {
    var got = await j("/api/settings");
    if (got && got.settings) {
      uiBlob = got.settings;
      settingsSnapshot = uiBlob;
      Object.keys(ui).forEach(function (k) {
        if (uiBlob["ui." + k] !== undefined) ui[k] = uiBlob["ui." + k];
      });
      if (Array.isArray(uiBlob["supercli-model-cache"])) modelCache = uiBlob["supercli-model-cache"];
      if (Array.isArray(uiBlob[sentAttachmentStorageKey])) sentAttachmentIndex = uiBlob[sentAttachmentStorageKey];
      // Read old browser data only to migrate it into the portable settings.
      var migration = {};
      Object.keys(legacyUI).forEach(function (key) {
        if (key !== "lang" && Object.prototype.hasOwnProperty.call(ui, key) && uiBlob["ui." + key] === undefined) migration["ui." + key] = ui[key];
      });
      if (uiBlob[sentAttachmentStorageKey] === undefined && sentAttachmentIndex.length) migration[sentAttachmentStorageKey] = sentAttachmentIndex;
      if (Object.keys(migration).length) await jpost("/api/settings", migration);
    }
  } catch (e) {}
  ui.showGenerationSpeed = ui.showGenerationSpeed !== false;
  ui.assistantEdit = ui.assistantEdit === true;
  ui.assistantEditModelSees = ui.assistantEditModelSees === true;
  ui.toolsExpanded = ui.toolsExpanded === true;
  ui.thinkingExpanded = typeof ui.thinkingExpanded === "boolean" ? ui.thinkingExpanded : null;
  ui.lang = normalizeLanguage(ui.lang) || detectedLanguage();
  try { await loadLanguage(ui.lang); } catch (e) {}
  // A persisted desktop-open inspector must not cover the conversation when
  // the app is reopened on a smaller monitor or in a narrow window.
  if (sidebarCompactMQ.matches || document.documentElement.classList.contains("ui-scale-compact")) ui.sidebarHidden = true;
  applyUI();
  return settingsSnapshot;
}

