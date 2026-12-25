package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAIConfigRoundtrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "translate-wails", "config.json")

	// Missing file returns defaults.
	def := loadAIConfigFrom(path)
	if def.ActiveProvider != aiProviderAIStudio {
		t.Fatalf("expected default provider %q, got %q", aiProviderAIStudio, def.ActiveProvider)
	}
	if def.Providers[aiProviderAIStudio].Model != "gemini-3.1-flash-lite" {
		t.Fatalf("unexpected default gemini model: %q", def.Providers[aiProviderAIStudio].Model)
	}
	if def.Providers[aiProviderOpenRouter].Model != "mistralai/mistral-small-2603" {
		t.Fatalf("unexpected default openrouter model: %q", def.Providers[aiProviderOpenRouter].Model)
	}
	if def.Providers[aiProviderGroq].Model != "openai/gpt-oss-120b" {
		t.Fatalf("unexpected default groq model: %q", def.Providers[aiProviderGroq].Model)
	}
	if def.Providers[aiProviderCustom].Model != "translategemma:12b" {
		t.Fatalf("unexpected default custom model: %q", def.Providers[aiProviderCustom].Model)
	}
	if def.Providers[aiProviderCustom].BaseURL != aiDefaultCustomBaseURL {
		t.Fatalf("unexpected default custom baseURL: %q", def.Providers[aiProviderCustom].BaseURL)
	}

	// Save custom per-provider keys & models and ensure switching doesn't drop others.
	cfg := defaultAIConfig()
	cfg.ActiveProvider = aiProviderOpenRouter
	cfg.Providers[aiProviderAIStudio] = aiProviderConfig{Model: "gemini-2.5-flash", APIKey: "gem-key-1234"}
	cfg.Providers[aiProviderOpenRouter] = aiProviderConfig{Model: "custom/model", APIKey: "or-key-5678"}
	cfg.Providers[aiProviderGroq] = aiProviderConfig{Model: "", APIKey: "groq-key-9999"} // blank model normalizes to default
	cfg.Providers[aiProviderCustom] = aiProviderConfig{Model: "gemma4:26b", BaseURL: "http://127.0.0.1:8080/v1/"}

	if err := saveAIConfigTo(path, cfg); err != nil {
		t.Fatalf("saveAIConfigTo failed: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("config file missing after save: %v", err)
	}

	got := loadAIConfigFrom(path)
	if got.ActiveProvider != aiProviderOpenRouter {
		t.Fatalf("expected active %q, got %q", aiProviderOpenRouter, got.ActiveProvider)
	}
	if got.Providers[aiProviderAIStudio].APIKey != "gem-key-1234" || got.Providers[aiProviderAIStudio].Model != "gemini-2.5-flash" {
		t.Fatalf("aistudio config mismatch: %+v", got.Providers[aiProviderAIStudio])
	}
	if got.Providers[aiProviderOpenRouter].APIKey != "or-key-5678" || got.Providers[aiProviderOpenRouter].Model != "custom/model" {
		t.Fatalf("openrouter config mismatch: %+v", got.Providers[aiProviderOpenRouter])
	}
	if got.Providers[aiProviderGroq].APIKey != "groq-key-9999" || got.Providers[aiProviderGroq].Model != "openai/gpt-oss-120b" {
		t.Fatalf("groq config mismatch: %+v", got.Providers[aiProviderGroq])
	}
	if got.Providers[aiProviderCustom].Model != "gemma4:26b" || got.Providers[aiProviderCustom].BaseURL != "http://127.0.0.1:8080/v1" || got.Providers[aiProviderCustom].APIKey != "" {
		t.Fatalf("custom config mismatch: %+v", got.Providers[aiProviderCustom])
	}

	// Settings view masks raw keys and exposes custom baseURL.
	view := buildAISettingsView(got)
	for _, p := range view.Providers {
		if p.ID == aiProviderCustom {
			if p.HasKey || p.KeyMask != "" {
				t.Fatalf("expected custom keyless status, got HasKey=%v KeyMask=%q", p.HasKey, p.KeyMask)
			}
			if p.BaseURL != "http://127.0.0.1:8080/v1" || p.DefaultBaseURL != aiDefaultCustomBaseURL {
				t.Fatalf("unexpected custom baseURL fields: %+v", p)
			}
			continue
		}
		if !p.HasKey {
			t.Fatalf("expected provider %s HasKey=true", p.ID)
		}
		if p.KeyMask == "" || p.KeyMask == got.Providers[p.ID].APIKey {
			t.Fatalf("provider %s key not properly masked: %q", p.ID, p.KeyMask)
		}
	}
}

