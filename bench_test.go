package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var (
	benchShortText = "The quick brown fox jumps over the lazy dog. Merhaba dünya, bugün hava çok güzel!"
	benchLongASCII = strings.Repeat("The quick brown fox jumps over the lazy dog. Packaging my box with five dozen liquor jugs! Is this a sentence? Yes, it is.\n", 50)
	benchLongUTF8  = strings.Repeat("Türkçe metinlerde ş, ğ, ü, ö, ç, İ karakterleri çok baytlı UTF-8 dizileri oluşturur. Bu cümle çeviri motorunu ve parçalayıcıyı test eder! Gerçekçi mi? Evet.\n", 45)
	benchShortJSON = []byte(`[[["Merhaba dünya, bugün hava çok güzel!","Hello world, the weather is very nice today!",null,null,10]],null,"en",null,null,null,0.98,[],[["en"],null,[0.98],["en"]]]`)
	benchLongJSON  = []byte(`[[` + strings.Repeat(`["Hızlı kahverengi tilki \"tembel\" köpeğin üzerinden atlar.\nSatır iki — \u00e7ok g\u00fczel! ","The quick brown fox jumps over the lazy dog.\nLine two - very nice! ",null,null,10],`, 20) + `["Son cümle.","Last sentence.",null,null,10]],null,"en",null,null,null,0.99,[],[["en"],null,[0.99],["en"]]]`)
	benchLongCap   = strings.Repeat("Şehirlerarası yolculuklarda güzel manzaralar görülür. ", 160)
)

func TestSplitIntoChunks(t *testing.T) {
	if got := splitIntoChunks("hello", 1200); len(got) != 1 || got[0] != "hello" {
		t.Fatalf("short split = %q", got)
	}
	for _, tc := range []struct {
		name string
		text string
	}{
		{"ascii", benchLongASCII},
		{"utf8", benchLongUTF8},
		{"nospace", strings.Repeat("ğ", 2500)},
		{"short_utf8_over_bytes", strings.Repeat("ş", 800)}, // 1600 bytes but 800 runes <= 1200
	} {
		chunks := splitIntoChunks(tc.text, maxChunk)
		if strings.Join(chunks, "") != tc.text {
			t.Fatalf("%s: rejoined mismatch", tc.name)
		}
		for i, c := range chunks {
			if !utf8.ValidString(c) {
				t.Fatalf("%s: chunk %d invalid UTF-8", tc.name, i)
			}
			if utf8.RuneCountInString(c) > maxChunk {
				t.Fatalf("%s: chunk %d exceeds %d runes", tc.name, i, maxChunk)
			}
		}
	}
}

