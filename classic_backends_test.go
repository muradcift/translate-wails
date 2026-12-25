package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func resetClassicTestState() {
	translateCacheInst = newLRUCache[translateKey, TranslationResult](64, 2*1024*1024)
	sharedRateGate.until.Store(0)
	yandexRateGate.until.Store(0)
}

func TestYandexLanguageMapping(t *testing.T) {
	toCases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"auto", ""},
		{"AUTO", ""},
		{"zh-CN", "zh"},
		{"zh-TW", "zh"},
		{"zh-Hans", "zh"},
		{"zh-Hant", "zh"},
		{"fil", "tl"},
		{"iw", "he"},
		{"nb", "no"},
		{"fr-FR", "fr"},
		{"fr-CA", "fr"},
		{"pt-PT", "pt"},
		{"pt-BR", "pt-BR"},
		{"sr-Latn", "sr-Latn"},
		{"ms-Arab", "ms"},
		{"pa-Arab", "pa"},
		{"jw", "jv"},
		{"en", "en"},
		{"tr", "tr"},
	}
	for _, tc := range toCases {
		if got := mapToYandexLang(tc.in); got != tc.want {
			t.Errorf("mapToYandexLang(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	fromCases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"zh", "zh-CN"},
		{"tl", "fil"},
		{"iw", "he"},
		{"nb", "no"},
		{"pt-BR", "pt-BR"},
		{"pt-br", "pt-BR"},
		{"sr-Latn", "sr"},
		{"en", "en"},
		{"tr", "tr"},
	}
	for _, tc := range fromCases {
		if got := mapFromYandexLang(tc.in); got != tc.want {
			t.Errorf("mapFromYandexLang(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuildYandexRequest(t *testing.T) {
	// Short explicit pair uses GET.
	reqURL, postBody := buildYandexRequest(yandexTranslateEndpoint, "Hello & world!", "en", "tr")
	if postBody != nil {
		t.Fatalf("expected GET (nil postBody) for short text, got %d bytes", len(postBody))
	}
	u, err := url.Parse(reqURL)
	if err != nil {
		t.Fatalf("invalid GET URL: %v", err)
	}
	q := u.Query()
	if q.Get("srv") != "browser_video_translation" || q.Get("lang") != "en-tr" || q.Get("text") != "Hello & world!" {
		t.Fatalf("unexpected GET params: %v", q)
	}

	// Auto-detect omits source prefix (lang=tr).
	autoURL, _ := buildYandexRequest(yandexTranslateEndpoint, "Hello", "", "tr")
	uAuto, err := url.Parse(autoURL)
	if err != nil {
		t.Fatalf("invalid auto GET URL: %v", err)
	}
	if uAuto.Query().Get("lang") != "tr" {
		t.Fatalf("expected auto lang=tr, got %q", uAuto.Query().Get("lang"))
	}

	// Long text uses POST with srv & lang preserved in URL query and text in body.
	longChunk := strings.Repeat("Türkçe şğüöç ", 160) // percent-encoded > maxURLLen
	postURL, body := buildYandexRequest(yandexTranslateEndpoint, longChunk, "tr", "en")
	if len(body) == 0 {
		t.Fatalf("expected POST body for long text")
	}
	uPost, err := url.Parse(postURL)
	if err != nil {
		t.Fatalf("invalid POST URL: %v", err)
	}
	if uPost.Query().Get("srv") != "browser_video_translation" || uPost.Query().Get("lang") != "tr-en" {
		t.Fatalf("POST URL missing srv/lang query params: %s", postURL)
	}
	if uPost.Query().Has("text") {
		t.Fatalf("POST URL should not include text param in query string")
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		t.Fatalf("invalid POST body: %v", err)
	}
	if form.Get("text") != longChunk {
		t.Fatalf("POST body text mismatch")
	}
}

func TestParseYandexResponse(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		yTarget  string
		wantDet  bool
		wantText string
		wantSrc  string
		wantErr  error
		errSub   string
	}{
		{
			name:     "explicit_ok",
			body:     `{"code":200,"lang":"en-tr","nmt_code":200,"text":["Pekala, siz aptallardan bıktım artık!"]}`,
			yTarget:  "tr",
			wantDet:  false,
			wantText: "Pekala, siz aptallardan bıktım artık!",
		},
		{
			name:     "auto_detect_en_tr",
			body:     `{"code":200,"lang":"en-tr","nmt_code":200,"text":["Merhaba"]}`,
			yTarget:  "tr",
			wantDet:  true,
			wantText: "Merhaba",
			wantSrc:  "en",
		},
		{
			name:     "auto_detect_hyphenated_target",
			body:     `{"code":200,"lang":"en-pt-BR","nmt_code":200,"text":["Olá mundo"]}`,
			yTarget:  "pt-BR",
			wantDet:  true,
			wantText: "Olá mundo",
			wantSrc:  "en",
		},
		{
			name:     "auto_detect_hyphenated_source",
			body:     `{"code":200,"lang":"pt-BR-en","nmt_code":200,"text":["Hello world"]}`,
			yTarget:  "en",
			wantDet:  true,
			wantText: "Hello world",
			wantSrc:  "pt-BR",
		},
		{
			name:     "auto_detect_mapped_to_catalog",
			body:     `{"code":200,"lang":"zh-en","nmt_code":200,"text":["Hello"]}`,
			yTarget:  "en",
			wantDet:  true,
			wantText: "Hello",
			wantSrc:  "zh-CN",
		},
		{
			name:     "auto_detect_tl_to_fil",
			body:     `{"code":200,"lang":"tl-en","nmt_code":200,"text":["Good morning"]}`,
			yTarget:  "en",
			wantDet:  true,
			wantText: "Good morning",
			wantSrc:  "fil",
		},
		{
			name:     "multi_text_elements",
			body:     `{"code":200,"lang":"en-tr","text":["Bir ", "iki"]}`,
			yTarget:  "tr",
			wantDet:  false,
			wantText: "Bir iki",
		},
		{
			name:    "unsupported_direction",
			body:    `{"code":501,"message":"The specified translation direction is not supported"}`,
			yTarget: "zzzz",
			errSub:  "not supported",
		},
		{
			name:    "json_429",
			body:    `{"code":429,"message":"Too many requests"}`,
			yTarget: "tr",
			wantErr: errYandexRateLimited,
		},
		{
			name:    "bad_json",
			body:    `<html>error</html>`,
			yTarget: "tr",
			wantErr: errBadJSON,
		},
		{
			name:    "empty_text",
			body:    `{"code":200,"lang":"en-tr","text":[]}`,
			yTarget: "tr",
			wantErr: errNoTranslation,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotT, gotD, err := parseYandexResponse([]byte(tc.body), tc.yTarget, tc.wantDet)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if tc.errSub != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errSub) {
					t.Fatalf("err = %v, want substring %q", err, tc.errSub)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if gotT != tc.wantText || gotD != tc.wantSrc {
				t.Fatalf("got (%q, %q), want (%q, %q)", gotT, gotD, tc.wantText, tc.wantSrc)
			}
		})
	}
}

func TestClassicCacheIsolationPerEngine(t *testing.T) {
	resetClassicTestState()
	defer resetClassicTestState()

	var googleHits, yandexHits atomic.Int32
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		googleHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[[["Google çevirisi","All right"]],null,"en"]`))
	}))
	defer googleSrv.Close()

	yandexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		yandexHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":200,"lang":"en-tr","text":["Yandex çevirisi"]}`))
	}))
	defer yandexSrv.Close()

	origG, origY := translateEndpoint, yandexTranslateEndpoint
	translateEndpoint = googleSrv.URL + "/translate_a/single"
	yandexTranslateEndpoint = yandexSrv.URL + "/api/v1/tr.json/translate"
	defer func() {
		translateEndpoint = origG
		yandexTranslateEndpoint = origY
	}()

	const text = "All right, I've had it!"

	resG, err := translateTextWithEngine(text, "auto", "tr", "google")
	if err != nil {
		t.Fatalf("google err: %v", err)
	}
	if resG.TranslatedText != "Google çevirisi" || resG.Engine != classicEngineGoogle || resG.DetectedSource != "en" {
		t.Fatalf("unexpected google result: %+v", resG)
	}

	resY, err := translateTextWithEngine(text, "auto", "tr", "yandex")
	if err != nil {
		t.Fatalf("yandex err: %v", err)
	}
	if resY.TranslatedText != "Yandex çevirisi" || resY.Engine != classicEngineYandex || resY.DetectedSource != "en" {
		t.Fatalf("unexpected yandex result: %+v", resY)
	}

	// Second lookup on both engines must hit cache (0 additional network calls).
	resG2, err := translateTextWithEngine(text, "auto", "tr", "google")
	if err != nil || resG2.TranslatedText != "Google çevirisi" {
		t.Fatalf("cached google mismatch: %+v, err=%v", resG2, err)
	}
	resY2, err := translateTextWithEngine(text, "auto", "tr", "yandex")
	if err != nil || resY2.TranslatedText != "Yandex çevirisi" {
		t.Fatalf("cached yandex mismatch: %+v, err=%v", resY2, err)
	}

	if googleHits.Load() != 1 || yandexHits.Load() != 1 {
		t.Fatalf("expected 1 hit each, got google=%d yandex=%d", googleHits.Load(), yandexHits.Load())
	}
}