func TestParseGeminiSSELine(t *testing.T) {
	// Thought part is skipped; normal text is emitted.
	line := `data: {"candidates":[{"content":{"parts":[{"text":"hmm thinking","thought":true},{"text":"Merhaba"}]}}]}`
	delta, done, err := parseGeminiSSELine(line)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if done {
		t.Fatalf("expected done=false")
	}
	if delta != "Merhaba" {
		t.Fatalf("expected %q, got %q", "Merhaba", delta)
	}

	// Thought-only chunk yields empty delta.
	thoughtOnly := `data: {"candidates":[{"content":{"parts":[{"text":"internal reasoning","thought":true}]}}]}`
	delta, done, err = parseGeminiSSELine(thoughtOnly)
	if err != nil || done || delta != "" {
		t.Fatalf("expected empty delta for thought-only chunk, got delta=%q done=%v err=%v", delta, done, err)
	}

	// [DONE] terminates stream.
	delta, done, err = parseGeminiSSELine("data: [DONE]")
	if err != nil || !done || delta != "" {
		t.Fatalf("expected done=true for [DONE], got delta=%q done=%v err=%v", delta, done, err)
	}

	// Empty and comment lines are ignored cleanly.
	if delta, done, err := parseGeminiSSELine(": keep-alive"); err != nil || done || delta != "" {
		t.Fatalf("expected comment line ignored")
	}
}

func TestParseOpenAISSELine(t *testing.T) {
	// Reasoning field is skipped; delta.content is emitted.
	line := `data: {"choices":[{"delta":{"reasoning":"internal plan","content":"Kesinlikle"}}]}`
	delta, done, err := parseOpenAISSELine(line)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if done {
		t.Fatalf("expected done=false")
	}
	if delta != "Kesinlikle" {
		t.Fatalf("expected %q, got %q", "Kesinlikle", delta)
	}

	// Reasoning-only chunk yields empty delta.
	reasoningOnly := `data: {"choices":[{"delta":{"reasoning":"thinking...","reasoning_content":"more thinking"}}]}`
	delta, done, err = parseOpenAISSELine(reasoningOnly)
	if err != nil || done || delta != "" {
		t.Fatalf("expected empty delta for reasoning-only chunk, got delta=%q done=%v err=%v", delta, done, err)
	}

	// [DONE] terminates stream.
	delta, done, err = parseOpenAISSELine("data: [DONE]")
	if err != nil || !done || delta != "" {
		t.Fatalf("expected done=true for [DONE], got delta=%q done=%v err=%v", delta, done, err)
	}
}