func TestParseTranslateResponse(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		auto     bool
		wantText string
		wantDet  string
		wantErr  error
	}{
		{"short", string(benchShortJSON), true, "Merhaba dünya, bugün hava çok güzel!", "en", nil},
		{"no_auto", string(benchShortJSON), false, "Merhaba dünya, bugün hava çok güzel!", "", nil},
		{"escapes_and_surrogates", `[[["Hi \"world\" \\ / \b\f\n\r\t \u00e7 \uD83D\uDE00","src"]],null,"tr"]`, true, "Hi \"world\" \\ / \b\f\n\r\t ç 😀", "tr", nil},
		{"mixed_segments", `[[["A",null],null,[],["B","b"],{"x":1}],null,"de",123e-4,true,false]`, true, "AB", "de", nil},
		{"empty_arr", `[]`, true, "", "", errNoTranslation},
		{"empty_segs", `[[]]`, true, "", "", errNoTranslation},
		{"null_segs", `[null,null,"en"]`, true, "", "", errNoTranslation},
		{"html_error", `<html>429</html>`, true, "", "", errBadJSON},
		{"truncated", `[[["abc"`, true, "", "", errBadJSON},
		{"trailing_garbage", `[[["abc"]],null,"en"] extra`, true, "", "", errBadJSON},
	}
	for _, tc := range cases {
		gotT, gotD, err := parseTranslateResponse([]byte(tc.body), tc.auto)
		if tc.wantErr != nil {
			if err != tc.wantErr {
				t.Fatalf("%s: err = %v, want %v", tc.name, err, tc.wantErr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: unexpected err: %v", tc.name, err)
		}
		if gotT != tc.wantText || gotD != tc.wantDet {
			t.Fatalf("%s: got (%q, %q), want (%q, %q)", tc.name, gotT, gotD, tc.wantText, tc.wantDet)
		}
	}

	// Cross-check long payload against encoding/json
	gotT, gotD, err := parseTranslateResponse(benchLongJSON, true)
	if err != nil {
		t.Fatalf("long parse err: %v", err)
	}
	var payload []any
	if err := json.Unmarshal(benchLongJSON, &payload); err != nil {
		t.Fatal(err)
	}
	var wantSB strings.Builder
	for _, seg := range payload[0].([]any) {
		wantSB.WriteString(seg.([]any)[0].(string))
	}
	if gotT != wantSB.String() || gotD != payload[2].(string) {
		t.Fatalf("long mismatch: got (%q, %q)", gotT, gotD)
	}
}

func TestBuildTranslateRequestMatchesStdlib(t *testing.T) {
	sample := "Hello world! Türkçe: şğüöçİ & foo=bar+baz/100%~_-."
	got := string(buildTranslateRequest(translateEndpoint, sample, "auto", "tr"))
	q := url.Values{}
	q.Set("client", "gtx")
	q.Set("sl", "auto")
	q.Set("tl", "tr")
	q.Set("dt", "t")
	q.Set("ie", "UTF-8")
	q.Set("oe", "UTF-8")
	q.Set("q", sample)
	// Parse both queries and compare all params identically.
	uGot, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range q {
		if uGot.Query().Get(k) != want[0] {
			t.Fatalf("param %s: got %q, want %q", k, uGot.Query().Get(k), want[0])
		}
	}
}

func TestLRUCacheEvictionAndBudget(t *testing.T) {
	c := newLRUCache[string, int](3, 100)
	c.put("a", 1, 30)
	c.put("b", 2, 30)
	c.put("c", 3, 30)
	if v, ok := c.get("a"); !ok || v != 1 {
		t.Fatalf("expected a=1")
	}
	// Now LRU order: a (head), c, b (tail). Inserting d must evict b.
	c.put("d", 4, 30)
	if _, ok := c.get("b"); ok {
		t.Fatalf("expected b evicted")
	}
	if v, ok := c.get("a"); !ok || v != 1 {
		t.Fatalf("expected a retained")
	}
	// Budget eviction: inserting 80-byte entry must evict older entries until used <= 100.
	c.put("big", 99, 80)
	if c.used > 100 {
		t.Fatalf("budget exceeded: %d", c.used)
	}
	if v, ok := c.get("big"); !ok || v != 99 {
		t.Fatalf("expected big=99")
	}
}

func TestRateGate(t *testing.T) {
	var g rateGate
	waited, err := g.wait(context.Background())
	if waited || err != nil {
		t.Fatalf("fast wait = (%v, %v)", waited, err)
	}
	g.pause(25 * time.Millisecond)
	waited, err = g.wait(context.Background())
	if !waited || err != nil {
		t.Fatalf("paused wait = (%v, %v)", waited, err)
	}
	// Subsequent wait after expiry should be fast again.
	waited, err = g.wait(context.Background())
	if waited || err != nil {
		t.Fatalf("post-expiry wait = (%v, %v)", waited, err)
	}
}

func TestCapSelection(t *testing.T) {
	if got := capSelection("kısa"); got != "kısa" {
		t.Fatalf("unexpected cap: %q", got)
	}
	got := capSelection(benchLongCap)
	if utf8.RuneCountInString(got) != maxSelectionChars || !utf8.ValidString(got) {
		t.Fatalf("expected %d valid runes, got %d", maxSelectionChars, utf8.RuneCountInString(got))
	}
}

func TestParseRetryAfter(t *testing.T) {
	if d := parseRetryAfter("5"); d != 5*time.Second {
		t.Fatalf("seconds = %v", d)
	}
	if d := parseRetryAfter(""); d != 0 {
		t.Fatalf("empty = %v", d)
	}
	if d := parseRetryAfter("-3"); d != 0 {
		t.Fatalf("negative = %v", d)
	}
}

func TestTranslateEndToEndLocal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(benchShortJSON)
	}))
	defer srv.Close()
	orig := translateEndpoint
	translateEndpoint = srv.URL + "/translate_a/single"
	defer func() { translateEndpoint = orig }()

	res, err := translateText("Hello world test unique", "auto", "tr")
	if err != nil {
		t.Fatalf("translateText err: %v", err)
	}
	if res.TranslatedText != "Merhaba dünya, bugün hava çok güzel!" || res.DetectedSource != "en" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestLiveSmoke(t *testing.T) {
	if os.Getenv("LIVE_TEST") != "1" {
		t.Skip("set LIVE_TEST=1 to run live endpoint verification")
	}
	res, err := translateText("Hello world, how are you today?", "auto", "tr")
	if err != nil {
		t.Fatalf("live GET translate failed: %v", err)
	}
	if res.TranslatedText == "" || res.DetectedSource != "en" {
		t.Fatalf("unexpected live GET result: %+v", res)
	}
	t.Logf("LIVE GET: %q (detected=%s)", res.TranslatedText, res.DetectedSource)

	// Long Turkish text triggers POST (>1800 bytes URL) + parallel chunks
	longText := strings.Repeat("Bugün hava gerçekten çok güzel ve güneşli, parkta yürüyüş yapmak harika olacak. ", 18)
	resLong, err := translateText(longText, "tr", "en")
	if err != nil {
		t.Fatalf("live POST/multi-chunk translate failed: %v", err)
	}
	if len(resLong.TranslatedText) < 100 {
		t.Fatalf("unexpected live POST result len=%d", len(resLong.TranslatedText))
	}
	t.Logf("LIVE POST+CHUNK: %d bytes translated", len(resLong.TranslatedText))

	var app App
	mp3b64, err := app.SpeakTTS("Merhaba dünya", "tr")
	if err != nil || len(mp3b64) < 512 {
		t.Fatalf("live TTS failed: err=%v len=%d", err, len(mp3b64))
	}
	t.Logf("LIVE TTS: %d base64 bytes", len(mp3b64))
}

