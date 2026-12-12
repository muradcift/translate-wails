package main

import (
	"encoding/binary"
	"errors"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	maxSelectionChars = 5000
	copyPollWindow    = 400 * time.Millisecond
)

type keyStroke struct {
	vk uint16
	up bool
}

func openClipboard() bool {
	for range 10 {
		if r, _, _ := procOpenClipboard.Call(0); r != 0 {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func setClipboardText(text string) error {
	if text == "" {
		return nil
	}
	u16, err := windows.UTF16FromString(text)
	if err != nil {
		return err
	}
	size := uintptr(len(u16)) * 2
	if !openClipboard() {
		return errors.New("could not open the clipboard")
	}
	defer procCloseClipboard.Call()
	if r, _, _ := procEmptyClipboard.Call(); r == 0 {
		return errors.New("could not empty the clipboard")
	}
	h, _, _ := procGlobalAlloc.Call(gmemMoveable, size)
	if h == 0 {
		return errors.New("could not allocate clipboard memory")
	}
	owned := false
	defer func() {
		if !owned {
			procGlobalFree.Call(h)
		}
	}()
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return errors.New("could not lock clipboard memory")
	}
	procRtlMoveMemory.Call(p, uintptr(unsafe.Pointer(&u16[0])), size)
	procGlobalUnlock.Call(h)
	if r, _, _ := procSetClipboardData.Call(cfUnicodetext, h); r == 0 {
		return errors.New("could not set clipboard data")
	}
	owned = true
	return nil
}

func getClipboardText(maxUnits int) (string, bool) {
	if r, _, _ := procIsClipboardFormatAvailable.Call(cfUnicodetext); r == 0 || !openClipboard() {
		return "", false
	}
	defer procCloseClipboard.Call()
	h, _, _ := procGetClipboardData.Call(cfUnicodetext)
	if h == 0 {
		return "", false
	}
	sz, _, _ := procGlobalSize.Call(h)
	if sz < 2 || sz > 1<<27 {
		return "", false
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return "", false
	}
	defer procGlobalUnlock.Call(h)
	n := min(int(sz/2), 1<<26)
	if maxUnits > 0 && n > maxUnits {
		n = maxUnits
	}
	if n <= 0 {
		return "", false
	}
	buf := make([]uint16, n)
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), p, uintptr(n*2))
	return windows.UTF16ToString(buf), true
}

func getClipboardSequenceNumber() uint32 {
	r, _, _ := procGetClipboardSequenceNumber.Call()
	return uint32(r)
}

// capSelection truncates s to maxSelectionChars runes with zero allocation.
func capSelection(s string) string {
	if len(s) <= maxSelectionChars {
		return s
	}
	off, _ := advanceRunes(s, maxSelectionChars)
	return s[:off]
}

// Clipboard-only selection capture (no UIA / no COM): snapshot -> Ctrl+C ->
// sequence-number poll -> read -> restore.
func captureSelection() string {
	before, _ := getClipboardText(0)
	seqBefore := getClipboardSequenceNumber()
	sendCtrlC()

	copied := false
	deadline := time.Now().Add(copyPollWindow)
	delays := [4]time.Duration{2 * time.Millisecond, 4 * time.Millisecond, 8 * time.Millisecond, 16 * time.Millisecond}
	di := 0
	for {
		if getClipboardSequenceNumber() != seqBefore {
			copied = true
			break
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			break
		}
		d := min(delays[di], rem)
		if di < len(delays)-1 {
			di++
		}
		time.Sleep(d)
	}
	if !copied {
		return ""
	}
	// Cap UTF-16 read to 32768 units (covers 5000+ runes including surrogate pairs & whitespace).
	after, ok := getClipboardText(32768)
	if !ok {
		return ""
	}
	seqAfter := getClipboardSequenceNumber()
	s := strings.TrimSpace(after)
	if s == "" {
		return ""
	}
	if before != "" && getClipboardSequenceNumber() == seqAfter {
		_ = setClipboardText(before)
	}
	return capSelection(s)
}

// sendKeys synthesizes up to 8 keyboard events with zero heap allocation.
func sendKeys(keys ...keyStroke) {
	if len(keys) == 0 {
		return
	}
	var stack [8 * inputSize]byte
	var buf []byte
	if len(keys) <= 8 {
		buf = stack[:len(keys)*inputSize]
	} else {
		buf = make([]byte, len(keys)*inputSize)
	}
	for i, k := range keys {
		off := i * inputSize
		binary.LittleEndian.PutUint32(buf[off:], inputKeyboard)
		binary.LittleEndian.PutUint16(buf[off+8:], k.vk)
		if k.up {
			binary.LittleEndian.PutUint32(buf[off+12:], keyeventfKeyup)
		}
	}
	procSendInput.Call(uintptr(len(keys)), uintptr(unsafe.Pointer(&buf[0])), inputSize)
}

func sendCtrlC() {
	sendKeys(
		keyStroke{vkMenu, true},
		keyStroke{vkShift, true},
		keyStroke{vkLwin, true},
		keyStroke{vkRwin, true},
	)
	time.Sleep(20 * time.Millisecond)
	sendKeys(
		keyStroke{vkControl, false},
		keyStroke{vkC, false},
		keyStroke{vkC, true},
		keyStroke{vkControl, true},
	)
}