func TestStrayScriptAndEchoDetection(t *testing.T) {
	// Thai character leak inside Turkish output ("Kesินlikle").
	if bad, r := detectStrayScript("Definitely", "Kesินlikle", "tr"); !bad {
		t.Fatalf("expected stray Thai script detection for Kesินlikle")
	} else if r == 0 {
		t.Fatalf("expected non-zero stray rune")
	}

	// Normal Turkish output is clean.
	if bad, _ := detectStrayScript("Definitely, thanks a lot!", "Kesinlikle, çok teşekkürler!", "tr"); bad {
		t.Fatalf("did not expect stray script for valid Turkish")
	}

	// If source actually contained the script, allow it to pass through.
	if bad, _ := detectStrayScript("Word ไทย test", "Kelime ไทย testi", "tr"); bad {
		t.Fatalf("did not expect stray script when source already contained Thai")
	}

	// Echo detection on non-trivial source across different languages.
	if !detectEcho("This is a long enough sentence to detect echo.", "This is a long enough sentence to detect echo.", "en", "tr") {
		t.Fatalf("expected echo detection to trigger")
	}
	if detectEcho("Short text", "Short text", "en", "tr") {
		t.Fatalf("did not expect echo detection for short text (<12 chars)")
	}
	if detectEcho("This is a long enough sentence.", "This is a long enough sentence.", "en", "en") {
		t.Fatalf("did not expect echo detection when source == target")
	}

	// Strip accidental wrapping quotes & fences.
	if got := stripWrappingArtifacts("Hello", `"Merhaba"`); got != "Merhaba" {
		t.Fatalf("expected quotes stripped, got %q", got)
	}
	if got := stripWrappingArtifacts(`"Hello"`, `"Merhaba"`); got != `"Merhaba"` {
		t.Fatalf("expected source-matched quotes preserved, got %q", got)
	}
	if got := stripWrappingArtifacts("Hello", "```\nMerhaba\n```"); got != "Merhaba" {
		t.Fatalf("expected code fences stripped, got %q", got)
	}
}

func TestBuildAISystemPromptTones(t *testing.T) {
	natural := buildAISystemPrompt("English", "Turkish", aiToneNatural)
	casual := buildAISystemPrompt("English", "Turkish", aiToneCasual)
	formal := buildAISystemPrompt("English", "Turkish", aiToneFormal)
	literal := buildAISystemPrompt("English", "Turkish", aiToneLiteral)

	cases := []struct {
		name     string
		prompt   string
		mustHave []string
	}{
		{
			name:     "natural",
			prompt:   natural,
			mustHave: []string{"naturally and idiomatically into Turkish", "source: English", "choose natural", "Output ONLY the translation"},
		},
		{
			name:     "casual",
			prompt:   casual,
			mustHave: []string{"casual, conversational Turkish", "relaxed, friendly, everyday", `"sen"`, "Output ONLY the translation"},
		},
		{
			name:     "formal",
			prompt:   formal,
			mustHave: []string{"formal, polished Turkish", "polite, professional register", `"siz"`, "avoiding slang", "Output ONLY the translation"},
		},
		{
			name:     "literal",
			prompt:   literal,
			mustHave: []string{"closely and faithfully into Turkish", "original phrasing", "sentence structure", "literal rendering", "Output ONLY the translation"},
		},
	}

	seen := make(map[string]string, len(cases))
	for _, tc := range cases {
		for _, sub := range tc.mustHave {
			if !strings.Contains(tc.prompt, sub) {
				t.Errorf("tone %q prompt missing %q:\n%s", tc.name, sub, tc.prompt)
			}
		}
		if prev, dup := seen[tc.prompt]; dup {
			t.Errorf("tone %q prompt collided with %q", tc.name, prev)
		}
		seen[tc.prompt] = tc.name
	}

	// Normalization & defaults.
	if got := buildAISystemPrompt("Detect language", "", ""); got != buildAISystemPrompt("auto-detect", "Turkish", aiToneNatural) {
		t.Fatalf("expected empty/Detect language defaults to match natural Turkish prompt")
	}
	if got := buildAISystemPrompt("English", "Turkish", "unknown-tone"); got != natural {
		t.Fatalf("expected unknown tone to normalize to natural")
	}
	if got := buildAISystemPrompt("English", "Turkish", "  FORMAL "); got != formal {
		t.Fatalf("expected whitespace/case-insensitive formal tone to normalize to formal")
	}
}