func BenchmarkSplitIntoChunks_Short(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = splitIntoChunks(benchShortText, maxChunk)
	}
}

func BenchmarkSplitIntoChunks_LongASCII(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = splitIntoChunks(benchLongASCII, maxChunk)
	}
}

func BenchmarkSplitIntoChunks_LongUTF8(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = splitIntoChunks(benchLongUTF8, maxChunk)
	}
}

func BenchmarkParseResponse_Short(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_, _, _ = parseTranslateResponse(benchShortJSON, true)
	}
}

func BenchmarkParseResponse_Long(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_, _, _ = parseTranslateResponse(benchLongJSON, true)
	}
}

func BenchmarkBuildQuery_GET(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = buildTranslateRequest(translateEndpoint, benchShortText, "auto", "tr")
	}
}

func BenchmarkBuildQuery_POST(b *testing.B) {
	chunk := benchLongUTF8[:1200]
	b.ReportAllocs()
	for b.Loop() {
		buf := buildTranslateRequest(translateEndpoint, chunk, "auto", "tr")
		_ = buf[len(translateEndpoint)+1:]
	}
}

func BenchmarkTranslateCache_Hit(b *testing.B) {
	k := translateKey{source: "auto", target: "tr", text: benchShortText}
	res := TranslationResult{TranslatedText: "Merhaba dünya", DetectedSource: "en"}
	translateCacheInst.put(k, res, 128)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = translateCacheInst.get(translateKey{source: "auto", target: "tr", text: benchShortText})
	}
}

func BenchmarkTranslateCache_StoreEvict(b *testing.B) {
	keys := make([]translateKey, 128)
	for i := range keys {
		keys[i] = translateKey{
			source: "auto",
			target: "tr",
			text:   strings.Repeat("x", 32) + string(rune('A'+i%26)) + string(rune('a'+i/26)),
		}
	}
	res := TranslationResult{TranslatedText: "translated value", DetectedSource: "en"}
	b.ReportAllocs()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		translateCacheInst.put(keys[i&127], res, 128)
		i++
	}
}

func BenchmarkRateGate_WaitFast(b *testing.B) {
	var g rateGate
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		_, _ = g.wait(ctx)
	}
}

func BenchmarkCapSelection_Long(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = capSelection(benchLongCap)
	}
}

func BenchmarkWinHTTP_LocalGET(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(benchLongJSON)
	}))
	defer srv.Close()

	if st, _, _, err := httpWinHTTP("GET", srv.URL+"/translate_a/single?q=hi", nil); err != nil || st != 200 {
		b.Fatalf("warmup failed: status=%d err=%v", st, err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _, _, _ = httpWinHTTP("GET", srv.URL+"/translate_a/single?q=hi", nil)
	}
}
