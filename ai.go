package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	aiProviderAIStudio   = "aistudio"
	aiProviderOpenRouter = "openrouter"
	aiProviderGroq       = "groq"
	aiProviderCustom     = "custom"

	aiDefaultCustomBaseURL = "http://localhost:11434/v1"

	aiToneNatural = "natural"
	aiToneCasual  = "casual"
	aiToneFormal  = "formal"
	aiToneLiteral = "literal"

	aiStreamTimeout = 60 * time.Second
	aiMaxSSELine    = 1024 * 1024
)

type aiPreset struct {
	id             string
	label          string
	defaultModel   string
	defaultBaseURL string
	endpoint       string
	presetModels   []string
}

var aiPresets = []aiPreset{
	{
		id:           aiProviderAIStudio,
		label:        "AI Studio",
		defaultModel: "gemini-3.1-flash-lite",
		endpoint:     "https://generativelanguage.googleapis.com/v1beta/models/%s:streamGenerateContent?alt=sse",
		presetModels: []string{
			"gemini-3.1-flash-lite",
			"gemini-2.5-flash-lite",
			"gemini-3.5-flash-lite",
		},
	},
	{
		id:           aiProviderOpenRouter,
		label:        "OpenRouter",
		defaultModel: "mistralai/mistral-small-2603",
		endpoint:     "https://openrouter.ai/api/v1/chat/completions",
		presetModels: []string{
			"mistralai/mistral-small-2603",
			"google/gemini-3.1-flash-lite",
			"openai/gpt-5.4-nano",
			"anthropic/claude-haiku-5.5",
		},
	},
	{
		id:           aiProviderGroq,
		label:        "Groq",
		defaultModel: "openai/gpt-oss-120b",
		endpoint:     "https://api.groq.com/openai/v1/chat/completions",
		presetModels: []string{
			"openai/gpt-oss-120b",
			"qwen/qwen3.8-27b",
		},
	},
	{
		id:             aiProviderCustom,
		label:          "Custom",
		defaultModel:   "translategemma:12b",
		defaultBaseURL: aiDefaultCustomBaseURL,
		presetModels: []string{
			"translategemma:12b",
			"qwen-mt-lumen",
			"hy-mt2:7b",
			"gemma4:26b",
		},
	},
}

func findAIPreset(id string) (aiPreset, bool) {
	for _, p := range aiPresets {
		if p.id == id {
			return p, true
		}
	}
	return aiPreset{}, false
}

type aiProviderConfig struct {
	Model   string `json:"model"`
	APIKey  string `json:"apiKey"`
	BaseURL string `json:"baseURL,omitempty"`
}

type aiConfig struct {
	ActiveProvider string                      `json:"activeProvider"`
	Providers      map[string]aiProviderConfig `json:"providers"`
}

// AIProviderStatus is safe to send to the frontend (never contains raw API key).
type AIProviderStatus struct {
	ID             string   `json:"id"`
	Label          string   `json:"label"`
	DefaultModel   string   `json:"defaultModel"`
	PresetModels   []string `json:"presetModels"`
	Model          string   `json:"model"`
	DefaultBaseURL string   `json:"defaultBaseURL,omitempty"`
	BaseURL        string   `json:"baseURL,omitempty"`
	HasKey         bool     `json:"hasKey"`
	KeyMask        string   `json:"keyMask"`
}

type AISettingsView struct {
	ActiveProvider string             `json:"activeProvider"`
	Providers      []AIProviderStatus `json:"providers"`
}

type aiCacheKey struct {
	provider string
	baseURL  string
	model    string
	from     string
	to       string
	tone     string
	text     string
}

var (
	aiHTTPClient = &http.Client{
		Transport: &http.Transport{
			ForceAttemptHTTP2:   true,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     90 * time.Second,
		},
	}

	aiCacheInst = newLRUCache[aiCacheKey, string](64, 2*1024*1024)

	aiState struct {
		mu     sync.Mutex
		loaded bool
		cfg    aiConfig
		gen    uint64
		cancel context.CancelFunc
	}
)

func normalizeBaseURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	return strings.TrimRight(s, "/")
}

func resolveOpenAIChatEndpoint(baseURL string) (string, error) {
	s := strings.TrimSpace(baseURL)
	if s == "" {
		return "", errors.New("base URL is required")
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", fmt.Errorf("invalid base URL %q: must start with http:// or https://", baseURL)
	}
	p := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(strings.ToLower(p), "/chat/completions") {
		p += "/chat/completions"
	}
	u.Path = p
	u.RawPath = ""
	return u.String(), nil
}

func isLoopbackURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func requiresAPIKey(provider, baseURL string) bool {
	if provider == aiProviderCustom && isLoopbackURL(baseURL) {
		return false
	}
	return true
}

func defaultAIConfig() aiConfig {
	providers := make(map[string]aiProviderConfig, len(aiPresets))
	for _, p := range aiPresets {
		providers[p.id] = aiProviderConfig{
			Model:   p.defaultModel,
			BaseURL: p.defaultBaseURL,
		}
	}
	return aiConfig{
		ActiveProvider: aiProviderAIStudio,
		Providers:      providers,
	}
}

func normalizeAIConfig(cfg aiConfig) aiConfig {
	if _, ok := findAIPreset(cfg.ActiveProvider); !ok {
		cfg.ActiveProvider = aiProviderAIStudio
	}
	if cfg.Providers == nil {
		cfg.Providers = make(map[string]aiProviderConfig, len(aiPresets))
	}
	for _, p := range aiPresets {
		pc := cfg.Providers[p.id]
		pc.Model = strings.TrimSpace(pc.Model)
		pc.APIKey = strings.TrimSpace(pc.APIKey)
		pc.BaseURL = normalizeBaseURL(pc.BaseURL)
		if pc.Model == "" {
			pc.Model = p.defaultModel
		}
		if pc.BaseURL == "" && p.defaultBaseURL != "" {
			pc.BaseURL = p.defaultBaseURL
		}
		cfg.Providers[p.id] = pc
	}
	return cfg
}

func aiConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "translate-wails", "config.json"), nil
}

func loadAIConfigFrom(path string) aiConfig {
	cfg := defaultAIConfig()
	raw, err := os.ReadFile(path)
	if err != nil {
		return cfg
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return defaultAIConfig()
	}
	return normalizeAIConfig(cfg)
}

func saveAIConfigTo(path string, cfg aiConfig) error {
	cfg = normalizeAIConfig(cfg)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func maskAPIKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	if len(key) <= 4 {
		return "••••"
	}
	return "••••" + key[len(key)-4:]
}

func buildAISettingsView(cfg aiConfig) AISettingsView {
	cfg = normalizeAIConfig(cfg)
	view := AISettingsView{
		ActiveProvider: cfg.ActiveProvider,
		Providers:      make([]AIProviderStatus, 0, len(aiPresets)),
	}
	for _, p := range aiPresets {
		pc := cfg.Providers[p.id]
		view.Providers = append(view.Providers, AIProviderStatus{
			ID:             p.id,
			Label:          p.label,
			DefaultModel:   p.defaultModel,
			PresetModels:   append([]string(nil), p.presetModels...),
			Model:          pc.Model,
			DefaultBaseURL: p.defaultBaseURL,
			BaseURL:        pc.BaseURL,
			HasKey:         pc.APIKey != "",
			KeyMask:        maskAPIKey(pc.APIKey),
		})
	}
	return view
}

func ensureAIConfigLocked() aiConfig {
	if !aiState.loaded {
		if path, err := aiConfigPath(); err == nil {
			aiState.cfg = loadAIConfigFrom(path)
		} else {
			aiState.cfg = defaultAIConfig()
		}
		aiState.loaded = true
	}
	return aiState.cfg
}

func saveAIConfigLocked(cfg aiConfig) error {
	cfg = normalizeAIConfig(cfg)
	aiState.cfg = cfg
	aiState.loaded = true
	path, err := aiConfigPath()
	if err != nil {
		return err
	}
	return saveAIConfigTo(path, cfg)
}

