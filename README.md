<div align="center">

<img src="assets/logo.png" width="84" alt="translate-wails logo">

<h1>translate-wails</h1>

<p><strong>Press <code>Win+T</code> for instant translations. Press <code>Ctrl+G</code> for AI idioms.</strong></p>

[![Windows](https://img.shields.io/badge/Windows-10%20%7C%2011-0078D6?logo=windows&logoColor=white)](https://www.microsoft.com/windows)
[![Go](https://img.shields.io/badge/Go-1.25-00ADD8?logo=go&logoColor=white)](go.mod)
[![Wails](https://img.shields.io/badge/Wails-v2.15-DF0000)](https://wails.io)
[![API Key](https://img.shields.io/badge/API_key-optional-2ea44f)](#privacy)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

</div>

A minimal, CGO-free Windows translator built with Go and Wails v2 (~11.4 MB single portable `.exe`). Select text anywhere, press `Win+T`, and get an instant keyless lookup (~89 ms warm). When classic NMT mangles an idiom or slang, press `Ctrl+G` to stream an idiomatic AI translation on demand.

<p align="center">
  <img src="assets/demo.gif" alt="translate-wails Win+T classic to Ctrl+G AI streaming demo" width="760">
</p>

## Quick Start

**Download:** Grab `translate-wails.exe` from [Releases](https://github.com/muradcift/translate-wails/releases/latest) and run it (Windows 10/11 64-bit + WebView2; no installer). It starts hidden in the background — press `Win+T` to open.

**Build from source** *(Go 1.25+, Node.js/npm, Wails v2.15 — no CGO/gcc required)*:

```bash
git clone https://github.com/muradcift/translate-wails.git
cd translate-wails
go install github.com/wailsapp/wails/v2/cmd/wails@v2.15.0
wails build
```

Output: `build/bin/translate-wails.exe` (use `wails dev` for hot reload; plain `go build` does not build the Vite frontend).

## Hotkeys

| Shortcut | Scope | Action |
|---|---|---|
| `Win+T` | Global | Capture current selection (via `Ctrl+C` + clipboard restore) and translate immediately. |
| `Ctrl+G` | App focused | Stream an on-demand AI translation into the output pane (same as clicking `✨`). |
| `Win+,` | App focused | Toggle Settings overlay. |
| `Esc` | App focused | Close overlay / stop speech / hide window. *(To quit: `Win+T` then `Alt+F4`.)* |

## Features

- **Instant classic lookups:** Pooled WinHTTP/SChannel client with selectable keyless engines (**Google** default or **Yandex**), automatic classic-to-classic fallback on rate limits or errors, and no account or key required. Long texts split at sentence boundaries (1,200-rune chunks, 3× parallel, up to 72,000 runes).
- **On-demand or progressive AI layer (`Ctrl+G` / `✨`):** SSE streaming via **Google AI Studio** (`gemini-3.1-flash-lite`), **OpenRouter** (`mistralai/mistral-small-2603` with latency routing), **Groq** (`openai/gpt-oss-120b`), or a **Custom** OpenAI-compatible endpoint (local Ollama / llama.cpp keyless on loopback, or remote gateways), with optional progressive auto-refine for inputs ≥ 3 words and 4 tone presets (`Natural`, `Casual`, `Formal`, `Literal`). Also engages automatically as a fallback if all classic engines return `429` while an AI endpoint is ready.
- **194 languages + smart defaults:** Auto-detects source language, initializes target language from your OS locale on first run, remembers your language pair across restarts, and supports language-aware swap (`⇅`).
- **Read aloud & caching:** Built-in TTS on both panes (Google TTS + local `speechSynthesis` fallback) and separate LRU caches for classic and AI results.
- **Minimal frameless UI:** 760×500 rounded Windows 11 window, no tray icon or taskbar clutter, 7 themes (Default, Tokyo Night, Catppuccin, Dracula, Nord, Gruvbox, One Dark).

## Settings (`Win+,`)

| Setting | Options | Default |
|---|---|---|
| Classic Engine | Google · Yandex | `Google` |
| Debounce | 150 / 300 / 500 / 800 ms | `300 ms` |
| Theme | 7 built-in dark themes | `Default` |
| AI Provider | AI Studio · OpenRouter · Groq · Custom | `AI Studio` |
| Base URL | Custom OpenAI-compatible endpoint *(shown for Custom)* | `http://localhost:11434/v1` |
| Model | Quick-pick presets + editable model ID (saved per provider) | `gemini-3.1-flash-lite` / `mistralai/mistral-small-2603` / `openai/gpt-oss-120b` / `translategemma:12b` |
| API Key | Optional key (saved per provider; optional on loopback Custom URLs) | *(empty — classic works keyless)* |
| AI Trigger | Manual (`Ctrl+G`) · Auto (≥3 words) | `Manual (Ctrl+G)` |
| AI Tone | Natural · Casual · Formal · Literal | `Natural` |

UI preferences and your selected language pair persist in `localStorage`. AI keys live locally in `%APPDATA%\translate-wails\config.json` (`0600`), never in `localStorage` or logs.

## Privacy

- No telemetry, analytics, accounts, or update checks.
- Clipboard is read only during `Win+T` and restored immediately (non-text clipboard formats may be dropped).
- Only contacts `translate.googleapis.com` by default (or `browser.translate.yandex.net` when Yandex is selected or engaged as classic fallback); your chosen AI endpoint (`generativelanguage.googleapis.com`, `openrouter.ai`, `api.groq.com`, or your configured Custom URL) is called only on `Ctrl+G` / `✨`, when **AI Trigger** is set to `Auto (≥3 words)` with a ready endpoint, or on a classic `429` fallback when configured.

<details>
<summary><strong>Under the hood, performance & troubleshooting</strong></summary>

### Architecture & Performance
- **CGO-free Win32 integration:** Uses a low-level keyboard hook (`golang.org/x/sys/windows`) because Windows reserves `Win+T` from `RegisterHotKey`; copies selection before foregrounding the window (1.2 s deadline).
- **Transport & retries:** Pooled WinHTTP/SChannel for classic translation/TTS (switches GET→POST above 1,800 bytes, shared `429` cooldown); dedicated HTTP/2 keep-alive `net/http` client for AI SSE streaming with instant `context.Cancel` on edits/`Esc`, plus deterministic post-checks (artifact stripping, stray foreign-script & echo single retry).
- **Benchmarks:** First-chunk-then-parallel chunking cut 5-chunk translation from **3,999 ms → 384 ms (10.4×)**. Full notes in [PERFORMANCE-NOTES.md](PERFORMANCE-NOTES.md).

### Troubleshooting & Limitations
- **SmartScreen warning:** Binary is unsigned — click *More info → Run anyway* or build from source.
- **Blank window:** Install the Microsoft Edge WebView2 Runtime (preinstalled on Windows 11).
- **`Win+T` takeover:** While running, `Win+T` is captured globally; closing the app (`Alt+F4`) restores Windows taskbar cycling.
- **Unofficial endpoint:** Keyless Google Translate may rate-limit or change without notice; not affiliated with Google, OpenRouter, or Groq. Provided as-is.

### Contributing
```bash
go vet ./... && go test ./... && wails dev
```
Keep dependencies CGO-free and the hotkey capture clipboard-based.

</details>

## License

MIT — see [LICENSE](LICENSE).