func TestClassicFallbackGoogleToYandexOn429(t *testing.T) {
	resetClassicTestState()
	defer resetClassicTestState()

	var googleHits, yandexHits atomic.Int32
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		googleHits.Add(1)
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer googleSrv.Close()

	yandexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		yandexHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":200,"lang":"en-tr","text":["Yandex yedek çeviri"]}`))
	}))
	defer yandexSrv.Close()

	origG, origY := translateEndpoint, yandexTranslateEndpoint
	translateEndpoint = googleSrv.URL + "/translate_a/single"
	yandexTranslateEndpoint = yandexSrv.URL + "/api/v1/tr.json/translate"
	defer func() {
		translateEndpoint = origG
		yandexTranslateEndpoint = origY
	}()

	res, err := translateTextWithEngine("Hello fallback", "auto", "tr", "google")
	if err != nil {
		t.Fatalf("expected fallback success, got err: %v", err)
	}
	if res.TranslatedText != "Yandex yedek çeviri" || res.Engine != classicEngineYandex ||
		res.FallbackFrom != classicEngineGoogle || res.FallbackReason != "rate_limit" || res.DetectedSource != "en" {
		t.Fatalf("unexpected fallback result: %+v", res)
	}

	// Google cache must NOT be poisoned with Yandex's result, while Yandex cache MUST hold it.
	if _, ok := translateCacheInst.get(translateKey{engine: classicEngineGoogle, source: "auto", target: "tr", text: "Hello fallback"}); ok {
		t.Fatalf("google cache was poisoned by yandex fallback")
	}
	if cached, ok := translateCacheInst.get(translateKey{engine: classicEngineYandex, source: "auto", target: "tr", text: "Hello fallback"}); !ok || cached.FallbackFrom != "" {
		t.Fatalf("expected clean yandex cache entry, got ok=%v val=%+v", ok, cached)
	}

	// While Google rate gate is still paused, next request fails over to Yandex immediately without calling Google.
	if !sharedRateGate.isPaused() {
		t.Fatalf("expected google rate gate to be paused")
	}
	res2, err := translateTextWithEngine("Another phrase during cooldown", "auto", "tr", "google")
	if err != nil {
		t.Fatalf("expected immediate cooldown fallback, got err: %v", err)
	}
	if res2.Engine != classicEngineYandex || res2.FallbackFrom != classicEngineGoogle || res2.FallbackReason != "rate_limit" {
		t.Fatalf("unexpected cooldown fallback result: %+v", res2)
	}
	if googleHits.Load() != 1 || yandexHits.Load() != 2 {
		t.Fatalf("expected google=1 (skipped during cooldown) yandex=2, got google=%d yandex=%d", googleHits.Load(), yandexHits.Load())
	}
}