// GetAISettings returns the active provider and per-provider model/key status (keys masked).
func (a *App) GetAISettings() AISettingsView {
	aiState.mu.Lock()
	cfg := ensureAIConfigLocked()
	aiState.mu.Unlock()
	return buildAISettingsView(cfg)
}

// SetAIProvider switches the active preset without erasing other providers' saved keys/models.
func (a *App) SetAIProvider(provider string) (AISettingsView, error) {
	if _, ok := findAIPreset(provider); !ok {
		return AISettingsView{}, fmt.Errorf("unknown provider: %s", provider)
	}
	aiState.mu.Lock()
	cfg := ensureAIConfigLocked()
	cfg.ActiveProvider = provider
	err := saveAIConfigLocked(cfg)
	aiState.mu.Unlock()
	if err != nil {
		return AISettingsView{}, err
	}
	return buildAISettingsView(cfg), nil
}

// SaveAIProvider updates a provider's model, optional API key (empty preserves existing key),
// and optional base URL (used by the custom OpenAI-compatible provider).
func (a *App) SaveAIProvider(provider, model, apiKey, baseURL string) (AISettingsView, error) {
	p, ok := findAIPreset(provider)
	if !ok {
		return AISettingsView{}, fmt.Errorf("unknown provider: %s", provider)
	}
	aiState.mu.Lock()
	cfg := ensureAIConfigLocked()
	pc := cfg.Providers[provider]
	m := strings.TrimSpace(model)
	if m == "" {
		m = p.defaultModel
	}
	pc.Model = m
	if k := strings.TrimSpace(apiKey); k != "" {
		pc.APIKey = k
	}
	if provider == aiProviderCustom {
		u := normalizeBaseURL(baseURL)
		if u == "" {
			u = p.defaultBaseURL
		}
		if _, err := resolveOpenAIChatEndpoint(u); err != nil {
			aiState.mu.Unlock()
			return AISettingsView{}, err
		}
		pc.BaseURL = u
	} else if u := normalizeBaseURL(baseURL); u != "" {
		if _, err := resolveOpenAIChatEndpoint(u); err != nil {
			aiState.mu.Unlock()
			return AISettingsView{}, err
		}
		pc.BaseURL = u
	}
	cfg.Providers[provider] = pc
	err := saveAIConfigLocked(cfg)
	aiState.mu.Unlock()
	if err != nil {
		return AISettingsView{}, err
	}
	return buildAISettingsView(cfg), nil
}

// ClearAIKey removes the stored API key for the given provider.
func (a *App) ClearAIKey(provider string) (AISettingsView, error) {
	if _, ok := findAIPreset(provider); !ok {
		return AISettingsView{}, fmt.Errorf("unknown provider: %s", provider)
	}
	aiState.mu.Lock()
	cfg := ensureAIConfigLocked()
	pc := cfg.Providers[provider]
	pc.APIKey = ""
	cfg.Providers[provider] = pc
	err := saveAIConfigLocked(cfg)
	aiState.mu.Unlock()
	if err != nil {
		return AISettingsView{}, err
	}
	return buildAISettingsView(cfg), nil
}

