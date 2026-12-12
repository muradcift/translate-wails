import "./style.css";
import { LANGUAGES, LANG_MAP } from "./languages.js";
import { EventsOn, WindowHide } from "../wailsjs/runtime/runtime.js";

(() => {
  const $ = (id) => document.getElementById(id);
  const app = () => window.go?.main?.App;
  const onEvt = (name, cb) => window.runtime && EventsOn(name, cb);

  const input = $("in"), out = $("out"), count = $("count"), status = $("status");
  const speakInBtn = $("speakIn"), speakOutBtn = $("speakOut"), settings = $("settings");

  // Esc order: settings -> language dropdown -> hide window.
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape") return;
    if (closeSettings() || closeOpenDropdown()) return;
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

  function buildDropdown(btnId, listId, labelId, items, initial) {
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
        closeOpenDropdown();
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

  const fromSel = buildDropdown("fromBtn", "fromList", "fromLabel", LANGUAGES, "auto");
  const toSel = buildDropdown("toBtn", "toList", "toLabel", LANGUAGES.slice(1), "tr");

  $("swap").addEventListener("click", () => {
    const from = fromSel.value === "auto" ? lastDetected : fromSel.value;
    if (!from) return;
    fromSel.set(toSel.value);
    toSel.set(from);
    updateSpellcheck();
    if (out.textContent && !out.classList.contains("placeholder") && !out.classList.contains("error")) {
      input.value = out.textContent;
      paintOutput("Translation will appear here…", false, true);
    }
    schedule();
  });

  // ---- Debounced translation + true LRU cache + adaptive 429 throttle ----
  let timer = null, seq = 0, debounceMs = 300, lastKey = "", lastCallAt = 0;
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

  function updateCount() {
    const compute = () => {
      const v = input.value;
      let words = 0, inWord = false;
      for (let i = 0; i < v.length; i++) {
        const c = v.charCodeAt(i);
        if (c === 32 || (c >= 9 && c <= 13)) inWord = false;
        else if (!inWord) { inWord = true; words++; }
      }
      const next = `${words} Words • ${v.length} Characters`;
      if (count.textContent !== next) count.textContent = next;
    };
    if (typeof requestAnimationFrame !== "function") return compute();
    if (countRaf) return;
    countRaf = requestAnimationFrame(() => { countRaf = 0; compute(); });
  }

  async function doRun(retry = 0, seqId = null) {
    stopSpeaking();
    const text = input.value.trim();
    updateCount();
    if (!text) {
      paintOutput("Translation will appear here…", false, true);
      status.textContent = "";
      return;
    }
    const key = `${fromSel.value}|${toSel.value}|${text}`;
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
      const r = await app().TranslateText(text, fromSel.value, toSel.value);
      if (seqId !== seq) return;
      paintOutput(r.translatedText, false, false);
      status.textContent = "";
      lastKey = key;
      if (r.detectedSource && r.detectedSource !== lastDetected) {
        lastDetected = r.detectedSource;
        updateSpellcheck();
      }
      if (translationCache.has(key)) translationCache.delete(key);
      else if (translationCache.size >= 40) translationCache.delete(translationCache.keys().next().value);
      translationCache.set(key, { translatedText: r.translatedText, detectedSource: r.detectedSource });
      if (backoffRemaining > 0) {
        backoffRemaining--;
        minInterval = backoffRemaining > 0 ? 600 : 250;
      }
    } catch (err) {
      if (seqId !== seq) return;
      const msg = err instanceof Error ? err.message : String(err ?? "");
      if (err?.code === "RATE_LIMIT" || /Rate limited/i.test(msg)) {
        minInterval = 1200;
        backoffRemaining = 4;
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
    updateSpellcheck();
    updateCount();
    schedule();
  });

  $("copybtn").addEventListener("click", () => {
    const t = out.textContent;
    if (t && !out.classList.contains("placeholder")) Promise.resolve(app()?.CopyText(t)).catch(() => {});
  });

  // ---- Lazy settings panel (built once on first Win+, open) ----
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
  let appSettings = { debounce: 300, theme: "default" };
  try {
    const raw = JSON.parse(localStorage.getItem("settings") || "{}");
    if (DEBOUNCE_OPTS.includes(raw.debounce)) appSettings.debounce = raw.debounce;
    if (THEMES.some((t) => t[0] === raw.theme)) appSettings.theme = raw.theme;
  } catch {}
  debounceMs = appSettings.debounce;
  document.documentElement.dataset.theme = appSettings.theme;

  const saveSettings = () => { try { localStorage.setItem("settings", JSON.stringify(appSettings)); } catch {} };
  let settingsBuilt = false, segBtns = [], themeBtns = [];
  function syncSettingsUI() {
    for (const [b, ms] of segBtns) b.classList.toggle("selected", appSettings.debounce === ms);
    for (const [b, id] of themeBtns) b.classList.toggle("selected", appSettings.theme === id);
  }
  function ensureSettingsUI() {
    if (settingsBuilt) return;
    settingsBuilt = true;
    const seg = $("debounceSeg");
    for (const ms of DEBOUNCE_OPTS) {
      const b = document.createElement("button");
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
    syncSettingsUI();
  }
  const closeSettings = () => {
    if (settings.hidden) return false;
    settings.hidden = true;
    return true;
  };
  $("settingsClose").addEventListener("click", closeSettings);
  settings.addEventListener("click", (e) => { if (e.target === settings) closeSettings(); });
  onEvt("open-settings", () => {
    if (settings.hidden) ensureSettingsUI();
    settings.hidden = !settings.hidden;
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
})();
