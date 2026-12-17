//go:build windows

package main

import (
	"encoding/binary"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type clipItem struct {
	kind byte
	data []byte
}

type pendingClip struct {
	kind  byte
	text  []uint16
	dib   []byte
	png   []byte
	files []string
}

var (
	pngFormat, excludeFormat uintptr
	dropEffectFormat         uintptr
	localClipGen             atomic.Uint64 // clipboard changes made on this laptop
	clipMu                   sync.Mutex
	fromPeerHash             [32]byte
	lastSentHash             [32]byte
	pending                  *pendingClip
	clipOut                  = make(chan clipItem, 2)
)

func registerFormat(name string) uintptr {
	r, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(u16p(name))))
	return r
}

func avail(f uintptr) bool {
	r, _, _ := procIsClipboardFormatAvailable.Call(f)
	return r != 0
}

func openClipboard(hwnd uintptr) bool {
	for i := 0; i < 25; i++ { // another app may hold it for a moment
		if r, _, _ := procOpenClipboard.Call(hwnd); r != 0 {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func getGlobal(format uintptr) []byte {
	h, _, _ := procGetClipboardData.Call(format)
	if h == 0 {
		return nil
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return nil
	}
	defer procGlobalUnlock.Call(h)
	n, _, _ := procGlobalSize.Call(h)
	if n == 0 || n > maxClip {
		return nil
	}
	out := make([]byte, n)
	copy(out, unsafe.Slice((*byte)(unsafe.Pointer(p)), n))
	return out
}

func setGlobal(format uintptr, b []byte) {
	h, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(b)))
	if h == 0 {
		return
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		procGlobalFree.Call(h)
		return
	}
	copy(unsafe.Slice((*byte)(unsafe.Pointer(p)), len(b)), b)
	procGlobalUnlock.Call(h)
	if r, _, _ := procSetClipboardData.Call(format, h); r == 0 {
		procGlobalFree.Call(h)
	}
}

// onClipboardUpdate runs on the UI thread: copy the raw bytes out quickly,
// release the clipboard, convert and send in the background.
func onClipboardUpdate(hwnd uintptr) {
	if owner, _, _ := procGetClipboardOwner.Call(); owner == hwnd {
		return // we just set it from the PC
	}
	localClipGen.Add(1)
	recvJanitor.clipboardChanged()
	if cfg.Load().Paused || !connected.Load() {
		fileOut.cancel()
		return
	}
	if excludeFormat != 0 && avail(excludeFormat) {
		fileOut.cancel()
		return // password managers mark secrets this way
	}
	if avail(cfHDROP) { // files copied in Explorer
		if !openClipboard(hwnd) {
			logf("clipboard busy, copied files not sent")
			return
		}
		raw := getGlobal(cfHDROP)
		procCloseClipboard.Call()
		if paths := parseDropFiles(raw); len(paths) > 0 {
			fileOut.send(curFilePeer.Load(), paths, notifyFiles)
		}
		return
	}
	fileOut.cancel()
	var kind byte
	var raw []byte
	isDIB := false
	switch {
	case avail(cfUnicodeText):
		kind = mClipText
	case pngFormat != 0 && avail(pngFormat):
		kind = mClipPNG
	case avail(cfDIB):
		kind, isDIB = mClipPNG, true
	default:
		return
	}
	if !openClipboard(hwnd) {
		logf("clipboard busy, change not sent")
		return
	}
	switch {
	case kind == mClipText:
		raw = getGlobal(cfUnicodeText)
	case isDIB:
		raw = getGlobal(cfDIB)
	default:
		raw = getGlobal(pngFormat)
	}
	procCloseClipboard.Call()
	if len(raw) == 0 {
		return
	}
	go func() {
		data := raw
		switch {
		case kind == mClipText:
			u := make([]uint16, len(raw)/2)
			for i := range u {
				u[i] = binary.LittleEndian.Uint16(raw[2*i:])
			}
			s := strings.ReplaceAll(windows.UTF16ToString(u), "\r\n", "\n")
			if s == "" {
				return
			}
			data = []byte(s)
		case isDIB:
			p, err := dibToPNG(raw)
			if err != nil {
				logf("clipboard image not sent: %v", err)
				return
			}
			data = p
		}
		if len(data) > maxClip {
			logf("clipboard item too large (%d bytes), not sent", len(data))
			return
		}
		h := clipHash(kind, data)
		clipMu.Lock()
		if h == fromPeerHash || h == lastSentHash {
			clipMu.Unlock()
			return
		}
		lastSentHash = h
		clipMu.Unlock()
		select {
		case clipOut <- clipItem{kind, data}:
		default:
			logf("clipboard send queue full, item dropped")
		}
	}()
}

// deliverClip prepares an item from the PC off the UI thread, then asks the UI
// thread to place it on the clipboard.
func deliverClip(kind byte, p []byte) {
	pc := &pendingClip{kind: kind}
	if kind == mClipText {
		s := strings.ReplaceAll(strings.ReplaceAll(string(p), "\r\n", "\n"), "\n", "\r\n")
		s = strings.ReplaceAll(s, "\x00", "")
		u, err := windows.UTF16FromString(s)
		if err != nil {
			return
		}
		pc.text = u
	} else {
		dib, err := pngToDIB(p)
		if err != nil {
			logf("clipboard image from PC not usable: %v", err)
			return
		}
		pc.dib, pc.png = dib, p
	}
	h := clipHash(kind, p)
	clipMu.Lock()
	pending, fromPeerHash, lastSentHash = pc, h, h
	clipMu.Unlock()
	procPostMessageW.Call(captureHwnd.Load(), wmAppSetClip, 0, 0)
}

// deliverFiles asks the UI thread to put received files on the clipboard, so
// Paste in Explorer copies them.
func deliverFiles(paths []string) {
	clipMu.Lock()
	pending = &pendingClip{kind: mClipFiles, files: paths}
	clipMu.Unlock()
	procPostMessageW.Call(captureHwnd.Load(), wmAppSetClip, 0, 0)
}

func applyPendingClip(hwnd uintptr) {
	clipMu.Lock()
	pc := pending
	pending = nil
	clipMu.Unlock()
	if pc == nil {
		return
	}
	if !openClipboard(hwnd) {
		logf("clipboard busy, item from PC not applied")
		return
	}
	defer procCloseClipboard.Call()
	procEmptyClipboard.Call()
	if pc.kind == mClipFiles {
		setGlobal(cfHDROP, makeDropFiles(pc.files))
		if dropEffectFormat != 0 {
			setGlobal(dropEffectFormat, []byte{1, 0, 0, 0}) // DROPEFFECT_COPY: paste copies, never moves
		}
		return
	}
	if pc.kind == mClipText {
		b := make([]byte, len(pc.text)*2)
		for i, v := range pc.text {
			binary.LittleEndian.PutUint16(b[2*i:], v)
		}
		setGlobal(cfUnicodeText, b)
		return
	}
	setGlobal(cfDIB, pc.dib)
	if pngFormat != 0 {
		setGlobal(pngFormat, pc.png) // apps that understand PNG keep transparency
	}
}