// CancelAITranslate cancels any in-flight AI translation stream immediately.
func (a *App) CancelAITranslate() {
	aiState.mu.Lock()
	aiState.gen++
	cancel := aiState.cancel
	aiState.cancel = nil
	aiState.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func normalizeAITone(tone string) string {
	switch strings.ToLower(strings.TrimSpace(tone)) {
	case aiToneCasual:
		return aiToneCasual
	case aiToneFormal:
		return aiToneFormal
	case aiToneLiteral:
		return aiToneLiteral
	default:
		return aiToneNatural
	}
}

func buildAISystemPrompt(sourceLangName, targetLangName, tone string) string {
	if sourceLangName == "" || sourceLangName == "Detect language" {
		sourceLangName = "auto-detect"
	}
	if targetLangName == "" {
		targetLangName = "Turkish"
	}
	switch normalizeAITone(tone) {
	case aiToneCasual:
		return fmt.Sprintf(
			"You are an expert translator. Translate the user's text into casual, conversational %s (source: %s).\n"+
				"Rules:\n"+
				"1. Preserve exact names, numbers, placeholders ({name}, %%s), and line breaks.\n"+
				"2. Use a relaxed, friendly, everyday tone and informal address (e.g., informal \"sen\" in Turkish).\n"+
				"3. Translate idioms and slang into natural, colloquial %s expressions rather than stiff or word-for-word phrasing.\n"+
				"4. Output ONLY the translation, with no quotes, notes, or explanations.",
			targetLangName, sourceLangName, targetLangName,
		)
	case aiToneFormal:
		return fmt.Sprintf(
			"You are an expert translator. Translate the user's text into formal, polished %s (source: %s).\n"+
				"Rules:\n"+
				"1. Preserve exact names, numbers, placeholders ({name}, %%s), and line breaks.\n"+
				"2. Use a polite, professional register and formal address (e.g., respectful \"siz\" in Turkish), avoiding slang or casual contractions.\n"+
				"3. Render idioms and informal phrases into clear, refined %s equivalents appropriate for professional communication.\n"+
				"4. Output ONLY the translation, with no quotes, notes, or explanations.",
			targetLangName, sourceLangName, targetLangName,
		)
	case aiToneLiteral:
		return fmt.Sprintf(
			"You are an expert translator. Translate the user's text closely and faithfully into %s (source: %s).\n"+
				"Rules:\n"+
				"1. Preserve exact names, numbers, placeholders ({name}, %%s), and line breaks.\n"+
				"2. Stay faithful to the original phrasing, wording, and sentence structure without paraphrasing or embellishing.\n"+
				"3. Prefer a close, literal rendering over free adaptation while keeping the %s grammatically intelligible.\n"+
				"4. Output ONLY the translation, with no quotes, notes, or explanations.",
			targetLangName, sourceLangName, targetLangName,
		)
	default:
		return fmt.Sprintf(
			"You are an expert translator. Translate the user's text naturally and idiomatically into %s (source: %s).\n"+
				"Rules:\n"+
				"1. Preserve exact names, numbers, placeholders ({name}, %%s), and line breaks.\n"+
				"2. Match the original tone, emotion, and formality (sen/siz).\n"+
				"3. Translate idioms and slang into natural %s equivalents — never word-for-word. If unsure between literal and natural phrasing, choose natural.\n"+
				"4. Output ONLY the translation, with no quotes, notes, or explanations.",
			targetLangName, sourceLangName, targetLangName,
		)
	}
}

// StartAITranslate begins a streaming AI translation and returns the generation ID.
// Returns an error containing "NO_API_KEY" if the active provider has no configured key.
func (a *App) StartAITranslate(text, source, sourceName, target, targetName, tone string) (uint64, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0, errors.New("empty text")
	}

	aiState.mu.Lock()
	cfg := ensureAIConfigLocked()
	provider := cfg.ActiveProvider
	pc := cfg.Providers[provider]
	if pc.APIKey == "" && requiresAPIKey(provider, pc.BaseURL) {
		aiState.mu.Unlock()
		return 0, errors.New("NO_API_KEY")
	}
	var cacheEndpoint string
	if provider == aiProviderCustom {
		ep, err := resolveOpenAIChatEndpoint(pc.BaseURL)
		if err != nil {
			aiState.mu.Unlock()
			return 0, err
		}
		cacheEndpoint = ep
	}
	if aiState.cancel != nil {
		aiState.cancel()
		aiState.cancel = nil
	}
	aiState.gen++
	gen := aiState.gen
	parentCtx := a.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, aiStreamTimeout)
	aiState.cancel = cancel
	aiState.mu.Unlock()

	baseURL := pc.BaseURL
	model := pc.Model
	apiKey := pc.APIKey
	normTone := normalizeAITone(tone)
	cacheKey := aiCacheKey{provider: provider, baseURL: cacheEndpoint, model: model, from: source, to: target, tone: normTone, text: trimmed}

	go a.runAITranslate(ctx, cancel, gen, provider, baseURL, model, apiKey, trimmed, source, sourceName, target, targetName, normTone, cacheKey)
	return gen, nil
}

