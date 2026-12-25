import "./style.css";
import { LANGUAGES, LANG_MAP } from "./languages.js";
import { EventsOn, WindowHide } from "../wailsjs/runtime/runtime.js";

(() => {
  const $ = (id) => document.getElementById(id);
  const app = () => window.go?.main?.App;
  const onEvt = (name, cb) => window.runtime && EventsOn(name, cb);

  const input = $("in"), out = $("out"), count = $("count"), status = $("status");
  const aiBtn = $("aiBtn"), speakInBtn = $("speakIn"), speakOutBtn = $("speakOut"), settings = $("settings");

  // Keyboard shortcuts: Esc closes overlays/hides window; Ctrl+G runs 2nd-layer AI translation.
  document.addEventListener("keydown", (e) => {
    if (e.ctrlKey && !e.altKey && !e.metaKey && (e.key === "g" || e.key === "G")) {
      e.preventDefault();
      triggerAITranslate();
      return;
    }
    if (e.key !== "Escape") return;
    if (closeSettings() || closeOpenDropdown()) return;
    cancelAI();
    stopSpeaking();
    if (window.runtime) WindowHide();
  });

  // ---- Lazy language dropdowns (0 DOM items at startup, delegated click, O(1) set) ----
  let openDD = null;
  const closeOpenDropdown = () => {
    if (!openDD) return false;
    openDD.list.hidden = true;
    openDD = null;
    return true;
  };
  document.addEventListener("click", closeOpenDropdown);

  // ---- Persistent settings (loaded early so language pair restores on startup) ----
  const THEMES = [
    ["default", "Default", "#1b1b22", "#5aa2ff", "#f2f2f5"],
    ["tokyo-night", "Tokyo Night", "#1a1b26", "#7aa2f7", "#c0caf5"],
    ["catppuccin", "Catppuccin", "#1e1e2e", "#b4befe", "#cdd6f4"],
    ["dracula", "Dracula", "#282a36", "#bd93f9", "#f8f8f2"],
    ["nord", "Nord", "#2e3440", "#88c0d0", "#e5e9f0"],
    ["gruvbox", "Gruvbox", "#282828", "#83a598", "#ebdbb2"],
    ["one-dark", "One Dark", "#282c34", "#61afef", "#d7dae0"],
  ];
  const DEBOUNCE_OPTS = [150, 300, 500, 800];
  const CLASSIC_ENGINES = [
    ["google", "Google"],
    ["yandex", "Yandex"],
  ];
  const CLASSIC_ENGINE_LABELS = Object.fromEntries(CLASSIC_ENGINES);
  const AI_TRIGGER_OPTS = [
    ["manual", "Manual (Ctrl+G)"],
    ["auto", "Auto (≥3 words)"],
  ];
  const AI_TONE_OPTS = [
    ["natural", "Natural"],
    ["casual", "Casual"],
    ["formal", "Formal"],
    ["literal", "Literal"],
  ];
  const AUTO_AI_MIN_WORDS = 3;
  function detectDefaultTargetLang() {
    const raw = (navigator.language || "").trim();
    if (!raw) return "en";
    if (LANG_MAP.has(raw) && raw !== "auto") return raw;
    const lower = raw.toLowerCase();
    if (lower.startsWith("zh-tw") || lower.startsWith("zh-hk") || lower.startsWith("zh-hant")) {
      if (LANG_MAP.has("zh-TW")) return "zh-TW";
    }
    if (lower.startsWith("zh") && LANG_MAP.has("zh-CN")) return "zh-CN";
    const base = lower.split("-")[0];
    if (LANG_MAP.has(base) && base !== "auto") return base;
    return "en";
  }
  let appSettings = {
    debounce: 300,
    theme: "default",
    classicEngine: "google",
    from: "auto",
    to: detectDefaultTargetLang(),
    aiTrigger: "manual",
    aiTone: "natural",
  };
  try {
    const raw = JSON.parse(localStorage.getItem("settings") || "{}");
    if (DEBOUNCE_OPTS.includes(raw.debounce)) appSettings.debounce = raw.debounce;
    if (THEMES.some((t) => t[0] === raw.theme)) appSettings.theme = raw.theme;
    if (CLASSIC_ENGINES.some((e) => e[0] === raw.classicEngine)) appSettings.classicEngine = raw.classicEngine;
    if (typeof raw.from === "string" && LANG_MAP.has(raw.from)) appSettings.from = raw.from;
    if (typeof raw.to === "string" && raw.to !== "auto" && LANG_MAP.has(raw.to)) appSettings.to = raw.to;
    if (AI_TRIGGER_OPTS.some((o) => o[0] === raw.aiTrigger)) appSettings.aiTrigger = raw.aiTrigger;
    if (AI_TONE_OPTS.some((o) => o[0] === raw.aiTone)) appSettings.aiTone = raw.aiTone;
  } catch {}
  document.documentElement.dataset.theme = appSettings.theme;
  const saveSettings = () => { try { localStorage.setItem("settings", JSON.stringify(appSettings)); } catch {} };

  function buildDropdown(btnId, listId, labelId, items, initial, onSelect) {
    const btn = $(btnId), list = $(listId), label = $(labelId);
    let built = false, search = null, rows = null, elMap = null, selectedEl = null;

    const dd = {
      list,
      value: initial,
      set(code) {
        dd.value = code;
        const it = LANG_MAP.get(code) || items[0];
        label.textContent = it.name;
        if (elMap) {
          selectedEl?.classList.remove("selected");
          selectedEl = elMap.get(code) || null;
          selectedEl?.classList.add("selected");
        }
      },
    };

    function ensureBuilt() {
      if (built) return;
      built = true;
      const wrap = document.createElement("div");
      wrap.className = "dd-searchwrap";
      search = document.createElement("input");
      search.className = "dd-search";
      search.placeholder = "Search...";
      search.autocomplete = "off";
      search.spellcheck = false;
      search.addEventListener("click", (e) => e.stopPropagation());
      search.addEventListener("keydown", (e) => e.stopPropagation());
      wrap.appendChild(search);

      const box = document.createElement("div");
      box.className = "dd-items";
      const frag = document.createDocumentFragment();
      rows = new Array(items.length);
      elMap = new Map();
      for (let i = 0; i < items.length; i++) {
        const l = items[i];
        const el = document.createElement("div");
        el.className = l.code === dd.value ? "dd-item selected" : "dd-item";
        el.textContent = l.name;
        el.dataset.code = l.code;
        if (l.code === dd.value) selectedEl = el;
        elMap.set(l.code, el);
        rows[i] = { el, lc: l.lc };
        frag.appendChild(el);
      }
      box.appendChild(frag);
      box.addEventListener("click", (e) => {
        const item = e.target.closest(".dd-item");
        if (!item) return;
        e.stopPropagation();
        dd.set(item.dataset.code);
        onSelect?.(item.dataset.code);
        closeOpenDropdown();
        cancelAI();
        updateSpellcheck();
        schedule();
      });
      search.addEventListener("input", () => {
        const q = search.value.trim().toLowerCase();
        for (let i = 0; i < rows.length; i++) {
          rows[i].el.hidden = q ? !rows[i].lc.includes(q) : false;
        }
      });
      list.append(wrap, box);
    }

    btn.addEventListener("pointerenter", ensureBuilt, { once: true });
    btn.addEventListener("click", (e) => {
      e.stopPropagation();
      const willOpen = list.hidden;
      closeOpenDropdown();
      if (!willOpen) return;
      ensureBuilt();
      if (search.value) {
        search.value = "";
        for (let i = 0; i < rows.length; i++) rows[i].el.hidden = false;
      }
      list.hidden = false;
      openDD = dd;
      setTimeout(() => search.focus(), 0);
    });

    dd.set(initial);
    return dd;
  }

  let lastDetected = null;
  const NO_DICT = new Set(["ar", "ja", "zh-CN", "az"]);
  const dictLang = (c) => (c === "en" ? "en-US" : c === "pt" ? "pt-BR" : NO_DICT.has(c) ? null : c);
  function updateSpellcheck() {
    const raw = fromSel.value === "auto" ? lastDetected : fromSel.value;
    const src = raw && input.value.length <= 1000 ? dictLang(raw) : null;
    input.spellcheck = !!src;
    if (src) input.lang = src;
    else input.removeAttribute("lang");
  }

  const fromSel = buildDropdown("fromBtn", "fromList", "fromLabel", LANGUAGES, appSettings.from, (code) => {
    appSettings.from = code;
    saveSettings();
  });
  const toSel = buildDropdown("toBtn", "toList", "toLabel", LANGUAGES.slice(1), appSettings.to, (code) => {
    appSettings.to = code;
    saveSettings();
  });

  $("swap").addEventListener("click", () => {
    const from = fromSel.value === "auto" ? lastDetected : fromSel.value;
    if (!from) return;
    cancelAI();
    fromSel.set(toSel.value);
    toSel.set(from);
    appSettings.from = fromSel.value;
    appSettings.to = toSel.value;
    saveSettings();
    updateSpellcheck();
    if (out.textContent && !out.classList.contains("placeholder") && !out.classList.contains("error")) {
      input.value = out.textContent;
      paintOutput("Translation will appear here…", false, true);
    }
    schedule();
  });

  // ---- Debounced translation + true LRU cache + adaptive 429 throttle ----
  let timer = null, seq = 0, debounceMs = appSettings.debounce, lastKey = "", lastCallAt = 0;
  let minInterval = 250, backoffRemaining = 0, countRaf = 0;
  const translationCache = new Map();

  const schedule = () => {
    clearTimeout(timer);
    timer = setTimeout(() => doRun(), debounceMs);
  };

  function paintOutput(text, isErr, isPh) {
    if (out.textContent !== text) out.textContent = text;
    out.classList.toggle("error", isErr);
    out.classList.toggle("placeholder", isPh);
  }

  function countWords(v) {
    let words = 0, inWord = false;
    for (let i = 0; i < v.length; i++) {
      const c = v.charCodeAt(i);
      if (c === 32 || (c >= 9 && c <= 13)) inWord = false;
      else if (!inWord) { inWord = true; words++; }
    }
    return words;
  }

  function updateCount() {
    const compute = () => {
      const v = input.value;
      const words = countWords(v);
      const next = `${words} Words • ${v.length} Characters`;
      if (count.textContent !== next) count.textContent = next;
    };
    if (typeof requestAnimationFrame !== "function") return compute();
    if (countRaf) return;
    countRaf = requestAnimationFrame(() => { countRaf = 0; compute(); });
  }

  async function doRun(retry = 0, seqId = null) {
    cancelAI();
    stopSpeaking();
    const text = input.value.trim();
    updateCount();
    if (!text) {
      paintOutput("Translation will appear here…", false, true);
      status.textContent = "";
      return;
    }
    const engine = appSettings.classicEngine || "google";
    const key = `${engine}|${fromSel.value}|${toSel.value}|${text}`;
    if (retry === 0) {
      if (key === lastKey) return;
      const cached = translationCache.get(key);
      if (cached) {
        if (seqId === null) seqId = ++seq;
        if (seqId !== seq) return;
        // Promote to MRU.
        translationCache.delete(key);
        translationCache.set(key, cached);
        paintOutput(cached.translatedText, false, false);
        status.textContent = "";
        lastKey = key;
        if (cached.detectedSource && cached.detectedSource !== lastDetected) {
          lastDetected = cached.detectedSource;
          updateSpellcheck();
        }
        maybeTriggerAutoAI(seqId, text, key);
        return;
      }
      if (seqId === null) seqId = ++seq;
      const wait = minInterval - (Date.now() - lastCallAt);
      if (wait > 0) {
        clearTimeout(timer);
        timer = setTimeout(() => { if (seqId === seq) doRun(0, seqId); }, wait);
        return;
      }
    } else if (seqId !== seq) return;

    lastCallAt = Date.now();
    status.textContent = retry > 0 ? "Rate limited, retrying…" : "Translating…";
    try {
      const a = app();
      const r = a.TranslateTextWithEngine
        ? await a.TranslateTextWithEngine(text, fromSel.value, toSel.value, engine)
        : await a.TranslateText(text, fromSel.value, toSel.value);
      if (seqId !== seq) return;
      paintOutput(r.translatedText, false, false);
      if (r.fallbackFrom) {
        const fromLabel = CLASSIC_ENGINE_LABELS[r.fallbackFrom] || r.fallbackFrom;
        const toLabel = CLASSIC_ENGINE_LABELS[r.engine] || r.engine || "fallback";
        status.textContent = r.fallbackReason === "rate_limit"
          ? `${fromLabel} limited → ${toLabel}`
          : `${fromLabel} unavailable → ${toLabel}`;
      } else {
        status.textContent = "";
      }
      lastKey = key;
      if (r.detectedSource && r.detectedSource !== lastDetected) {
        lastDetected = r.detectedSource;
        updateSpellcheck();
      }
      const cacheEngine = r.engine || engine;
      const cacheKey = `${cacheEngine}|${fromSel.value}|${toSel.value}|${text}`;
      if (translationCache.has(cacheKey)) translationCache.delete(cacheKey);
      else if (translationCache.size >= 40) translationCache.delete(translationCache.keys().next().value);
      translationCache.set(cacheKey, { translatedText: r.translatedText, detectedSource: r.detectedSource });
      if (backoffRemaining > 0 && !r.fallbackFrom) {
        backoffRemaining--;
        minInterval = backoffRemaining > 0 ? 600 : 250;
      }
      maybeTriggerAutoAI(seqId, text, key);
    } catch (err) {
      if (seqId !== seq) return;
      const msg = err instanceof Error ? err.message : String(err ?? "");
      if (err?.code === "RATE_LIMIT" || /Rate limited/i.test(msg)) {
        minInterval = 1200;
        backoffRemaining = 4;
        if (await triggerAITranslate({ mode: "fallback", expectedSeq: seqId, fallbackKey: key })) {
          return;
        }
        if (seqId !== seq) return;
        if (retry < 1) {
          status.textContent = "Rate limited, retrying…";
          clearTimeout(timer);
          timer = setTimeout(() => { if (seqId === seq) doRun(retry + 1, seqId); }, 1500);
          return;
        }
      }
      paintOutput(msg, true, false);
      status.textContent = "";
    }
  }

  input.addEventListener("input", () => {
    cancelAI();
    updateSpellcheck();
    updateCount();
    schedule();
  });

  $("copybtn").addEventListener("click", () => {
    const t = out.textContent;
    if (t && !out.classList.contains("placeholder")) Promise.resolve(app()?.CopyText(t)).catch(() => {});
  });

  // ---- Lazy settings panel (built once on first Win+, open) ----
  let settingsBuilt = false, classicEngineBtns = [], segBtns = [], themeBtns = [], aiTriggerBtns = [], aiToneBtns = [];
  let aiSettings = null, aiSettingsPromise = null, aiSegBtns = [], aiPresetBtns = [], aiPresetProvider = "";
  let aiBaseURLGroup = null, aiBaseURLInput = null, aiBaseURLErr = null;
  let aiModelInput = null, aiModelPresets = null, aiKeyInput = null, aiKeyClear = null;
  let aiSaveSeq = 0, aiPendingSave = null;

  function canRunConfiguredAI() {
    if (!aiSettings?.providers) return false;
    const active = aiSettings.providers.find((p) => p.id === aiSettings.activeProvider);
    if (!active) return false;
    if (active.hasKey) return true;
    if (active.id === "custom") {
      const base = active.baseURL || active.defaultBaseURL || "";
      return isLoopbackBaseURL(base);
    }
    return false;
  }
  function isLoopbackBaseURL(raw) {
    try {
      const u = new URL((raw || "").trim());
      if (u.protocol !== "http:" && u.protocol !== "https:") return false;
      const h = u.hostname.replace(/^\[|\]$/g, "").replace(/\.$/, "").toLowerCase();
      return (
        h === "localhost" ||
        h === "::1" ||
        /^127(?:\.(?:25[0-5]|2[0-4]\d|1?\d?\d)){3}$/.test(h) ||
        /^::ffff:7f[0-9a-f]{2}:[0-9a-f]{1,4}$/.test(h)
      );
    } catch {
      return false;
    }
  }
  function setBaseURLError(msg) {
    if (!aiBaseURLErr || !aiBaseURLInput) return;
    aiBaseURLErr.textContent = msg || "";
    aiBaseURLErr.hidden = !msg;
    aiBaseURLInput.classList.toggle("invalid", Boolean(msg));
  }
  function syncPresetChipSelection(model) {
    const val = (model || "").trim();
    for (const [b, m] of aiPresetBtns) b.classList.toggle("selected", m === val);
  }
  function syncKeyPlaceholder(active, baseURLOverride) {
    if (!aiKeyInput || !active) return;
    if (active.hasKey) {
      aiKeyInput.placeholder = `Saved (${active.keyMask})`;
      return;
    }
    const base = baseURLOverride !== undefined ? baseURLOverride : (active.baseURL || active.defaultBaseURL || "");
    aiKeyInput.placeholder = active.id === "custom" && isLoopbackBaseURL(base)
      ? "Optional for local loopback…"
      : "Paste API key…";
  }
  function renderAIModelPresets(active) {
    if (!aiModelPresets || !active) return;
    if (aiPresetProvider !== active.id) {
      aiPresetProvider = active.id;
      aiModelPresets.innerHTML = "";
      aiPresetBtns = [];
      const presets = Array.isArray(active.presetModels) ? active.presetModels : [];
      for (const m of presets) {
        const b = document.createElement("button");
        b.type = "button";
        b.className = "preset-chip";
        b.textContent = m;
        b.title = m;
        b.addEventListener("mousedown", (e) => e.preventDefault());
        b.addEventListener("click", () => {
          if (!aiModelInput) return;
          aiModelInput.value = m;
          syncPresetChipSelection(m);
          saveAIProvider(false);
        });
        aiModelPresets.appendChild(b);
        aiPresetBtns.push([b, m]);
      }
    }
    syncPresetChipSelection(document.activeElement === aiModelInput ? aiModelInput.value : (active.model || active.defaultModel));
  }
  function saveAIProvider(withKey) {
    if (!aiSettings) return Promise.resolve();
    const provider = aiSettings.activeProvider;
    const active = aiSettings.providers.find((p) => p.id === provider);
    const isCustom = provider === "custom";
    const key = withKey ? aiKeyInput.value.trim() : "";
    if (withKey && !key) return Promise.resolve();
    const model = aiModelInput.value.trim();
    const baseURL = isCustom ? aiBaseURLInput.value.trim() : "";
    if (!withKey && active && aiBaseURLErr?.hidden) {
      const savedModel = active.model || active.defaultModel || "";
      const effModel = model || active.defaultModel || "";
      const savedBase = (active.baseURL || active.defaultBaseURL || "").replace(/\/+$/, "");
      const effBase = (baseURL || active.defaultBaseURL || "").replace(/\/+$/, "");
      if (effModel === savedModel && (!isCustom || effBase === savedBase)) {
        return Promise.resolve();
      }
    }
    const mySeq = ++aiSaveSeq;
    const p = (async () => {
      try {
        const next = await app()?.SaveAIProvider(provider, model, key, baseURL);
        if (mySeq !== aiSaveSeq || !next) return;
        aiSettings = next;
        if (withKey) aiKeyInput.value = "";
        setBaseURLError("");
        syncAISettingsUI();
      } catch (err) {
        if (mySeq !== aiSaveSeq) return;
        const msg = err instanceof Error ? err.message : String(err ?? "");
        if (isCustom && /base URL/i.test(msg)) setBaseURLError(msg);
      }
    })();
    aiPendingSave = p;
    p.finally(() => { if (aiPendingSave === p) aiPendingSave = null; });
    return p;
  }
  function syncAISettingsUI() {
    if (!settingsBuilt || !aiSettings) return;
    for (const [b, id] of aiSegBtns) b.classList.toggle("selected", aiSettings.activeProvider === id);
    const active = aiSettings.providers.find((p) => p.id === aiSettings.activeProvider) || aiSettings.providers[0];
    if (!active) return;
    const isCustom = active.id === "custom";
    aiBaseURLGroup.hidden = !isCustom;
    if (isCustom) {
      if (document.activeElement !== aiBaseURLInput) {
        aiBaseURLInput.value = active.baseURL || active.defaultBaseURL || "";
      }
      aiBaseURLInput.placeholder = active.defaultBaseURL || "http://localhost:11434/v1";
    } else {
      setBaseURLError("");
    }
    if (document.activeElement !== aiModelInput) aiModelInput.value = active.model || active.defaultModel;
    aiModelInput.placeholder = active.defaultModel;
    renderAIModelPresets(active);
    if (document.activeElement !== aiKeyInput) aiKeyInput.value = "";
    syncKeyPlaceholder(active, isCustom && document.activeElement === aiBaseURLInput ? aiBaseURLInput.value : undefined);
    aiKeyClear.hidden = !active.hasKey;
  }
  async function loadAISettings() {
    const a = app();
    if (!a?.GetAISettings) return null;
    if (aiSettingsPromise) return aiSettingsPromise;
    const mySeq = ++aiSaveSeq;
    aiSettingsPromise = (async () => {
      try {
        const next = await a.GetAISettings();
        if (mySeq !== aiSaveSeq || !next) return aiSettings;
        aiSettings = next;
        ensureAIProviderBtns();
        syncAISettingsUI();
        return aiSettings;
      } catch {
        return null;
      } finally {
        aiSettingsPromise = null;
      }
    })();
    return aiSettingsPromise;
  }
  function ensureAIProviderBtns() {
    if (!settingsBuilt || !aiSettings || aiSegBtns.length) return;
    const seg = $("aiProviderSeg");
    for (const p of aiSettings.providers) {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "seg-btn";
      b.textContent = p.label;
      b.addEventListener("click", async () => {
        try {
          if (aiPendingSave) await aiPendingSave;
          const mySeq = ++aiSaveSeq;
          const next = await app()?.SetAIProvider(p.id);
          if (mySeq !== aiSaveSeq || !next) return;
          aiSettings = next;
          if (aiKeyInput) aiKeyInput.value = "";
          setBaseURLError("");
          syncAISettingsUI();
        } catch {}
      });
      seg.appendChild(b);
      aiSegBtns.push([b, p.id]);
    }
  }
  function syncSettingsUI() {
    for (const [b, id] of classicEngineBtns) b.classList.toggle("selected", appSettings.classicEngine === id);
    for (const [b, ms] of segBtns) b.classList.toggle("selected", appSettings.debounce === ms);
    for (const [b, id] of themeBtns) b.classList.toggle("selected", appSettings.theme === id);
    for (const [b, id] of aiTriggerBtns) b.classList.toggle("selected", appSettings.aiTrigger === id);
    for (const [b, id] of aiToneBtns) b.classList.toggle("selected", appSettings.aiTone === id);
    syncAISettingsUI();
  }
  function ensureSettingsUI() {
    if (settingsBuilt) return;
    settingsBuilt = true;
    const classicSeg = $("classicEngineSeg");
    for (const [id, label] of CLASSIC_ENGINES) {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "seg-btn";
      b.textContent = label;
      b.addEventListener("click", () => {
        if (appSettings.classicEngine === id) return;
        appSettings.classicEngine = id;
        saveSettings();
        syncSettingsUI();
        cancelAI();
        clearTimeout(timer);
        lastKey = "";
        if (input.value.trim()) doRun();
      });
      classicSeg.appendChild(b);
      classicEngineBtns.push([b, id]);
    }
    const seg = $("debounceSeg");
    for (const ms of DEBOUNCE_OPTS) {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "seg-btn";
      b.textContent = `${ms} ms`;
      b.addEventListener("click", () => {
        appSettings.debounce = debounceMs = ms;
        saveSettings();
        syncSettingsUI();
      });
      seg.appendChild(b);
      segBtns.push([b, ms]);
    }
    const grid = $("themeGrid");
    for (const [id, name, c0, c1, c2] of THEMES) {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "theme-opt";
      b.innerHTML = `<span class="swatch"><i style="background:${c0}"></i><i style="background:${c1}"></i><i style="background:${c2}"></i></span><span>${name}</span>`;
      b.addEventListener("click", () => {
        appSettings.theme = id;
        document.documentElement.dataset.theme = id;
        saveSettings();
        syncSettingsUI();
      });
      grid.appendChild(b);
      themeBtns.push([b, id]);
    }
    aiBaseURLGroup = $("aiBaseURLGroup");
    aiBaseURLInput = $("aiBaseURLInput");
    aiBaseURLErr = $("aiBaseURLErr");
    const triggerSeg = $("aiTriggerSeg");
    for (const [id, label] of AI_TRIGGER_OPTS) {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "seg-btn";
      b.textContent = label;
      b.addEventListener("click", () => {
        appSettings.aiTrigger = id;
        saveSettings();
        if (id === "manual" && aiMode === "auto") cancelAI();
        if (id === "auto" && !aiSettings) loadAISettings();
        syncSettingsUI();
      });
      triggerSeg.appendChild(b);
      aiTriggerBtns.push([b, id]);
    }
    const toneSeg = $("aiToneSeg");
    for (const [id, label] of AI_TONE_OPTS) {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "seg-btn";
      b.textContent = label;
      b.addEventListener("click", () => {
        appSettings.aiTone = id;
        saveSettings();
        syncSettingsUI();
      });
      toneSeg.appendChild(b);
      aiToneBtns.push([b, id]);
    }
    aiModelInput = $("aiModelInput");
    aiModelPresets = $("aiModelPresets");
    aiKeyInput = $("aiKeyInput");
    aiKeyClear = $("aiKeyClear");
    const onEnterSave = (withKey) => (e) => {
      if (e.key === "Enter") {
        e.preventDefault();
        saveAIProvider(withKey);
      }
    };
    aiBaseURLInput.addEventListener("input", () => {
      setBaseURLError("");
      const active = aiSettings?.providers?.find((p) => p.id === aiSettings.activeProvider);
      if (active) syncKeyPlaceholder(active, aiBaseURLInput.value);
    });
    aiBaseURLInput.addEventListener("keydown", onEnterSave(false));
    aiBaseURLInput.addEventListener("blur", () => saveAIProvider(false));
    aiModelInput.addEventListener("input", () => syncPresetChipSelection(aiModelInput.value));
    aiModelInput.addEventListener("keydown", onEnterSave(false));
    aiModelInput.addEventListener("blur", () => saveAIProvider(false));
    aiKeyInput.addEventListener("keydown", onEnterSave(true));
    aiKeyInput.addEventListener("blur", () => saveAIProvider(true));
    aiKeyClear.addEventListener("click", async () => {
      if (!aiSettings) return;
      try {
        if (aiPendingSave) await aiPendingSave;
        const mySeq = ++aiSaveSeq;
        const next = await app()?.ClearAIKey(aiSettings.activeProvider);
        if (mySeq !== aiSaveSeq || !next) return;
        aiSettings = next;
        syncAISettingsUI();
      } catch {}
    });
    ensureAIProviderBtns();
    syncSettingsUI();
  }
  const closeSettings = () => {
    if (settings.hidden) return false;
    settings.hidden = true;
    return true;
  };
  async function openSettingsAndFocusKey() {
    ensureSettingsUI();
    settings.hidden = false;
    await loadAISettings();
    setTimeout(() => aiKeyInput?.focus(), 0);
  }
  $("settingsClose").addEventListener("click", closeSettings);
  settings.addEventListener("click", (e) => { if (e.target === settings) closeSettings(); });
  onEvt("open-settings", () => {
    if (settings.hidden) {
      ensureSettingsUI();
      loadAISettings();
    }
    settings.hidden = !settings.hidden;
  });

  // ---- 2nd-layer AI translation (Ctrl+G / sparkle button + optional auto-refine + 429 fallback) ----
  let activeAIGen = 0, aiReqSeq = 0, aiPendingSeq = 0;
  let aiMode = "manual", aiFallbackKey = "", aiFirstDeltaPending = false, aiAutoBaseline = "";
  function cancelAI() {
    aiReqSeq++;
    const hadActive = activeAIGen !== 0 || aiPendingSeq !== 0;
    const restoreAuto = hadActive && aiMode === "auto" && !aiFirstDeltaPending && aiAutoBaseline && !out.classList.contains("error");
    const baseline = aiAutoBaseline;
    aiPendingSeq = 0;
    aiMode = "manual";
    aiFallbackKey = "";
    aiFirstDeltaPending = false;
    aiAutoBaseline = "";
    if (hadActive) {
      activeAIGen = 0;
      aiBtn.classList.remove("loading");
      if (restoreAuto) paintOutput(baseline, false, false);
      if (status.textContent === "AI refining…" || status.textContent === "AI…" || status.textContent.endsWith("limited → AI…")) {
        status.textContent = "";
      }
      Promise.resolve(app()?.CancelAITranslate?.()).catch(() => {});
    }
    aiBtn.classList.remove("active");
  }
  async function maybeTriggerAutoAI(expectedSeq, expectedText, expectedKey) {
    if (appSettings.aiTrigger !== "auto") return;
    if (countWords(expectedText) < AUTO_AI_MIN_WORDS) return;
    const currentKey = () => `${appSettings.classicEngine || "google"}|${fromSel.value}|${toSel.value}|${input.value.trim()}`;
    if (expectedSeq !== seq || currentKey() !== expectedKey) return;
    const startReqSeq = aiReqSeq;
    if (!aiSettings) await loadAISettings();
    if (appSettings.aiTrigger !== "auto") return;
    if (aiReqSeq !== startReqSeq || expectedSeq !== seq || currentKey() !== expectedKey) return;
    if (!canRunConfiguredAI()) return;
    await triggerAITranslate({ mode: "auto", expectedSeq, expectedText, expectedKey });
  }
  async function triggerAITranslate(opts = {}) {
    const mode = opts?.mode || (opts?.fallback ? "fallback" : "manual");
    const isAuto = mode === "auto";
    const isFallback = mode === "fallback";
    const expectedSeq = typeof opts?.expectedSeq === "number" ? opts.expectedSeq : null;
    const expectedText = typeof opts?.expectedText === "string" ? opts.expectedText : null;
    const expectedKey = typeof opts?.expectedKey === "string" ? opts.expectedKey : null;
    const text = input.value.trim();
    if (!text) {
      if (mode === "manual") input.focus();
      return false;
    }
    if (expectedText !== null && text !== expectedText) return false;
    const currentEngine = appSettings.classicEngine || "google";
    if (expectedKey !== null && `${currentEngine}|${fromSel.value}|${toSel.value}|${text}` !== expectedKey) return false;
    const a = app();
    if (!a?.StartAITranslate) return false;
    stopSpeaking();
    if (!isAuto) clearTimeout(timer);
    if (mode === "manual") seq++;
    const mySeq = ++aiReqSeq;
    aiPendingSeq = mySeq;
    aiMode = mode;
    aiFallbackKey = isFallback ? (opts.fallbackKey || "") : "";
    aiFirstDeltaPending = isAuto;
    aiAutoBaseline = isAuto ? out.textContent : "";
    activeAIGen = 0;
    const fromCode = fromSel.value;
    const toCode = toSel.value;
    const sourceName = LANG_MAP.get(fromCode)?.name || "auto-detect";
    const targetName = LANG_MAP.get(toCode)?.name || toCode;
    const classicLabel = CLASSIC_ENGINE_LABELS[appSettings.classicEngine] || "Classic";
    aiBtn.classList.remove("active");
    aiBtn.classList.add("loading");
    status.textContent = isAuto ? "AI refining…" : isFallback ? `${classicLabel} limited → AI…` : "AI…";
    try {
      const gen = await a.StartAITranslate(text, fromCode, sourceName, toCode, targetName, appSettings.aiTone);
      if (
        mySeq !== aiReqSeq ||
        (expectedSeq !== null && expectedSeq !== seq) ||
        (expectedText !== null && input.value.trim() !== expectedText) ||
        (expectedKey !== null && `${appSettings.classicEngine || "google"}|${fromSel.value}|${toSel.value}|${input.value.trim()}` !== expectedKey)
      ) {
        if (mySeq === aiReqSeq) {
          aiPendingSeq = 0;
          aiMode = "manual";
          aiFallbackKey = "";
          aiFirstDeltaPending = false;
          aiAutoBaseline = "";
          aiBtn.classList.remove("loading");
          if (status.textContent === "AI refining…") status.textContent = "";
        }
        if (activeAIGen === 0 && aiPendingSeq === 0) {
          Promise.resolve(a.CancelAITranslate?.()).catch(() => {});
        }
        return false;
      }
      if (aiPendingSeq === mySeq) {
        aiPendingSeq = 0;
        activeAIGen = gen;
      }
      return true;
    } catch (err) {
      if (mySeq !== aiReqSeq || (expectedSeq !== null && expectedSeq !== seq)) return false;
      aiPendingSeq = 0;
      aiMode = "manual";
      aiFallbackKey = "";
      aiFirstDeltaPending = false;
      aiAutoBaseline = "";
      aiBtn.classList.remove("loading");
      const msg = err instanceof Error ? err.message : String(err ?? "");
      if (isAuto) {
        if (status.textContent === "AI refining…") status.textContent = "";
        return false;
      }
      if (msg.includes("NO_API_KEY")) {
        if (isFallback) return false;
        status.textContent = "Set API key in Settings";
        openSettingsAndFocusKey();
        return false;
      }
      if (isFallback) return false;
      status.textContent = "";
      paintOutput(msg || "AI translation failed", true, false);
      return false;
    }
  }
  aiBtn.addEventListener("click", () => { triggerAITranslate(); });
  onEvt("ai-start", (ev) => {
    if (!ev) return;
    if (aiPendingSeq !== 0 && activeAIGen === 0) {
      activeAIGen = ev.gen;
      aiPendingSeq = 0;
    }
    if (ev.gen !== activeAIGen) return;
    const classicLabel = CLASSIC_ENGINE_LABELS[appSettings.classicEngine] || "Classic";
    aiBtn.classList.add("loading");
    status.textContent = aiMode === "auto" ? "AI refining…" : aiMode === "fallback" ? `${classicLabel} limited → AI…` : "AI…";
    if (!ev.cached && aiMode !== "auto") paintOutput("", false, false);
  });
  onEvt("ai-delta", (ev) => {
    if (!ev || ev.gen !== activeAIGen) return;
    const delta = ev.text || "";
    if (!delta) return;
    if (aiFirstDeltaPending) {
      aiFirstDeltaPending = false;
      paintOutput(delta, false, false);
      return;
    }
    out.classList.remove("placeholder", "error");
    out.textContent += delta;
  });
  onEvt("ai-replace", (ev) => {
    if (!ev || ev.gen !== activeAIGen) return;
    const replacement = ev.text || "";
    if (!replacement && aiMode === "auto") {
      aiFirstDeltaPending = true;
      return;
    }
    aiFirstDeltaPending = false;
    paintOutput(replacement, false, false);
  });
  onEvt("ai-done", (ev) => {
    if (!ev || ev.gen !== activeAIGen) return;
    activeAIGen = 0;
    const mode = aiMode;
    if (mode === "fallback" && aiFallbackKey) lastKey = aiFallbackKey;
    aiMode = "manual";
    aiFallbackKey = "";
    aiFirstDeltaPending = false;
    aiAutoBaseline = "";
    paintOutput(ev.text || "", false, false);
    aiBtn.classList.remove("loading");
    aiBtn.classList.add("active");
    const prefix = mode === "fallback" ? "AI fallback" : "AI";
    status.textContent = ev.cached ? `${prefix} · cached` : `${prefix} · ${ev.ms}ms`;
  });
  onEvt("ai-error", (ev) => {
    if (!ev || ev.gen !== activeAIGen) return;
    activeAIGen = 0;
    const wasAuto = aiMode === "auto";
    const restoreAuto = wasAuto && !aiFirstDeltaPending && aiAutoBaseline;
    const baseline = aiAutoBaseline;
    aiMode = "manual";
    aiFallbackKey = "";
    aiFirstDeltaPending = false;
    aiAutoBaseline = "";
    aiBtn.classList.remove("loading");
    status.textContent = "";
    if (wasAuto) {
      if (restoreAuto) paintOutput(baseline, false, false);
      return;
    }
    paintOutput(ev.message || "AI translation failed", true, false);
  });

  // ---- TTS (Go WinHTTP bridge -> blob MP3 + prefetched next chunk, lazy local fallback) ----
  const speechAvail = "speechSynthesis" in window;
  let speakingBtn = null, currentAudio = null, currentAudioUrl = null, speechToken = 0, voices = null;
  const pendingTtsUrls = new Set();

  const ttsLang = (c) => (!c ? null : c === "en" ? "en-US" : c === "pt" ? "pt-BR" : c.includes("-") ? c : `${c}-${c.toUpperCase()}`);
  const revokeUrl = (u) => { try { URL.revokeObjectURL(u); } catch {} };

  function pickVoice(lang) {
    if (!voices) {
      voices = window.speechSynthesis.getVoices() || [];
      window.speechSynthesis.onvoiceschanged = () => { voices = window.speechSynthesis.getVoices() || []; };
    }
    const l = lang.toLowerCase(), base = l.split("-")[0];
    return (
      voices.find((v) => v.lang.replace("_", "-").toLowerCase() === l) ||
      voices.find((v) => v.lang.replace("_", "-").toLowerCase().startsWith(base)) ||
      null
    );
  }

  function setSpeakingUI(btn) {
    speakingBtn = btn;
    speakInBtn.classList.toggle("speaking", speakInBtn === btn);
    speakOutBtn.classList.toggle("speaking", speakOutBtn === btn);
  }

  function ttsChunk(text) {
    const chunks = [];
    let rest = text.trim();
    while (rest.length > 190) {
      let cut = rest.lastIndexOf(" ", 190);
      if (cut < 80) cut = 190;
      chunks.push(rest.slice(0, cut));
      rest = rest.slice(cut).trimStart();
    }
    if (rest) chunks.push(rest);
    return chunks;
  }

  function stopSpeaking() {
    speechToken++;
    for (const u of pendingTtsUrls) revokeUrl(u);
    pendingTtsUrls.clear();
    if (currentAudio) {
      const a = currentAudio;
      currentAudio = null;
      a.onended = a.onerror = null;
      a.pause();
      a.removeAttribute("src");
    }
    if (currentAudioUrl) {
      revokeUrl(currentAudioUrl);
      currentAudioUrl = null;
    }
    if (speechAvail) window.speechSynthesis.cancel();
    setSpeakingUI(null);
  }

  function speakLocal(text, langCode) {
    if (!speechAvail) return setSpeakingUI(null);
    const u = new SpeechSynthesisUtterance(text);
    const lang = ttsLang(langCode);
    if (lang) {
      u.lang = lang;
      const v = pickVoice(lang);
      if (v) u.voice = v;
    }
    u.onend = u.onerror = () => setSpeakingUI(null);
    window.speechSynthesis.speak(u);
  }

  async function ttsChunkUrl(text, lang) {
    const myToken = speechToken;
    const a = app();
    if (!a) throw new Error("no bridge");
    const bin = atob(await a.SpeakTTS(text, lang));
    const bytes = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
    const url = URL.createObjectURL(new Blob([bytes], { type: "audio/mpeg" }));
    if (myToken !== speechToken) { revokeUrl(url); return url; }
    pendingTtsUrls.add(url);
    return url;
  }

  function playBlob(url) {
    return new Promise((resolve) => {
      const a = new Audio(url);
      currentAudio = a;
      currentAudioUrl = url;
      pendingTtsUrls.delete(url);
      const done = () => {
        if (currentAudio === a) {
          currentAudio = null;
          revokeUrl(url);
          if (currentAudioUrl === url) currentAudioUrl = null;
        }
        resolve();
      };
      a.onended = a.onerror = done;
      a.play().catch(done);
    });
  }

  async function speakChunks(texts, lang) {
    const token = speechToken;
    let next = ttsChunkUrl(texts[0], lang);
    for (let i = 0; i < texts.length; i++) {
      let blobUrl = null;
      try { blobUrl = await next; } catch {}
      if (token !== speechToken) {
        if (blobUrl) { pendingTtsUrls.delete(blobUrl); revokeUrl(blobUrl); }
        return;
      }
      if (!blobUrl) {
        status.textContent = "Google TTS unavailable — using local voice";
        setTimeout(() => { if (status.textContent.startsWith("Google TTS")) status.textContent = ""; }, 4000);
        return speakLocal(texts.slice(i).join(" "), lang);
      }
      const prefetch = i + 1 < texts.length ? ttsChunkUrl(texts[i + 1], lang) : null;
      next = prefetch;
      await playBlob(blobUrl);
      if (token !== speechToken) {
        revokeUrl(blobUrl);
        prefetch?.then((u) => { if (token !== speechToken && u) { pendingTtsUrls.delete(u); revokeUrl(u); } }).catch(() => {});
        return;
      }
    }
    setSpeakingUI(null);
  }

  function speak(text, langCode, btn) {
    if (!text) return;
    if (speakingBtn === btn) return stopSpeaking();
    stopSpeaking();
    setSpeakingUI(btn);
    if (!langCode) return speakLocal(text, null);
    speakChunks(ttsChunk(text), langCode);
  }

  speakInBtn.addEventListener("click", () => {
    speak(input.value.trim(), fromSel.value === "auto" ? lastDetected : fromSel.value, speakInBtn);
  });
  speakOutBtn.addEventListener("click", () => {
    const t = out.textContent;
    if (t && !out.classList.contains("placeholder") && !out.classList.contains("error")) speak(t, toSel.value, speakOutBtn);
  });

  // ---- Hotkey events ----
  onEvt("hotkey-pressed", () => {
    cancelAI();
    stopSpeaking();
    status.textContent = "Reading selection…";
    input.focus();
  });
  onEvt("prefill", (t) => {
    const sel = (t || "").trim();
    if (sel && sel !== input.value) {
      input.value = sel;
      updateSpellcheck();
      schedule();
    }
    status.textContent = "";
    updateCount();
    input.focus();
  });

  updateCount();
  updateSpellcheck();
  if (appSettings.aiTrigger === "auto") loadAISettings();
})();
