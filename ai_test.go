package main

import (
	"os"
	"path/filepath"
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

	// Save custom per-provider keys & models and ensure switching doesn't drop others.
	cfg := defaultAIConfig()
	cfg.ActiveProvider = aiProviderOpenRouter
	cfg.Providers[aiProviderAIStudio] = aiProviderConfig{Model: "gemini-2.5-flash", APIKey: "gem-key-1234"}
	cfg.Providers[aiProviderOpenRouter] = aiProviderConfig{Model: "custom/model", APIKey: "or-key-5678"}
	cfg.Providers[aiProviderGroq] = aiProviderConfig{Model: "", APIKey: "groq-key-9999"} // blank model normalizes to default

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

	// Settings view masks raw keys.
	view := buildAISettingsView(got)
	for _, p := range view.Providers {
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

func TestAILRUCacheHit(t *testing.T) {
	cache := newLRUCache[aiCacheKey, string](8, 64*1024)
	k1 := aiCacheKey{provider: aiProviderAIStudio, model: "gemini-3.1-flash-lite", from: "en", to: "tr", text: "Break a leg!"}
	k2 := aiCacheKey{provider: aiProviderGroq, model: "openai/gpt-oss-120b", from: "en", to: "tr", text: "Break a leg!"}

	if _, ok := cache.get(k1); ok {
		t.Fatalf("expected cache miss before put")
	}
	cache.put(k1, "Bol şans!", 64)

	got, ok := cache.get(k1)
	if !ok || got != "Bol şans!" {
		t.Fatalf("expected cache hit with %q, got %q (ok=%v)", "Bol şans!", got, ok)
	}
	if _, ok := cache.get(k2); ok {
		t.Fatalf("expected cache miss for different provider/model key")
	}
}