func TestAILRUCacheHit(t *testing.T) {
	cache := newLRUCache[aiCacheKey, string](8, 64*1024)
	k1 := aiCacheKey{provider: aiProviderAIStudio, model: "gemini-3.1-flash-lite", from: "en", to: "tr", tone: aiToneNatural, text: "Break a leg!"}
	k2 := aiCacheKey{provider: aiProviderGroq, model: "openai/gpt-oss-120b", from: "en", to: "tr", tone: aiToneNatural, text: "Break a leg!"}
	k3 := aiCacheKey{provider: aiProviderCustom, baseURL: "http://localhost:11434/v1", model: "translategemma:12b", from: "en", to: "tr", tone: aiToneNatural, text: "Break a leg!"}
	k4 := aiCacheKey{provider: aiProviderCustom, baseURL: "http://localhost:8080/v1", model: "translategemma:12b", from: "en", to: "tr", tone: aiToneNatural, text: "Break a leg!"}

	if _, ok := cache.get(k1); ok {
		t.Fatalf("expected cache miss before put")
	}
	cache.put(k1, "Bol şans!", 64)
	cache.put(k3, "İyi şanslar!", 64)

	got, ok := cache.get(k1)
	if !ok || got != "Bol şans!" {
		t.Fatalf("expected cache hit with %q, got %q (ok=%v)", "Bol şans!", got, ok)
	}
	if _, ok := cache.get(k2); ok {
		t.Fatalf("expected cache miss for different provider/model key")
	}
	if _, ok := cache.get(k4); ok {
		t.Fatalf("expected cache miss for different custom baseURL")
	}
}

func TestAIConfigBackwardsCompat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	legacyJSON := `{
  "activeProvider": "groq",
  "providers": {
    "aistudio": {"model": "gemini-2.5-flash-lite", "apiKey": "legacy-gem"},
    "openrouter": {"model": "google/gemini-3.1-flash-lite", "apiKey": "legacy-or"},
    "groq": {"model": "qwen/qwen3.8-27b", "apiKey": "legacy-groq"}
  }
}`
	if err := os.WriteFile(path, []byte(legacyJSON), 0o600); err != nil {
		t.Fatalf("write legacy config failed: %v", err)
	}

	got := loadAIConfigFrom(path)
	if got.ActiveProvider != aiProviderGroq {
		t.Fatalf("expected activeProvider %q, got %q", aiProviderGroq, got.ActiveProvider)
	}
	if got.Providers[aiProviderAIStudio].APIKey != "legacy-gem" || got.Providers[aiProviderAIStudio].Model != "gemini-2.5-flash-lite" {
		t.Fatalf("legacy aistudio lost: %+v", got.Providers[aiProviderAIStudio])
	}
	if got.Providers[aiProviderOpenRouter].APIKey != "legacy-or" || got.Providers[aiProviderOpenRouter].Model != "google/gemini-3.1-flash-lite" {
		t.Fatalf("legacy openrouter lost: %+v", got.Providers[aiProviderOpenRouter])
	}
	if got.Providers[aiProviderGroq].APIKey != "legacy-groq" || got.Providers[aiProviderGroq].Model != "qwen/qwen3.8-27b" {
		t.Fatalf("legacy groq lost: %+v", got.Providers[aiProviderGroq])
	}
	custom := got.Providers[aiProviderCustom]
	if custom.Model != "translategemma:12b" || custom.BaseURL != aiDefaultCustomBaseURL || custom.APIKey != "" {
		t.Fatalf("expected default custom provider hydrated, got %+v", custom)
	}
}