func (a *App) emitAI(event string, payload map[string]any) {
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, event, payload)
	}
}

func (a *App) isCurrentAIGen(gen uint64) bool {
	aiState.mu.Lock()
	cur := aiState.gen
	aiState.mu.Unlock()
	return cur == gen
}

func (a *App) clearAICancel(gen uint64) {
	aiState.mu.Lock()
	if aiState.gen == gen {
		aiState.cancel = nil
	}
	aiState.mu.Unlock()
}

func (a *App) runAITranslate(
	ctx context.Context,
	cancel context.CancelFunc,
	gen uint64,
	provider, baseURL, model, apiKey, text, source, sourceName, target, targetName, tone string,
	cacheKey aiCacheKey,
) {
	defer cancel()
	defer a.clearAICancel(gen)

	if cached, ok := aiCacheInst.get(cacheKey); ok {
		a.emitAI("ai-start", map[string]any{"gen": gen, "provider": provider, "model": model, "cached": true})
		a.emitAI("ai-done", map[string]any{"gen": gen, "text": cached, "provider": provider, "model": model, "ms": 0, "cached": true})
		return
	}

	start := time.Now()
	a.emitAI("ai-start", map[string]any{"gen": gen, "provider": provider, "model": model, "cached": false})

	sysPrompt := buildAISystemPrompt(sourceName, targetName, tone)
	rawOut, err := streamAITranslation(ctx, provider, baseURL, model, apiKey, sysPrompt, text, func(delta string) {
		if ctx.Err() == nil && a.isCurrentAIGen(gen) {
			a.emitAI("ai-delta", map[string]any{"gen": gen, "text": delta})
		}
	})
	if err != nil {
		if ctx.Err() != nil || !a.isCurrentAIGen(gen) {
			return
		}
		a.emitAI("ai-error", map[string]any{"gen": gen, "message": err.Error()})
		return
	}

	cleaned := stripWrappingArtifacts(text, rawOut)
	if needsCorrectiveRetry(text, cleaned, source, target) {
		if !a.isCurrentAIGen(gen) || ctx.Err() != nil {
			return
		}
		a.emitAI("ai-replace", map[string]any{"gen": gen, "text": ""})
		retrySys := sysPrompt + fmt.Sprintf(
			"\nIMPORTANT: Your previous output echoed the source or contained unexpected foreign-script characters. Translate strictly into %s using only its natural script.",
			targetName,
		)
		retryOut, retryErr := streamAITranslation(ctx, provider, baseURL, model, apiKey, retrySys, text, func(delta string) {
			if ctx.Err() == nil && a.isCurrentAIGen(gen) {
				a.emitAI("ai-delta", map[string]any{"gen": gen, "text": delta})
			}
		})
		if retryErr == nil && strings.TrimSpace(retryOut) != "" {
			cleaned = stripWrappingArtifacts(text, retryOut)
		} else if retryErr != nil && (ctx.Err() != nil || !a.isCurrentAIGen(gen)) {
			return
		}
	}

	if ctx.Err() != nil || !a.isCurrentAIGen(gen) {
		return
	}

	if cleaned != "" {
		size := len(cacheKey.provider) + len(cacheKey.baseURL) + len(cacheKey.model) + len(cacheKey.from) + len(cacheKey.to) + len(cacheKey.tone) + len(cacheKey.text) + len(cleaned) + 64
		aiCacheInst.put(cacheKey, cleaned, size)
	}

	ms := time.Since(start).Milliseconds()
	a.emitAI("ai-done", map[string]any{"gen": gen, "text": cleaned, "provider": provider, "model": model, "ms": ms, "cached": false})
}

