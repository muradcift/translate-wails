package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math/bits"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

const (
	chromeUA             = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36"
	maxChunk             = 1200
	maxChunks            = 60
	maxURLLen            = 1800
	translateConcurrency = 3
)

var (
	translateEndpoint   = "https://translate.googleapis.com/translate_a/single"
	ttsEndpoint         = "https://translate.googleapis.com/translate_tts"
	translateHTTPClient = &http.Client{Timeout: 15 * time.Second}

	errRateLimited   = errors.New("Rate limited by Google. Wait a moment and try again.")
	errBadJSON       = errors.New("Unexpected server response. Try again shortly.")
	errNoTranslation = errors.New("The server response did not contain a translation.")
	errTextTooLong   = errors.New("Text is too long. Shorten it to continue.")

	translateCacheInst = newLRUCache[translateKey, TranslationResult](64, 2*1024*1024)
	ttsCacheInst       = newLRUCache[ttsKey, string](16, 512*1024)
)

type translateKey struct{ engine, source, target, text string }
type ttsKey struct{ lang, text string }

type chunkResult struct {
	translated string
	detected   string
}

// advanceRunes advances up to max UTF-8 runes in s using 8-byte SWAR POPCNT
// (counts non-continuation bytes in 8-byte blocks for both ASCII and multibyte UTF-8).
func advanceRunes(s string, max int) (int, bool) {
	i, n, r := 0, len(s), 0
	for r+8 <= max && i+8 <= n {
		w := uint64(s[i]) | uint64(s[i+1])<<8 | uint64(s[i+2])<<16 | uint64(s[i+3])<<24 |
			uint64(s[i+4])<<32 | uint64(s[i+5])<<40 | uint64(s[i+6])<<48 | uint64(s[i+7])<<56
		cont := bits.OnesCount64(w & ^(w << 1) & 0x8080808080808080)
		r += 8 - cont
		i += 8
	}
	for r < max && i < n {
		if s[i]&0xC0 != 0x80 {
			r++
		}
		i++
	}
	for i < n && s[i]&0xC0 == 0x80 {
		i++
	}
	return i, i >= n
}

// splitIntoChunks splits text into zero-copy slices of at most limit runes,
// preferring sentence boundaries (". ", "! ", "? ", "\n"), then spaces, then hard cuts.
func splitIntoChunks(text string, limit int) []string {
	if len(text) <= limit {
		return []string{text}
	}
	winBytes, done := advanceRunes(text, limit)
	if done {
		return []string{text}
	}
	chunks := make([]string, 0, len(text)/limit+2)
	start := 0
	half := limit / 2
	for {
		window := text[start : start+winBytes]
		cut, lastSpace := -1, -1
		for i := len(window) - 1; i >= 0; i-- {
			b := window[i]
			if b == '\n' {
				cut = i
				break
			}
			if b == ' ' {
				if lastSpace < 0 {
					lastSpace = i
				}
				if i > 0 {
					if p := window[i-1]; p == '.' || p == '!' || p == '?' {
						cut = i - 1
						break
					}
				}
			}
		}
		if cut < half && lastSpace >= 0 {
			cut = lastSpace
		}
		end := winBytes
		if cut > 0 {
			end = cut + 1
		}
		chunks = append(chunks, text[start:start+end])
		start += end
		if start >= len(text) {
			break
		}
		if len(text)-start <= limit {
			chunks = append(chunks, text[start:])
			break
		}
		winBytes, done = advanceRunes(text[start:], limit)
		if done {
			chunks = append(chunks, text[start:])
			break
		}
	}
	return chunks
}

// Single-pass RFC 3986 / x-www-form-urlencoded query builder (no url.Values map or sort).
const upperHex = "0123456789ABCDEF"

var queryUnescaped = [256]bool{
	'A': true, 'B': true, 'C': true, 'D': true, 'E': true, 'F': true, 'G': true, 'H': true,
	'I': true, 'J': true, 'K': true, 'L': true, 'M': true, 'N': true, 'O': true, 'P': true,
	'Q': true, 'R': true, 'S': true, 'T': true, 'U': true, 'V': true, 'W': true, 'X': true,
	'Y': true, 'Z': true, 'a': true, 'b': true, 'c': true, 'd': true, 'e': true, 'f': true,
	'g': true, 'h': true, 'i': true, 'j': true, 'k': true, 'l': true, 'm': true, 'n': true,
	'o': true, 'p': true, 'q': true, 'r': true, 's': true, 't': true, 'u': true, 'v': true,
	'w': true, 'x': true, 'y': true, 'z': true, '0': true, '1': true, '2': true, '3': true,
	'4': true, '5': true, '6': true, '7': true, '8': true, '9': true,
	'-': true, '_': true, '.': true, '~': true,
}