func TestCustomURLNormalization(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"http://localhost:11434/v1", "http://localhost:11434/v1/chat/completions", false},
		{"http://localhost:11434/v1/", "http://localhost:11434/v1/chat/completions", false},
		{"  http://localhost:11434/v1///  ", "http://localhost:11434/v1/chat/completions", false},
		{"http://localhost:11434/v1/chat/completions", "http://localhost:11434/v1/chat/completions", false},
		{"http://localhost:11434/v1/chat/completions/", "http://localhost:11434/v1/chat/completions", false},
		{"https://api.z.ai/v1/CHAT/COMPLETIONS/", "https://api.z.ai/v1/CHAT/COMPLETIONS", false},
		{"https://api.cloudflare.com/client/v4/accounts/abc/ai/v1", "https://api.cloudflare.com/client/v4/accounts/abc/ai/v1/chat/completions", false},
		{"http://127.0.0.1:8080", "http://127.0.0.1:8080/chat/completions", false},
		{"http://[::1]:11434/v1/", "http://[::1]:11434/v1/chat/completions", false},
		{"https://gateway.example.com/v1/?api-version=2024-06-01", "https://gateway.example.com/v1/chat/completions?api-version=2024-06-01", false},
		{"", "", true},
		{"localhost:11434/v1", "", true},
		{"ftp://localhost:11434/v1", "", true},
		{"http://", "", true},
	}
	for _, tc := range cases {
		got, err := resolveOpenAIChatEndpoint(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("resolveOpenAIChatEndpoint(%q) = %q, expected error", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("resolveOpenAIChatEndpoint(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("resolveOpenAIChatEndpoint(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestLoopbackAndAPIKeyRequirement(t *testing.T) {
	cases := []struct {
		url      string
		loopback bool
	}{
		{"http://localhost:11434/v1", true},
		{"http://LOCALHOST:8080/v1", true},
		{"http://localhost.:11434/v1", true},
		{"http://127.0.0.1:11434/v1", true},
		{"http://127.0.0.2:8080/v1", true},
		{"http://[::1]:11434/v1", true},
		{"http://[::ffff:127.0.0.1]:11434/v1", true},
		{"https://127.0.0.1/v1", true},
		{"http://2130706433:11434/v1", false},
		{"https://api.cloudflare.com/client/v4/accounts/x/ai/v1", false},
		{"https://api.z.ai/api/paas/v4", false},
		{"http://localhost.evil.com/v1", false},
		{"http://localhost@evil.com/v1", false},
		{"http://192.168.1.10:11434/v1", false},
		{"http://0.0.0.0:11434/v1", false},
		{"file:///localhost/v1", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isLoopbackURL(tc.url); got != tc.loopback {
			t.Errorf("isLoopbackURL(%q) = %v, want %v", tc.url, got, tc.loopback)
		}
		wantCustomReq := !tc.loopback
		if got := requiresAPIKey(aiProviderCustom, tc.url); got != wantCustomReq {
			t.Errorf("requiresAPIKey(custom, %q) = %v, want %v", tc.url, got, wantCustomReq)
		}
		if !requiresAPIKey(aiProviderOpenRouter, tc.url) {
			t.Errorf("requiresAPIKey(openrouter, %q) must always be true", tc.url)
		}
	}
}

func TestCustomOpenAICompatStreamAuthHeader(t *testing.T) {
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Merhaba\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\" dünya\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	// Keyless loopback call: no Authorization header sent, trailing slash normalized.
	out, err := streamOpenAICompat(context.Background(), aiProviderCustom, srv.URL+"/v1/", "translategemma:12b", "", "sys", "Hello world", nil)
	if err != nil {
		t.Fatalf("keyless custom stream failed: %v", err)
	}
	if out != "Merhaba dünya" {
		t.Fatalf("unexpected stream output: %q", out)
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("unexpected request path: %q", gotPath)
	}
	if gotAuth != "" {
		t.Fatalf("expected empty Authorization header for keyless request, got %q", gotAuth)
	}

	// Authenticated call with full /chat/completions URL: Bearer header sent, path not duplicated.
	out, err = streamOpenAICompat(context.Background(), aiProviderCustom, srv.URL+"/v1/chat/completions", "translategemma:12b", "my-secret-key", "sys", "Hello world", nil)
	if err != nil {
		t.Fatalf("authenticated custom stream failed: %v", err)
	}
	if out != "Merhaba dünya" {
		t.Fatalf("unexpected stream output: %q", out)
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("unexpected request path with explicit suffix: %q", gotPath)
	}
	if gotAuth != "Bearer my-secret-key" {
		t.Fatalf("expected Bearer auth header, got %q", gotAuth)
	}
}

func TestStartAITranslateLoopbackKeylessVsRemote(t *testing.T) {
	aiState.mu.Lock()
	prevLoaded := aiState.loaded
	prevCfg := aiState.cfg
	prevCancel := aiState.cancel
	aiState.mu.Unlock()
	t.Cleanup(func() {
		(&App{}).CancelAITranslate()
		aiState.mu.Lock()
		aiState.loaded = prevLoaded
		aiState.cfg = prevCfg
		aiState.cancel = prevCancel
		aiState.mu.Unlock()
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Tamam\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	app := &App{}

	// Remote custom URL without API key -> NO_API_KEY.
	cfg := defaultAIConfig()
	cfg.ActiveProvider = aiProviderCustom
	cfg.Providers[aiProviderCustom] = aiProviderConfig{
		Model:   "translategemma:12b",
		BaseURL: "https://api.example.com/v1",
		APIKey:  "",
	}
	aiState.mu.Lock()
	aiState.loaded = true
	aiState.cfg = cfg
	aiState.mu.Unlock()

	if _, err := app.StartAITranslate("Hello", "en", "English", "tr", "Turkish", aiToneNatural); err == nil || !strings.Contains(err.Error(), "NO_API_KEY") {
		t.Fatalf("expected NO_API_KEY for remote custom URL without key, got %v", err)
	}

	// Loopback custom URL without API key -> allowed.
	cfg.Providers[aiProviderCustom] = aiProviderConfig{
		Model:   "translategemma:12b",
		BaseURL: srv.URL + "/v1",
		APIKey:  "",
	}
	aiState.mu.Lock()
	aiState.cfg = cfg
	aiState.mu.Unlock()

	gen, err := app.StartAITranslate("Hello", "en", "English", "tr", "Turkish", aiToneNatural)
	if err != nil || gen == 0 {
		t.Fatalf("expected loopback custom keyless start to succeed, got gen=%d err=%v", gen, err)
	}
	app.CancelAITranslate()
}

func TestAIPresetModelsMetadata(t *testing.T) {
	view := buildAISettingsView(defaultAIConfig())
	wantOrder := []string{aiProviderAIStudio, aiProviderOpenRouter, aiProviderGroq, aiProviderCustom}
	if len(view.Providers) != len(wantOrder) {
		t.Fatalf("expected %d providers, got %d", len(wantOrder), len(view.Providers))
	}

	wantPresets := map[string][]string{
		aiProviderAIStudio:   {"gemini-3.1-flash-lite", "gemini-2.5-flash-lite", "gemini-3.5-flash-lite"},
		aiProviderOpenRouter: {"mistralai/mistral-small-2603", "google/gemini-3.1-flash-lite", "openai/gpt-5.4-nano", "anthropic/claude-haiku-5.5"},
		aiProviderGroq:       {"openai/gpt-oss-120b", "qwen/qwen3.8-27b"},
		aiProviderCustom:     {"translategemma:12b", "qwen-mt-lumen", "hy-mt2:7b", "gemma4:26b"},
	}

	for i, p := range view.Providers {
		if p.ID != wantOrder[i] {
			t.Fatalf("provider[%d] ID = %q, want %q", i, p.ID, wantOrder[i])
		}
		if !reflect.DeepEqual(p.PresetModels, wantPresets[p.ID]) {
			t.Fatalf("provider %s PresetModels = %v, want %v", p.ID, p.PresetModels, wantPresets[p.ID])
		}
	}

	// Mutating returned slice must not affect subsequent calls.
	view.Providers[0].PresetModels[0] = "mutated"
	view2 := buildAISettingsView(defaultAIConfig())
	if view2.Providers[0].PresetModels[0] != "gemini-3.1-flash-lite" {
		t.Fatalf("presetModels slice was mutated through view: %v", view2.Providers[0].PresetModels)
	}
}

func TestSaveAIProviderCustomAndPreservation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("AppData", tmp)
	t.Setenv("XDG_CONFIG_HOME", tmp)

	aiState.mu.Lock()
	prevLoaded := aiState.loaded
	prevCfg := aiState.cfg
	aiState.loaded = false
	aiState.cfg = defaultAIConfig()
	aiState.mu.Unlock()
	t.Cleanup(func() {
		aiState.mu.Lock()
		aiState.loaded = prevLoaded
		aiState.cfg = prevCfg
		aiState.mu.Unlock()
	})

	app := &App{}

	// Save custom model, key, and trailing-slash baseURL.
	view, err := app.SaveAIProvider(aiProviderCustom, "qwen-mt-lumen", "custom-key-9876", "https://api.z.ai/v1/")
	if err != nil {
		t.Fatalf("SaveAIProvider custom failed: %v", err)
	}
	var custom AIProviderStatus
	for _, p := range view.Providers {
		if p.ID == aiProviderCustom {
			custom = p
		}
	}
	if custom.Model != "qwen-mt-lumen" || custom.BaseURL != "https://api.z.ai/v1" || !custom.HasKey || custom.KeyMask != "••••9876" {
		t.Fatalf("unexpected custom provider state after save: %+v", custom)
	}

	// Invalid baseURL is rejected and does NOT mutate stored config.
	if _, err := app.SaveAIProvider(aiProviderCustom, "hy-mt2:7b", "", "not-a-valid-url"); err == nil {
		t.Fatalf("expected error for invalid custom baseURL")
	}
	afterErr := app.GetAISettings()
	for _, p := range afterErr.Providers {
		if p.ID == aiProviderCustom && (p.Model != "qwen-mt-lumen" || p.BaseURL != "https://api.z.ai/v1" || !p.HasKey) {
			t.Fatalf("failed SaveAIProvider mutated state: %+v", p)
		}
	}

	// Empty baseURL resets to defaultBaseURL while empty apiKey preserves existing key.
	view, err = app.SaveAIProvider(aiProviderCustom, "gemma4:26b", "", "")
	if err != nil {
		t.Fatalf("SaveAIProvider reset baseURL failed: %v", err)
	}
	for _, p := range view.Providers {
		if p.ID == aiProviderCustom {
			if p.BaseURL != aiDefaultCustomBaseURL || p.Model != "gemma4:26b" || !p.HasKey {
				t.Fatalf("unexpected custom provider after reset: %+v", p)
			}
		}
	}
}

func TestBuildOpenAICompatPayloadCustom(t *testing.T) {
	raw, err := buildOpenAICompatPayload(aiProviderCustom, "qwen-mt-lumen", "sys", "Hello")
	if err != nil {
		t.Fatalf("buildOpenAICompatPayload failed: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("invalid JSON payload: %v", err)
	}
	if _, hasProvider := obj["provider"]; hasProvider {
		t.Fatalf("custom payload must not inject OpenRouter provider field: %s", string(raw))
	}
	if _, hasReasoning := obj["reasoning_effort"]; hasReasoning {
		t.Fatalf("custom payload must not inject Groq reasoning_effort field: %s", string(raw))
	}
}

func TestAILRUCacheSeparatesByTone(t *testing.T) {
	cache := newLRUCache[aiCacheKey, string](8, 64*1024)
	base := aiCacheKey{provider: aiProviderAIStudio, model: "gemini-3.1-flash-lite", from: "en", to: "tr", text: "Can you help me?"}

	entries := map[string]string{
		aiToneNatural: "Bana yardım edebilir misin?",
		aiToneCasual:  "Bana bir el atar mısın?",
		aiToneFormal:  "Bana yardımcı olabilir misiniz?",
		aiToneLiteral: "Bana yardım edebilir misin?",
	}

	kNatural := base
	kNatural.tone = aiToneNatural
	cache.put(kNatural, entries[aiToneNatural], 64)

	// Switching tone before populating must miss rather than returning the natural cached entry.
	for _, tone := range []string{aiToneCasual, aiToneFormal, aiToneLiteral} {
		k := base
		k.tone = tone
		if got, ok := cache.get(k); ok {
			t.Fatalf("expected cache miss for tone %q, got stale %q", tone, got)
		}
	}

	// Populate all tones and verify each resolves to its own entry.
	for tone, val := range entries {
		k := base
		k.tone = tone
		cache.put(k, val, 64)
	}
	for tone, want := range entries {
		k := base
		k.tone = tone
		got, ok := cache.get(k)
		if !ok || got != want {
			t.Fatalf("tone %q: expected %q (ok=true), got %q (ok=%v)", tone, want, got, ok)
		}
	}
}
