package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	classicEngineGoogle = "google"
	classicEngineYandex = "yandex"
)

var (
	yandexTranslateEndpoint = "https://browser.translate.yandex.net/api/v1/tr.json/translate"
	yandexRateGate          rateGate

	errYandexRateLimited = errors.New("Rate limited by Yandex. Wait a moment and try again.")
)

func normalizeClassicEngine(engine string) string {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case classicEngineYandex:
		return classicEngineYandex
	default:
		return classicEngineGoogle
	}
}

func secondaryClassicEngine(primary string) string {
	if normalizeClassicEngine(primary) == classicEngineYandex {
		return classicEngineGoogle
	}
	return classicEngineYandex
}

func isRateLimitErr(err error) bool {
	return errors.Is(err, errRateLimited) || errors.Is(err, errYandexRateLimited)
}

func engineRateGate(engine string) *rateGate {
	if engine == classicEngineYandex {
		return &yandexRateGate
	}
	return &sharedRateGate
}

func engineRateLimitErr(engine string) error {
	if engine == classicEngineYandex {
		return errYandexRateLimited
	}
	return errRateLimited
}

// mapToYandexLang maps Google/catalog language codes to codes accepted by Yandex Translate.
// Returns "" for auto-detect so callers omit the source prefix (lang={target}).
func mapToYandexLang(code string) string {
	c := strings.TrimSpace(code)
	if c == "" || strings.EqualFold(c, "auto") {
		return ""
	}
	switch strings.ToLower(c) {
	case "zh-cn", "zh-tw", "zh-hans", "zh-hant":
		return "zh"
	case "fil":
		return "tl"
	case "iw":
		return "he"
	case "nb":
		return "no"
	case "fr-fr", "fr-ca":
		return "fr"
	case "pt-pt":
		return "pt"
	case "pt-br":
		return "pt-BR"
	case "sr-latn":
		return "sr-Latn"
	case "ms-arab":
		return "ms"
	case "pa-arab":
		return "pa"
	case "jw":
		return "jv"
	default:
		return c
	}
}

// mapFromYandexLang normalizes a Yandex detected source code back to the app's language catalog.
func mapFromYandexLang(code string) string {
	c := strings.TrimSpace(code)
	if c == "" {
		return ""
	}
	switch strings.ToLower(c) {
	case "zh":
		return "zh-CN"
	case "tl":
		return "fil"
	case "iw":
		return "he"
	case "nb":
		return "no"
	case "pt-br":
		return "pt-BR"
	case "sr-latn":
		return "sr"
	case "jw":
		return "jv"
	default:
		return c
	}
}

// buildYandexRequest builds the Yandex translate request URL and optional POST form body.
// srv and lang always stay in the URL query string (Yandex rejects POSTs that move them into the body).
func buildYandexRequest(endpoint, chunk, ySource, yTarget string) (reqURL string, postBody []byte) {
	langPair := yTarget
	if ySource != "" {
		langPair = ySource + "-" + yTarget
	}
	base := make([]byte, 0, len(endpoint)+48+len(langPair))
	base = append(base, endpoint...)
	base = append(base, "?srv=browser_video_translation&lang="...)
	base = appendQueryEscaped(base, langPair)

	// Build "&text=<escaped>" once; reuse either appended to GET URL or sliced as POST body ("text=<escaped>").
	textParam := make([]byte, 0, 6+len(chunk)*2)
	textParam = append(textParam, "&text="...)
	textParam = appendQueryEscaped(textParam, chunk)

	if len(base)+len(textParam) > maxURLLen {
		return string(base), textParam[1:] // "text=..."
	}
	full := make([]byte, 0, len(base)+len(textParam))
	full = append(full, base...)
	full = append(full, textParam...)
	return string(full), nil
}

type yandexTranslateResponse struct {
	Code    int      `json:"code"`
	Lang    string   `json:"lang"`
	Text    []string `json:"text"`
	Message string   `json:"message"`
}

func parseYandexResponse(body []byte, yTarget string, wantDetected bool) (string, string, error) {
	var resp yandexTranslateResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", "", errBadJSON
	}
	if resp.Code != 0 && resp.Code != http.StatusOK {
		if resp.Code == http.StatusTooManyRequests {
			return "", "", errYandexRateLimited
		}
		if msg := strings.TrimSpace(resp.Message); msg != "" {
			return "", "", fmt.Errorf("Yandex translation failed: %s", msg)
		}
		return "", "", fmt.Errorf("Yandex translation failed (code %d).", resp.Code)
	}
	if len(resp.Text) == 0 {
		return "", "", errNoTranslation
	}
	translated := resp.Text[0]
	if len(resp.Text) > 1 {
		translated = strings.Join(resp.Text, "")
	}
	if translated == "" {
		return "", "", errNoTranslation
	}

	var detected string
	if wantDetected && resp.Lang != "" {
		raw := ""
		suffixLen := len(yTarget) + 1
		if yTarget != "" && len(resp.Lang) > suffixLen &&
			resp.Lang[len(resp.Lang)-suffixLen] == '-' &&
			strings.EqualFold(resp.Lang[len(resp.Lang)-len(yTarget):], yTarget) {
			raw = resp.Lang[:len(resp.Lang)-suffixLen]
		} else if idx := strings.IndexByte(resp.Lang, '-'); idx > 0 {
			raw = resp.Lang[:idx]
		}
		detected = mapFromYandexLang(raw)
	}
	return translated, detected, nil
}

