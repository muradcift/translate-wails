package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Pooled WinHTTP/SChannel primary transport + net/http fallback.
// Session + per-(host,port,secure) connect handles are cached and refcounted:
// cached handles are never closed while inflight > 0.
type winHTTPConnectKey struct {
	host   string
	port   int
	secure bool
}

var (
	winhttpCache struct {
		mu           sync.Mutex
		session      uintptr
		connects     map[winHTTPConnectKey]uintptr
		inflight     int
		closePending bool
	}

	utf16ChromeUA    = mustUTF16(chromeUA)
	utf16GET         = mustUTF16("GET")
	utf16POST        = mustUTF16("POST")
	utf16Accept      = mustUTF16("Accept: application/json, text/plain, */*")
	utf16PostHeaders = mustUTF16("Accept: application/json, text/plain, */*\r\nContent-Type: application/x-www-form-urlencoded")
)

func mustUTF16(s string) *uint16 {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		panic(err)
	}
	return p
}

func httpGet(rawurl string) (int, []byte, time.Duration, error) {
	if status, body, ra, err := httpWinHTTP("GET", rawurl, nil); err == nil {
		return status, body, ra, nil
	}
	return httpNet(http.MethodGet, rawurl, nil)
}

func httpPostFormBytes(rawurl string, body []byte) (int, []byte, time.Duration, error) {
	if status, respBody, ra, err := httpWinHTTP("POST", rawurl, body); err == nil {
		return status, respBody, ra, nil
	}
	return httpNet(http.MethodPost, rawurl, body)
}

func httpNet(method, rawurl string, body []byte) (int, []byte, time.Duration, error) {
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, rawurl, rdr)
	if err != nil {
		return 0, nil, 0, err
	}
	req.Header.Set("User-Agent", chromeUA)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := translateHTTPClient.Do(req)
	if err != nil {
		return 0, nil, 0, err
	}
	defer resp.Body.Close()
	var ra time.Duration
	if resp.StatusCode == http.StatusTooManyRequests {
		ra = parseRetryAfter(resp.Header.Get("Retry-After"))
	}
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBody))
	if err != nil {
		return 0, nil, 0, err
	}
	return resp.StatusCode, respBody, ra, nil
}

func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if sec, err := strconv.Atoi(value); err == nil {
		if sec <= 0 {
			return 0
		}
		return time.Duration(sec) * time.Second
	}
	if t, err := http.ParseTime(value); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// splitURL parses scheme, host, port, and request URI without allocating a url.URL.
func splitURL(rawurl string) (host string, port int, obj string, secure bool, ok bool) {
	rest := rawurl
	switch {
	case strings.HasPrefix(rest, "https://"):
		secure, port, rest = true, winhttpDefaultHTTPSPort, rest[8:]
	case strings.HasPrefix(rest, "http://"):
		secure, port, rest = false, winhttpDefaultHTTPPort, rest[7:]
	default:
		return "", 0, "", false, false
	}
	slash := strings.IndexByte(rest, '/')
	var hostPort string
	if slash < 0 {
		hostPort, obj = rest, "/"
	} else {
		hostPort, obj = rest[:slash], rest[slash:]
	}
	if hostPort == "" {
		return "", 0, "", false, false
	}
	if colon := strings.LastIndexByte(hostPort, ':'); colon >= 0 && !strings.Contains(hostPort[colon+1:], "]") {
		p, err := strconv.Atoi(hostPort[colon+1:])
		if err != nil || p <= 0 || p > 65535 {
			return "", 0, "", false, false
		}
		port = p
		host = hostPort[:colon]
	} else {
		host = hostPort
	}
	if host == "" {
		return "", 0, "", false, false
	}
	return host, port, obj, secure, true
}