func streamAITranslation(
	ctx context.Context,
	provider, baseURL, model, apiKey, sysPrompt, userText string,
	onDelta func(string),
) (string, error) {
	switch provider {
	case aiProviderAIStudio:
		return streamGemini(ctx, model, apiKey, sysPrompt, userText, onDelta)
	case aiProviderOpenRouter, aiProviderGroq, aiProviderCustom:
		return streamOpenAICompat(ctx, provider, baseURL, model, apiKey, sysPrompt, userText, onDelta)
	default:
		return "", fmt.Errorf("unknown provider: %s", provider)
	}
}

func geminiThinkingModes(model string) []string {
	if strings.Contains(strings.ToLower(model), "2.5-") {
		return []string{"budget0", "none"}
	}
	return []string{"minimal", "low", "none"}
}

func buildGeminiPayload(sysPrompt, userText, thinkingMode string) ([]byte, error) {
	genCfg := map[string]any{
		"temperature": 0.3,
	}
	switch thinkingMode {
	case "minimal":
		genCfg["thinkingConfig"] = map[string]any{"thinkingLevel": "MINIMAL"}
	case "low":
		genCfg["thinkingConfig"] = map[string]any{"thinkingLevel": "LOW"}
	case "budget0":
		genCfg["thinkingConfig"] = map[string]any{"thinkingBudget": 0}
	}
	body := map[string]any{
		"system_instruction": map[string]any{
			"parts": []map[string]string{{"text": sysPrompt}},
		},
		"contents": []map[string]any{
			{
				"role":  "user",
				"parts": []map[string]string{{"text": userText}},
			},
		},
		"generationConfig": genCfg,
		"safetySettings": []map[string]string{
			{"category": "HARM_CATEGORY_HARASSMENT", "threshold": "BLOCK_NONE"},
			{"category": "HARM_CATEGORY_HATE_SPEECH", "threshold": "BLOCK_NONE"},
			{"category": "HARM_CATEGORY_SEXUALLY_EXPLICIT", "threshold": "BLOCK_NONE"},
			{"category": "HARM_CATEGORY_DANGEROUS_CONTENT", "threshold": "BLOCK_NONE"},
		},
	}
	return json.Marshal(body)
}

func streamGemini(
	ctx context.Context,
	model, apiKey, sysPrompt, userText string,
	onDelta func(string),
) (string, error) {
	preset, _ := findAIPreset(aiProviderAIStudio)
	endpoint := fmt.Sprintf(preset.endpoint, url.PathEscape(model))
	modes := geminiThinkingModes(model)

	var lastErr error
	for i, mode := range modes {
		payload, err := buildGeminiPayload(sysPrompt, userText, mode)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("x-goog-api-key", apiKey)

		resp, err := aiHTTPClient.Do(req)
		if err != nil {
			return "", err
		}
		if resp.StatusCode == http.StatusBadRequest && i+1 < len(modes) {
			errMsg := readAPIErrorSummary(resp.Body)
			resp.Body.Close()
			lastErr = fmt.Errorf("AI Studio HTTP 400: %s", errMsg)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			errMsg := readAPIErrorSummary(resp.Body)
			resp.Body.Close()
			if errMsg != "" {
				return "", fmt.Errorf("AI Studio HTTP %d: %s", resp.StatusCode, errMsg)
			}
			return "", fmt.Errorf("AI Studio HTTP %d", resp.StatusCode)
		}
		defer resp.Body.Close()
		return readSSEStream(resp.Body, parseGeminiSSELine, onDelta)
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", errors.New("AI Studio request failed")
}

func buildOpenAICompatPayload(provider, model, sysPrompt, userText string) ([]byte, error) {
	body := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": sysPrompt},
			{"role": "user", "content": userText},
		},
		"stream":      true,
		"temperature": 0.3,
	}
	if provider == aiProviderOpenRouter {
		body["provider"] = map[string]any{"sort": "latency"}
	} else if provider == aiProviderGroq {
		ml := strings.ToLower(model)
		if strings.HasPrefix(ml, "qwen") {
			body["reasoning_effort"] = "none"
		} else if strings.Contains(ml, "gpt-oss") {
			body["reasoning_effort"] = "low"
		}
	}
	return json.Marshal(body)
}