func translateYandexChunk(ctx context.Context, chunk, source, target string) (chunkResult, error) {
	ySource := mapToYandexLang(source)
	yTarget := mapToYandexLang(target)
	if yTarget == "" {
		return chunkResult{}, errors.New("Yandex translation failed: missing target language.")
	}
	// If distinct catalog languages collapse to the same Yandex code (e.g. zh-CN -> zh-TW),
	// fail fast so automatic fallback can delegate to Google.
	if ySource != "" && ySource == yTarget && !strings.EqualFold(strings.TrimSpace(source), strings.TrimSpace(target)) {
		return chunkResult{}, errors.New("Yandex translation failed: language variant pair not supported.")
	}

	waited, err := yandexRateGate.wait(ctx)
	if err != nil {
		return chunkResult{}, err
	}
	if waited {
		if err := sleepJitter(ctx, rateGateJitterMax); err != nil {
			return chunkResult{}, err
		}
	}

	reqURL, postBody := buildYandexRequest(yandexTranslateEndpoint, chunk, ySource, yTarget)
	var status int
	var body []byte
	var retryAfter time.Duration
	if len(postBody) > 0 {
		status, body, retryAfter, err = httpPostFormBytes(reqURL, postBody)
	} else {
		status, body, retryAfter, err = httpGet(reqURL)
	}
	if err != nil {
		return chunkResult{}, errors.New("Network error: could not reach Yandex translation service.")
	}
	if status == http.StatusTooManyRequests {
		yandexRateGate.pause(rateGateCooldown(retryAfter))
		return chunkResult{}, errYandexRateLimited
	}
	if status != http.StatusOK {
		var errResp yandexTranslateResponse
		if json.Unmarshal(body, &errResp) == nil && strings.TrimSpace(errResp.Message) != "" {
			if errResp.Code == http.StatusTooManyRequests {
				yandexRateGate.pause(rateGateCooldown(retryAfter))
				return chunkResult{}, errYandexRateLimited
			}
			return chunkResult{}, fmt.Errorf("Yandex translation failed: %s", strings.TrimSpace(errResp.Message))
		}
		return chunkResult{}, fmt.Errorf("Yandex translation failed (HTTP %d).", status)
	}
	translated, detected, err := parseYandexResponse(body, yTarget, ySource == "")
	if err != nil {
		if errors.Is(err, errYandexRateLimited) {
			yandexRateGate.pause(rateGateCooldown(retryAfter))
		}
		return chunkResult{}, err
	}
	return chunkResult{translated: translated, detected: detected}, nil
}

func translateYandexChunkRetry(ctx context.Context, chunk, source, target string) (chunkResult, error) {
	delays := [2]time.Duration{500 * time.Millisecond, 1200 * time.Millisecond}
	res, err := translateYandexChunk(ctx, chunk, source, target)
	if err == nil || !errors.Is(err, errYandexRateLimited) {
		return res, err
	}
	for _, d := range delays {
		t := time.NewTimer(jitterDuration(d, rateGateRetryJitterPct))
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return chunkResult{}, ctx.Err()
		}
		res, err = translateYandexChunk(ctx, chunk, source, target)
		if err == nil || !errors.Is(err, errYandexRateLimited) {
			return res, err
		}
	}
	return chunkResult{}, errYandexRateLimited
}

func translateSingleEngine(engine, text, source, target string, retryOn429 bool) (TranslationResult, error) {
	engine = normalizeClassicEngine(engine)
	switch engine {
	case classicEngineYandex:
		fn := translateYandexChunk
		if retryOn429 {
			fn = translateYandexChunkRetry
		}
		return translateChunks(classicEngineYandex, text, source, target, fn)
	default:
		fn := translateChunk
		if retryOn429 {
			fn = translateChunkRetry
		}
		return translateChunks(classicEngineGoogle, text, source, target, fn)
	}
}

// translateTextWithEngine translates using the preferred classic engine and automatically
// falls back to the healthy secondary classic engine on rate limits or backend errors.
func translateTextWithEngine(text, source, target, engine string) (TranslationResult, error) {
	if strings.TrimSpace(text) == "" {
		return TranslationResult{}, nil
	}
	primary := normalizeClassicEngine(engine)
	secondary := secondaryClassicEngine(primary)

	// Fast path: cached result for the requested engine always wins immediately.
	if cached, ok := translateCacheInst.get(translateKey{engine: primary, source: source, target: target, text: text}); ok {
		return cached, nil
	}

	// If primary is currently in a 429 cooldown while secondary is healthy, fail over
	// immediately instead of stalling on the cooldown timer.
	if engineRateGate(primary).isPaused() && !engineRateGate(secondary).isPaused() {
		secRes, secErr := translateSingleEngine(secondary, text, source, target, false)
		if secErr == nil {
			secRes.Engine = secondary
			secRes.FallbackFrom = primary
			secRes.FallbackReason = "rate_limit"
			return secRes, nil
		}
		if errors.Is(secErr, errTextTooLong) {
			return TranslationResult{}, secErr
		}
		return TranslationResult{}, engineRateLimitErr(primary)
	}

	res, err := translateSingleEngine(primary, text, source, target, false)
	if err == nil {
		return res, nil
	}
	if errors.Is(err, errTextTooLong) {
		return TranslationResult{}, err
	}

	reason := "error"
	if isRateLimitErr(err) {
		reason = "rate_limit"
	}

	secRes, secErr := translateSingleEngine(secondary, text, source, target, false)
	if secErr == nil {
		secRes.Engine = secondary
		secRes.FallbackFrom = primary
		secRes.FallbackReason = reason
		return secRes, nil
	}

	if isRateLimitErr(err) {
		return TranslationResult{}, err
	}
	if isRateLimitErr(secErr) {
		return TranslationResult{}, secErr
	}
	return TranslationResult{}, err
}