func httpWinHTTP(method, rawurl string, body []byte) (int, []byte, time.Duration, error) {
	host, port, objectName, secure, ok := splitURL(rawurl)
	if !ok {
		return 0, nil, 0, errors.New("bad url")
	}

	// Fast stack UTF-16 encoding for ASCII request URIs (all GET/POST calls).
	var objStack [2048]uint16
	var objPtr *uint16
	if len(objectName) < len(objStack) {
		ascii := true
		for i := 0; i < len(objectName); i++ {
			if objectName[i] >= 0x80 || objectName[i] == 0 {
				ascii = false
				break
			}
			objStack[i] = uint16(objectName[i])
		}
		if ascii {
			objStack[len(objectName)] = 0
			objPtr = &objStack[0]
		}
	}
	if objPtr == nil {
		var err error
		if objPtr, err = windows.UTF16PtrFromString(objectName); err != nil {
			return 0, nil, 0, err
		}
	}

	verbPtr := utf16GET
	hdrPtr := utf16Accept
	if method == "POST" {
		verbPtr = utf16POST
		hdrPtr = utf16PostHeaders
	}

	connect, err := winHTTPBorrow(host, port, secure)
	if err != nil {
		winHTTPInvalidate()
		return 0, nil, 0, err
	}
	// LIFO: winHTTPRelease runs AFTER hRequest is closed.
	defer winHTTPRelease()

	var flags uintptr
	if secure {
		flags = winhttpFlagSecure
	}
	hRequest, _, _ := procWinHttpOpenRequest.Call(
		connect, uintptr(unsafe.Pointer(verbPtr)), uintptr(unsafe.Pointer(objPtr)), 0, 0, 0, flags)
	if hRequest == 0 {
		winHTTPInvalidate()
		return 0, nil, 0, errors.New("WinHttpOpenRequest failed")
	}
	defer procWinHttpCloseHandle.Call(hRequest)

	r, _, _ := procWinHttpAddRequestHeaders.Call(
		hRequest, uintptr(unsafe.Pointer(hdrPtr)), uintptr(0xFFFFFFFF), winhttpAddreqAddIfNew)
	if r == 0 {
		winHTTPInvalidate()
		return 0, nil, 0, errors.New("WinHttpAddRequestHeaders failed")
	}

	var bodyPtr uintptr
	if len(body) > 0 {
		bodyPtr = uintptr(unsafe.Pointer(&body[0]))
	}
	r, _, _ = procWinHttpSendRequest.Call(hRequest, 0, 0, bodyPtr, uintptr(len(body)), uintptr(len(body)), 0)
	if r == 0 {
		winHTTPInvalidate()
		return 0, nil, 0, errors.New("WinHttpSendRequest failed")
	}
	if r, _, _ = procWinHttpReceiveResponse.Call(hRequest, 0); r == 0 {
		winHTTPInvalidate()
		return 0, nil, 0, errors.New("WinHttpReceiveResponse failed")
	}

	var status uint32
	statusLen := uint32(4)
	r, _, _ = procWinHttpQueryHeaders.Call(
		hRequest, winhttpQueryStatusCode|winhttpQueryFlagNumber, 0,
		uintptr(unsafe.Pointer(&status)), uintptr(unsafe.Pointer(&statusLen)), 0)
	if r == 0 {
		winHTTPInvalidate()
		return 0, nil, 0, errors.New("WinHttpQueryHeaders failed")
	}

	var retryAfter time.Duration
	if status == http.StatusTooManyRequests {
		var raBuf [64]uint16
		raLen := uint32(len(raBuf) * 2)
		r, _, _ = procWinHttpQueryHeaders.Call(
			hRequest, winhttpQueryRetryAfter, 0,
			uintptr(unsafe.Pointer(&raBuf[0])), uintptr(unsafe.Pointer(&raLen)), 0)
		if r != 0 && raLen <= uint32(len(raBuf)*2) {
			retryAfter = parseRetryAfter(syscall.UTF16ToString(raBuf[:]))
		}
	}

	// Read directly into respBody (grow in place, zero per-chunk temp slices).
	var respBody []byte
	for {
		var avail uint32
		if r, _, _ = procWinHttpQueryDataAvailable.Call(hRequest, uintptr(unsafe.Pointer(&avail))); r == 0 {
			winHTTPInvalidate()
			return 0, nil, 0, errors.New("WinHttpQueryDataAvailable failed")
		}
		if avail == 0 {
			break
		}
		off := len(respBody)
		need := off + int(avail)
		if uint64(need) > maxHTTPBody {
			return 0, nil, 0, errors.New("response too large")
		}
		if cap(respBody) < need {
			newCap := max(cap(respBody)*2, need, 2048)
			nb := make([]byte, off, newCap)
			copy(nb, respBody)
			respBody = nb
		}
		dst := respBody[off:need]
		var got uint32
		r, _, _ = procWinHttpReadData.Call(
			hRequest, uintptr(unsafe.Pointer(&dst[0])), uintptr(avail), uintptr(unsafe.Pointer(&got)))
		if r == 0 {
			winHTTPInvalidate()
			return 0, nil, 0, errors.New("WinHttpReadData failed")
		}
		if got == 0 {
			break
		}
		respBody = respBody[:off+int(got)]
		if got < avail {
			break
		}
	}
	return int(status), respBody, retryAfter, nil
}