func streamOpenAICompat(
	ctx context.Context,
	provider, baseURL, model, apiKey, sysPrompt, userText string,
	onDelta func(string),
) (string, error) {
	preset, _ := findAIPreset(provider)
	endpoint := preset.endpoint
	if provider == aiProviderCustom {
		var err error
		endpoint, err = resolveOpenAIChatEndpoint(baseURL)
		if err != nil {
			return "", err
		}
	}
	payload, err := buildOpenAICompatPayload(provider, model, sysPrompt, userText)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if key := strings.TrimSpace(apiKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if provider == aiProviderOpenRouter {
		req.Header.Set("HTTP-Referer", "https://github.com/translate-wails")
		req.Header.Set("X-Title", "translate-wails")
	}

	resp, err := aiHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errMsg := readAPIErrorSummary(resp.Body)
		if errMsg != "" {
			return "", fmt.Errorf("%s HTTP %d: %s", preset.label, resp.StatusCode, errMsg)
		}
		return "", fmt.Errorf("%s HTTP %d", preset.label, resp.StatusCode)
	}
	return readSSEStream(resp.Body, parseOpenAISSELine, onDelta)
}

func readAPIErrorSummary(r io.Reader) string {
	raw, err := io.ReadAll(io.LimitReader(r, 4096))
	if err != nil || len(raw) == 0 {
		return ""
	}
	var obj struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Error.Message != "" {
		msg := strings.TrimSpace(obj.Error.Message)
		if len(msg) > 180 {
			msg = msg[:180] + "…"
		}
		return msg
	}
	return ""
}

type sseLineParser func(line string) (delta string, done bool, err error)

func readSSEStream(r io.Reader, parse sseLineParser, onDelta func(string)) (string, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), aiMaxSSELine)
	var sb strings.Builder
	for scanner.Scan() {
		delta, done, err := parse(scanner.Text())
		if err != nil {
			continue
		}
		if delta != "" {
			sb.WriteString(delta)
			if onDelta != nil {
				onDelta(delta)
			}
		}
		if done {
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return sb.String(), err
	}
	return sb.String(), nil
}

// parseGeminiSSELine parses one SSE line from Gemini streamGenerateContent?alt=sse.
// Parts marked with thought: true are skipped.
func parseGeminiSSELine(line string) (string, bool, error) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, ":") || !strings.HasPrefix(line, "data:") {
		return "", false, nil
	}
	data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if data == "" {
		return "", false, nil
	}
	if data == "[DONE]" {
		return "", true, nil
	}
	var env struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(data), &env); err != nil {
		return "", false, err
	}
	if len(env.Candidates) == 0 {
		return "", false, nil
	}
	var sb strings.Builder
	for _, part := range env.Candidates[0].Content.Parts {
		if part.Thought || part.Text == "" {
			continue
		}
		sb.WriteString(part.Text)
	}
	return sb.String(), false, nil
}

// parseOpenAISSELine parses one SSE line from OpenAI-compatible chat/completions streams
// (OpenRouter / Groq). Only delta.content is emitted; delta.reasoning* is skipped.
func parseOpenAISSELine(line string) (string, bool, error) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, ":") || !strings.HasPrefix(line, "data:") {
		return "", false, nil
	}
	data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if data == "" {
		return "", false, nil
	}
	if data == "[DONE]" {
		return "", true, nil
	}
	var env struct {
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(data), &env); err != nil {
		return "", false, err
	}
	if len(env.Choices) == 0 {
		return "", false, nil
	}
	return env.Choices[0].Delta.Content, false, nil
}