func appendQueryEscaped(dst []byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if queryUnescaped[c] {
			dst = append(dst, c)
		} else if c == ' ' {
			dst = append(dst, '+')
		} else {
			dst = append(dst, '%', upperHex[c>>4], upperHex[c&15])
		}
	}
	return dst
}

// buildTranslateRequest builds "endpoint?query" in a single buffer; callers
// slice off the query portion for POST without re-encoding.
func buildTranslateRequest(endpoint, chunk, source, target string) []byte {
	buf := make([]byte, 0, len(endpoint)+64+len(chunk)*2)
	buf = append(buf, endpoint...)
	buf = append(buf, "?client=gtx&dt=t&ie=UTF-8&oe=UTF-8&sl="...)
	buf = appendQueryEscaped(buf, source)
	buf = append(buf, "&tl="...)
	buf = appendQueryEscaped(buf, target)
	buf = append(buf, "&q="...)
	return appendQueryEscaped(buf, chunk)
}

func buildTTSURL(endpoint, text, lang string) string {
	buf := make([]byte, 0, len(endpoint)+48+len(text)*3/2)
	buf = append(buf, endpoint...)
	buf = append(buf, "?client=gtx&ie=UTF-8&tl="...)
	buf = appendQueryEscaped(buf, lang)
	buf = append(buf, "&q="...)
	buf = appendQueryEscaped(buf, text)
	return unsafe.String(&buf[0], len(buf))
}

// Zero-allocation streaming JSON extractor for Google Translate's /translate_a/single
// payload: extracts payload[0][*][0] into translated and payload[2] into detected
// while strictly validating JSON syntax.
type jsonScanner struct {
	b []byte
	i int
}

func (s *jsonScanner) peek() byte {
	for s.i < len(s.b) {
		if c := s.b[s.i]; c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			return c
		}
		s.i++
	}
	return 0
}

func (s *jsonScanner) eat(ch byte) bool {
	if s.peek() != ch {
		return false
	}
	s.i++
	return true
}