func TestClassicFallbackYandexToGoogleOnErrorAndVariantPair(t *testing.T) {
	resetClassicTestState()
	defer resetClassicTestState()

	var googleHits, yandexHits atomic.Int32
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		googleHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[[["Google kurtardı","src"]],null,"en"]`))
	}))
	defer googleSrv.Close()

	yandexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		yandexHits.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":501,"message":"The specified translation direction is not supported"}`))
	}))
	defer yandexSrv.Close()

	origG, origY := translateEndpoint, yandexTranslateEndpoint
	translateEndpoint = googleSrv.URL + "/translate_a/single"
	yandexTranslateEndpoint = yandexSrv.URL + "/api/v1/tr.json/translate"
	defer func() {
		translateEndpoint = origG
		yandexTranslateEndpoint = origY
	}()

	// Unsupported direction on Yandex falls back cleanly to Google.
	res, err := translateTextWithEngine("Test unsupported lang", "en", "ach", "yandex")
	if err != nil {
		t.Fatalf("expected google fallback, got err: %v", err)
	}
	if res.TranslatedText != "Google kurtardı" || res.Engine != classicEngineGoogle ||
		res.FallbackFrom != classicEngineYandex || res.FallbackReason != "error" {
		t.Fatalf("unexpected fallback result: %+v", res)
	}
	if yandexHits.Load() != 1 || googleHits.Load() != 1 {
		t.Fatalf("expected yandex=1 google=1, got yandex=%d google=%d", yandexHits.Load(), googleHits.Load())
	}

	// Variant pair zh-CN -> zh-TW fails fast before calling Yandex and delegates to Google.
	resVar, err := translateTextWithEngine("你好", "zh-CN", "zh-TW", "yandex")
	if err != nil {
		t.Fatalf("expected google fallback for zh-CN->zh-TW, got err: %v", err)
	}
	if resVar.Engine != classicEngineGoogle || resVar.FallbackFrom != classicEngineYandex {
		t.Fatalf("unexpected variant fallback result: %+v", resVar)
	}
	if yandexHits.Load() != 1 || googleHits.Load() != 2 {
		t.Fatalf("expected yandex skipped (hits=1) and google=2, got yandex=%d google=%d", yandexHits.Load(), googleHits.Load())
	}
}