func winHTTPBorrow(host string, port int, secure bool) (uintptr, error) {
	c := &winhttpCache
	c.mu.Lock()

	if c.closePending && c.inflight == 0 {
		closeCachedHandlesLocked()
	}
	if c.session == 0 {
		h, _, _ := procWinHttpOpen.Call(uintptr(unsafe.Pointer(utf16ChromeUA)), winhttpAccessAutomaticProxy, 0, 0, 0)
		if h == 0 {
			c.mu.Unlock()
			return 0, errors.New("WinHttpOpen failed")
		}
		procWinHttpSetTimeouts.Call(h, 10000, 10000, 10000, 15000)
		// Best-effort transparent gzip/deflate + HTTP/2 multiplexing (safe no-op if unsupported).
		optDecomp := uint32(winhttpDecompressAll)
		procWinHttpSetOption.Call(h, winhttpOptDecompression, uintptr(unsafe.Pointer(&optDecomp)), 4)
		optH2 := uint32(winhttpProtoHTTP2)
		procWinHttpSetOption.Call(h, winhttpOptHTTPProtocol, uintptr(unsafe.Pointer(&optH2)), 4)
		c.session = h
	}
	if c.connects == nil {
		c.connects = make(map[winHTTPConnectKey]uintptr, 2)
	}
	key := winHTTPConnectKey{host: host, port: port, secure: secure}
	hConn := c.connects[key]
	if hConn == 0 {
		hostPtr, err := windows.UTF16PtrFromString(host)
		if err != nil {
			c.mu.Unlock()
			return 0, err
		}
		hConn, _, _ = procWinHttpConnect.Call(c.session, uintptr(unsafe.Pointer(hostPtr)), uintptr(port), 0)
		if hConn == 0 {
			c.closePending = true
			if c.inflight == 0 {
				closeCachedHandlesLocked()
			}
			c.mu.Unlock()
			return 0, errors.New("WinHttpConnect failed")
		}
		c.connects[key] = hConn
	}
	c.inflight++
	c.mu.Unlock()
	return hConn, nil
}

func winHTTPRelease() {
	c := &winhttpCache
	c.mu.Lock()
	if c.inflight > 0 {
		c.inflight--
	}
	if c.closePending && c.inflight == 0 {
		closeCachedHandlesLocked()
	}
	c.mu.Unlock()
}

func winHTTPInvalidate() {
	c := &winhttpCache
	c.mu.Lock()
	c.closePending = true
	if c.inflight == 0 {
		closeCachedHandlesLocked()
	}
	c.mu.Unlock()
}

func closeCachedHandlesLocked() {
	c := &winhttpCache
	for _, v := range c.connects {
		procWinHttpCloseHandle.Call(v)
	}
	c.connects = nil
	if c.session != 0 {
		procWinHttpCloseHandle.Call(c.session)
		c.session = 0
	}
	c.closePending = false
}