// stripWrappingArtifacts removes accidental markdown code fences or outer quotes
// added by an LLM when the source text did not have them.
func stripWrappingArtifacts(src, out string) string {
	s := strings.TrimSpace(src)
	o := strings.TrimSpace(out)
	if o == "" {
		return o
	}
	if strings.HasPrefix(o, "```") && strings.HasSuffix(o, "```") && !strings.Contains(s, "```") {
		inner := strings.TrimPrefix(o, "```")
		if nl := strings.IndexByte(inner, '\n'); nl >= 0 {
			inner = inner[nl+1:]
		}
		inner = strings.TrimSuffix(inner, "```")
		o = strings.TrimSpace(inner)
	}
	quotePairs := [][2]string{
		{`"`, `"`},
		{`“`, `”`},
		{`'`, `'`},
	}
	for _, qp := range quotePairs {
		if strings.HasPrefix(o, qp[0]) && strings.HasSuffix(o, qp[1]) && len(o) > len(qp[0])+len(qp[1]) {
			if !(strings.HasPrefix(s, qp[0]) && strings.HasSuffix(s, qp[1])) {
				o = strings.TrimSpace(o[len(qp[0]) : len(o)-len(qp[1])])
			}
		}
	}
	return o
}

var latinTargetCodes = map[string]bool{
	"tr": true, "en": true, "de": true, "fr": true, "es": true, "it": true,
	"pt": true, "nl": true, "pl": true, "ro": true, "cs": true, "sk": true,
	"hu": true, "sv": true, "no": true, "da": true, "fi": true, "et": true,
	"lv": true, "lt": true, "hr": true, "sl": true, "bs": true, "sq": true,
	"az": true, "uz": true, "tk": true, "id": true, "ms": true, "vi": true,
	"fil": true, "sw": true, "ca": true, "gl": true, "eu": true, "is": true,
	"ga": true, "cy": true, "mt": true, "af": true, "la": true, "eo": true,
}

func isLatinTarget(targetCode string) bool {
	code := strings.ToLower(strings.TrimSpace(targetCode))
	if i := strings.IndexByte(code, '-'); i > 0 {
		code = code[:i]
	}
	return latinTargetCodes[code]
}

type scriptCheck struct {
	name string
	in   func(rune) bool
}

var strayScriptChecks = []scriptCheck{
	{"Thai", func(r rune) bool { return unicode.In(r, unicode.Thai) }},
	{"Devanagari", func(r rune) bool { return unicode.In(r, unicode.Devanagari) }},
	{"Arabic", func(r rune) bool { return unicode.In(r, unicode.Arabic) }},
	{"Han", func(r rune) bool { return unicode.In(r, unicode.Han) }},
	{"Hiragana", func(r rune) bool { return unicode.In(r, unicode.Hiragana) }},
	{"Katakana", func(r rune) bool { return unicode.In(r, unicode.Katakana) }},
	{"Hangul", func(r rune) bool { return unicode.In(r, unicode.Hangul) }},
}

// detectStrayScript reports whether out contains unexpected non-Latin script runes
// (e.g. Thai, Devanagari, Arabic, CJK) for a Latin target when that script wasn't in src.
func detectStrayScript(src, out, targetCode string) (bool, rune) {
	if !isLatinTarget(targetCode) {
		return false, 0
	}
	for _, sc := range strayScriptChecks {
		srcHas := false
		for _, r := range src {
			if sc.in(r) {
				srcHas = true
				break
			}
		}
		if srcHas {
			continue
		}
		for _, r := range out {
			if sc.in(r) {
				return true, r
			}
		}
	}
	return false, 0
}

// detectEcho reports whether out simply echoed a non-trivial source string across different languages.
func detectEcho(src, out, from, to string) bool {
	s := strings.TrimSpace(src)
	o := strings.TrimSpace(out)
	if len(s) < 12 || from == to {
		return false
	}
	return strings.EqualFold(s, o)
}

func needsCorrectiveRetry(src, out, from, to string) bool {
	if bad, _ := detectStrayScript(src, out, to); bad {
		return true
	}
	return detectEcho(src, out, from, to)
}