func parseHex4(b []byte) (rune, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var r rune
	for j := range 4 {
		c := b[j]
		switch {
		case c >= '0' && c <= '9':
			r = r<<4 | rune(c-'0')
		case c >= 'a' && c <= 'f':
			r = r<<4 | rune(c-'a'+10)
		case c >= 'A' && c <= 'F':
			r = r<<4 | rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	return r, true
}

var jsonEscByte = [256]byte{'"': '"', '\\': '\\', '/': '/', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t'}

func (s *jsonScanner) readString(dst *strings.Builder) bool {
	b, i, n := s.b, s.i, len(s.b)
	if i >= n || b[i] != '"' {
		return false
	}
	i++
	start := i
	for i < n {
		c := b[i]
		if c == '"' {
			if dst != nil {
				dst.Write(b[start:i])
			}
			s.i = i + 1
			return true
		}
		if c < 0x20 {
			return false
		}
		if c == '\\' {
			if dst != nil {
				dst.Write(b[start:i])
			}
			if i+1 >= n {
				return false
			}
			esc := b[i+1]
			i += 2
			if rep := jsonEscByte[esc]; rep != 0 {
				if dst != nil {
					dst.WriteByte(rep)
				}
			} else if esc == 'u' {
				r, ok := parseHex4(b[i:])
				if !ok {
					return false
				}
				i += 4
				if utf16.IsSurrogate(r) && i+6 <= n && b[i] == '\\' && b[i+1] == 'u' {
					if r2, ok2 := parseHex4(b[i+2:]); ok2 {
						r = utf16.DecodeRune(r, r2)
						i += 6
					}
				}
				if dst != nil {
					dst.WriteRune(r)
				}
			} else {
				return false
			}
			start = i
			continue
		}
		i++
	}
	return false
}

func (s *jsonScanner) skipDigits() bool {
	start := s.i
	for s.i < len(s.b) && s.b[s.i] >= '0' && s.b[s.i] <= '9' {
		s.i++
	}
	return s.i > start
}

func (s *jsonScanner) skipValue(depth int) bool {
	if depth > 64 {
		return false
	}
	switch s.peek() {
	case '"':
		return s.readString(nil)
	case '[':
		s.i++
		if s.eat(']') {
			return true
		}
		for s.skipValue(depth + 1) {
			if s.eat(']') {
				return true
			}
			if !s.eat(',') {
				return false
			}
		}
		return false
	case '{':
		s.i++
		if s.eat('}') {
			return true
		}
		for s.peek() == '"' && s.readString(nil) && s.eat(':') && s.skipValue(depth+1) {
			if s.eat('}') {
				return true
			}
			if !s.eat(',') {
				return false
			}
		}
		return false
	case 't':
		if s.i+4 <= len(s.b) && string(s.b[s.i:s.i+4]) == "true" {
			s.i += 4
			return true
		}
		return false
	case 'f':
		if s.i+5 <= len(s.b) && string(s.b[s.i:s.i+5]) == "false" {
			s.i += 5
			return true
		}
		return false
	case 'n':
		if s.i+4 <= len(s.b) && string(s.b[s.i:s.i+4]) == "null" {
			s.i += 4
			return true
		}
		return false
	default:
		if s.i < len(s.b) && s.b[s.i] == '-' {
			s.i++
		}
		if s.i >= len(s.b) {
			return false
		}
		if s.b[s.i] == '0' {
			s.i++
		} else if !s.skipDigits() {
			return false
		}
		if s.i < len(s.b) && s.b[s.i] == '.' {
			s.i++
			if !s.skipDigits() {
				return false
			}
		}
		if s.i < len(s.b) && (s.b[s.i] == 'e' || s.b[s.i] == 'E') {
			s.i++
			if s.i < len(s.b) && (s.b[s.i] == '+' || s.b[s.i] == '-') {
				s.i++
			}
			if !s.skipDigits() {
				return false
			}
		}
		return true
	}
}

func (s *jsonScanner) skipArrayTail(depth int) bool {
	for !s.eat(']') {
		if !s.eat(',') || !s.skipValue(depth) {
			return false
		}
	}
	return true
}

func parseTranslateResponse(body []byte, wantDetected bool) (string, string, error) {
	sc := jsonScanner{b: body}
	if !sc.eat('[') {
		return "", "", errBadJSON
	}
	if sc.eat(']') {
		if sc.peek() != 0 {
			return "", "", errBadJSON
		}
		return "", "", errNoTranslation
	}

	var sb strings.Builder
	hasSegments := false
	if sc.eat('[') {
		sb.Grow(len(body) / 2)
		if !sc.eat(']') {
			hasSegments = true
			for {
				if sc.eat('[') {
					if !sc.eat(']') {
						if sc.peek() == '"' {
							if !sc.readString(&sb) {
								return "", "", errBadJSON
							}
						} else if !sc.skipValue(2) {
							return "", "", errBadJSON
						}
						if !sc.skipArrayTail(2) {
							return "", "", errBadJSON
						}
					}
				} else if !sc.skipValue(1) {
					return "", "", errBadJSON
				}
				if sc.eat(']') {
					break
				}
				if !sc.eat(',') {
					return "", "", errBadJSON
				}
			}
		}
	} else if !sc.skipValue(1) {
		return "", "", errBadJSON
	}

	var detected string
	for elemIdx := 1; !sc.eat(']'); elemIdx++ {
		if !sc.eat(',') {
			return "", "", errBadJSON
		}
		if elemIdx == 2 && wantDetected && sc.peek() == '"' {
			var db strings.Builder
			if !sc.readString(&db) {
				return "", "", errBadJSON
			}
			detected = db.String()
		} else if !sc.skipValue(1) {
			return "", "", errBadJSON
		}
	}
	if sc.peek() != 0 {
		return "", "", errBadJSON
	}
	if !hasSegments || sb.Len() == 0 {
		return "", "", errNoTranslation
	}
	return sb.String(), detected, nil
}

func translateChunk(ctx context.Context, chunk, source, target string) (chunkResult, error) {
	waited, err := sharedRateGate.wait(ctx)
	if err != nil {
		return chunkResult{}, err
	}
	if waited {
		if err := sleepJitter(ctx, rateGateJitterMax); err != nil {
			return chunkResult{}, err
		}
	}

	reqBuf := buildTranslateRequest(translateEndpoint, chunk, source, target)
	var status int
	var body []byte
	var retryAfter time.Duration
	if len(reqBuf) > maxURLLen {
		status, body, retryAfter, err = httpPostFormBytes(translateEndpoint, reqBuf[len(translateEndpoint)+1:])
	} else {
		status, body, retryAfter, err = httpGet(unsafe.String(&reqBuf[0], len(reqBuf)))
	}
	if err != nil {
		return chunkResult{}, errors.New("Network error: could not reach the translation service.")
	}
	if status == http.StatusTooManyRequests {
		sharedRateGate.pause(rateGateCooldown(retryAfter))
		return chunkResult{}, errRateLimited
	}
	if status != http.StatusOK {
		return chunkResult{}, fmt.Errorf("Translation failed (HTTP %d).", status)
	}
	translated, detected, err := parseTranslateResponse(body, source == "auto")
	if err != nil {
		return chunkResult{}, err
	}
	return chunkResult{translated: translated, detected: detected}, nil
}

func translateChunkRetry(ctx context.Context, chunk, source, target string) (chunkResult, error) {
	delays := [2]time.Duration{500 * time.Millisecond, 1200 * time.Millisecond}
	res, err := translateChunk(ctx, chunk, source, target)
	if err == nil || !errors.Is(err, errRateLimited) {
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
		res, err = translateChunk(ctx, chunk, source, target)
		if err == nil || !errors.Is(err, errRateLimited) {
			return res, err
		}
	}
	return chunkResult{}, errRateLimited
}

type chunkTranslateFunc func(ctx context.Context, chunk, source, target string) (chunkResult, error)

func translateText(text, source, target string) (TranslationResult, error) {
	return translateChunks(classicEngineGoogle, text, source, target, translateChunkRetry)
}

func translateChunks(engine, text, source, target string, translateOne chunkTranslateFunc) (TranslationResult, error) {
	if strings.TrimSpace(text) == "" {
		return TranslationResult{}, nil
	}
	key := translateKey{engine: engine, source: source, target: target, text: text}
	if r, ok := translateCacheInst.get(key); ok {
		return r, nil
	}
	if len(text) > maxChunk*maxChunks && utf8.RuneCountInString(text) > maxChunk*maxChunks {
		return TranslationResult{}, errTextTooLong
	}
	chunks := splitIntoChunks(text, maxChunk)
	if len(chunks) > maxChunks {
		return TranslationResult{}, errTextTooLong
	}

	// Single-chunk fast path (no slice, no WaitGroup, no channel).
	if len(chunks) == 1 {
		r0, err := translateOne(context.Background(), chunks[0], source, target)
		if err != nil {
			return TranslationResult{}, err
		}
		final := TranslationResult{TranslatedText: r0.translated, DetectedSource: r0.detected, Engine: engine}
		translateCacheInst.put(key, final, len(engine)+len(source)+len(target)+len(text)+len(final.TranslatedText)+len(final.DetectedSource)+64)
		return final, nil
	}

	results := make([]chunkResult, len(chunks))
	r0, err := translateOne(context.Background(), chunks[0], source, target)
	if err != nil {
		return TranslationResult{}, err
	}
	results[0] = r0

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sem := make(chan struct{}, translateConcurrency)
	var wg sync.WaitGroup
	errCh := make(chan error, 1)

	for i := 1; i < len(chunks); i++ {
		wg.Add(1)
		idx := i
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			t := time.NewTimer(40 * time.Millisecond)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				<-sem
				return
			}
			res, err := translateOne(ctx, chunks[idx], source, target)
			<-sem
			if err != nil {
				if ctx.Err() == nil {
					cancel()
					select {
					case errCh <- err:
					default:
					}
				}
				return
			}
			results[idx] = res
		}()
	}
	wg.Wait()
	select {
	case e := <-errCh:
		return TranslationResult{}, e
	default:
	}

	totalLen := 0
	for _, r := range results {
		totalLen += len(r.translated)
	}
	var sb strings.Builder
	sb.Grow(totalLen)
	var detected string
	for _, r := range results {
		sb.WriteString(r.translated)
		if detected == "" && r.detected != "" {
			detected = r.detected
		}
	}
	final := TranslationResult{TranslatedText: sb.String(), DetectedSource: detected, Engine: engine}
	translateCacheInst.put(key, final, len(engine)+len(source)+len(target)+len(text)+len(final.TranslatedText)+len(final.DetectedSource)+64)
	return final, nil
}

// SpeakTTS returns one TTS chunk as base64-encoded MP3 audio (cached in LRU).
func (a *App) SpeakTTS(text, lang string) (string, error) {
	if text == "" || lang == "" {
		return "", errors.New("TTS: empty text or language")
	}
	if len(text) > 1000 && utf8.RuneCountInString(text) > 1000 {
		return "", errors.New("TTS: text too long")
	}
	key := ttsKey{lang: lang, text: text}
	if cached, ok := ttsCacheInst.get(key); ok {
		return cached, nil
	}
	if waited, _ := sharedRateGate.wait(context.Background()); waited {
		_ = sleepJitter(context.Background(), rateGateJitterMax)
	}
	status, body, retryAfter, err := httpGet(buildTTSURL(ttsEndpoint, text, lang))
	if err != nil {
		return "", errors.New("TTS network error")
	}
	if status == http.StatusTooManyRequests {
		sharedRateGate.pause(rateGateCooldown(retryAfter))
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("TTS HTTP %d", status)
	}
	if len(body) < 512 {
		return "", errors.New("TTS payload too small")
	}
	encoded := base64.StdEncoding.EncodeToString(body)
	ttsCacheInst.put(key, encoded, len(lang)+len(text)+len(encoded)+64)
	return encoded, nil
}