func TestClassicFallbackBothFailPreservesRateLimitError(t *testing.T) {
	resetClassicTestState()
	defer resetClassicTestState()

	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer googleSrv.Close()

	yandexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer yandexSrv.Close()

	origG, origY := translateEndpoint, yandexTranslateEndpoint
	translateEndpoint = googleSrv.URL + "/translate_a/single"
	yandexTranslateEndpoint = yandexSrv.URL + "/api/v1/tr.json/translate"
	defer func() {
		translateEndpoint = origG
		yandexTranslateEndpoint = origY
	}()

	_, err := translateTextWithEngine("Both fail test", "auto", "tr", "google")
	if !errors.Is(err, errRateLimited) {
		t.Fatalf("expected errRateLimited so AI fallback can engage, got: %v", err)
	}

	// Primary non-429 error + secondary 429 should also preserve the rate-limit error.
	resetClassicTestState()
	_, err = translateTextWithEngine("Secondary 429 test", "auto", "tr", "yandex")
	if !errors.Is(err, errRateLimited) {
		t.Fatalf("expected secondary errRateLimited to propagate, got: %v", err)
	}

	// Oversized input during primary rate-gate cooldown must still return errTextTooLong.
	resetClassicTestState()
	sharedRateGate.pause(5 * time.Second)
	oversized := strings.Repeat("a", maxChunk*maxChunks+1)
	_, err = translateTextWithEngine(oversized, "auto", "tr", "google")
	if !errors.Is(err, errTextTooLong) {
		t.Fatalf("expected errTextTooLong during cooldown, got: %v", err)
	}
}

func TestYandexPOSTChunkLocal(t *testing.T) {
	resetClassicTestState()
	defer resetClassicTestState()

	var sawPOST atomic.Bool
	var gotQueryLang, gotSrv string
	yandexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			sawPOST.Store(true)
			gotSrv = r.URL.Query().Get("srv")
			gotQueryLang = r.URL.Query().Get("lang")
			b, _ := io.ReadAll(r.Body)
			vals, _ := url.ParseQuery(string(b))
			if vals.Get("text") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":200,"lang":"tr-en","text":["Translated chunk."]}`))
	}))
	defer yandexSrv.Close()

	origY := yandexTranslateEndpoint
	yandexTranslateEndpoint = yandexSrv.URL + "/api/v1/tr.json/translate"
	defer func() { yandexTranslateEndpoint = origY }()

	// ~900 runes of Turkish text -> >1800 URL-encoded bytes -> triggers POST.
	longTR := strings.Repeat("Türkçe şğüöçİ harfleri uzun URL oluşturur. ", 24)
	res, err := translateTextWithEngine(longTR, "tr", "en", "yandex")
	if err != nil {
		t.Fatalf("yandex POST err: %v", err)
	}
	if !sawPOST.Load() {
		t.Fatalf("expected POST request for long Turkish chunk")
	}
	if gotSrv != "browser_video_translation" || gotQueryLang != "tr-en" {
		t.Fatalf("unexpected POST query params: srv=%q lang=%q", gotSrv, gotQueryLang)
	}
	if res.TranslatedText != "Translated chunk." || res.Engine != classicEngineYandex {
		t.Fatalf("unexpected POST result: %+v", res)
	}
}

func TestLiveSmokeClassicBackends(t *testing.T) {
	if os.Getenv("LIVE_TEST") != "1" {
		t.Skip("set LIVE_TEST=1 to run live backend verification")
	}
	resetClassicTestState()

	// 1. Live Google via TranslateTextWithEngine
	t0 := time.Now()
	resG, err := translateTextWithEngine("All right, I've had it with you idiots!", "auto", "tr", "google")
	if err != nil {
		t.Fatalf("live Google failed: %v", err)
	}
	if resG.TranslatedText == "" || resG.DetectedSource != "en" || resG.Engine != classicEngineGoogle || resG.FallbackFrom != "" {
		t.Fatalf("unexpected live Google result: %+v", resG)
	}
	t.Logf("LIVE Google (%dms): %q (detected=%s)", time.Since(t0).Milliseconds(), resG.TranslatedText, resG.DetectedSource)

	// 2. Live Yandex explicit EN->TR
	t0 = time.Now()
	resYExp, err := translateTextWithEngine("All right, I've had it with you idiots!", "en", "tr", "yandex")
	if err != nil {
		t.Fatalf("live Yandex explicit failed: %v", err)
	}
	if resYExp.TranslatedText == "" || resYExp.Engine != classicEngineYandex || resYExp.FallbackFrom != "" {
		t.Fatalf("unexpected live Yandex explicit result: %+v", resYExp)
	}
	t.Logf("LIVE Yandex explicit (%dms): %q", time.Since(t0).Milliseconds(), resYExp.TranslatedText)

	// 3. Live Yandex auto-detect EN->TR (warm keep-alive)
	t0 = time.Now()
	resYAuto, err := translateTextWithEngine("All right, I've had it with you idiots!", "auto", "tr", "yandex")
	if err != nil {
		t.Fatalf("live Yandex auto failed: %v", err)
	}
	if resYAuto.TranslatedText == "" || resYAuto.DetectedSource != "en" || resYAuto.Engine != classicEngineYandex || resYAuto.FallbackFrom != "" {
		t.Fatalf("unexpected live Yandex auto result: %+v", resYAuto)
	}
	t.Logf("LIVE Yandex auto warm (%dms): %q (detected=%s)", time.Since(t0).Milliseconds(), resYAuto.TranslatedText, resYAuto.DetectedSource)

	// 4. Live Yandex language code mapping (en -> zh-CN)
	t0 = time.Now()
	resYZH, err := translateTextWithEngine("Good morning, my friend.", "en", "zh-CN", "yandex")
	if err != nil {
		t.Fatalf("live Yandex zh-CN failed: %v", err)
	}
	if resYZH.TranslatedText == "" || resYZH.Engine != classicEngineYandex || resYZH.FallbackFrom != "" {
		t.Fatalf("unexpected live Yandex zh-CN result: %+v", resYZH)
	}
	t.Logf("LIVE Yandex zh-CN (%dms): %q", time.Since(t0).Milliseconds(), resYZH.TranslatedText)

	// 5. Live Yandex long text (triggers POST > 1800 bytes + parallel multi-chunk over WinHTTP)
	longTR := strings.Repeat("Bugün hava gerçekten çok güzel ve güneşli, parkta yürüyüş yapmak harika olacak. ", 18)
	t0 = time.Now()
	resYLong, err := translateTextWithEngine(longTR, "auto", "en", "yandex")
	if err != nil {
		t.Fatalf("live Yandex POST/multi-chunk failed: %v", err)
	}
	if len(resYLong.TranslatedText) < 100 || resYLong.DetectedSource != "tr" || resYLong.Engine != classicEngineYandex || resYLong.FallbackFrom != "" {
		t.Fatalf("unexpected live Yandex long result: engine=%s fallback=%s detected=%s len=%d", resYLong.Engine, resYLong.FallbackFrom, resYLong.DetectedSource, len(resYLong.TranslatedText))
	}
	t.Logf("LIVE Yandex POST+chunk (%dms): %d bytes (detected=%s)", time.Since(t0).Milliseconds(), len(resYLong.TranslatedText), resYLong.DetectedSource)
}
