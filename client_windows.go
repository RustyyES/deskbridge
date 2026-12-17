//go:build windows

package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	connected   atomic.Bool
	remoteMode  atomic.Bool
	connectedTo atomic.Value              // string
	events      = make(chan []byte, 8192) // encoded frames for the input channel
	hookTID     atomic.Uint32
	layoutW     atomic.Int32
	layoutH     atomic.Int32
)

// emit queues a frame without ever blocking (it is called from the input hooks).
func emit(t byte, p []byte) {
	select {
	case events <- appendFrame(nil, t, p):
	default:
	}
}

// ---------- input capture: low-level hooks on a dedicated thread ----------
// All hook state below is touched only by the hook thread.

type hookState struct {
	remote             bool
	px, py, scale      float64 // PC cursor, in PC layout pixels
	cx, cy             int32   // where the laptop cursor is parked while remote
	vsX, vsY, vsW, vsH int32   // laptop virtual screen
	remoteKeys         map[uint32]uint16
	localKeys          map[uint32]bool
	remoteBtns         map[byte]bool
	localBtns          int
	lastLeave          time.Time
	mouseHook, keyHook uintptr
}

var hs = hookState{remoteKeys: map[uint32]uint16{}, localKeys: map[uint32]bool{}, remoteBtns: map[byte]bool{}}

func refreshMetrics() {
	hs.vsX, hs.vsY = sysMetric(smXVirtualScreen), sysMetric(smYVirtualScreen)
	hs.vsW, hs.vsH = sysMetric(smCXVirtualScreen), sysMetric(smCYVirtualScreen)
}

// installHooks (re)installs both hooks. Windows silently drops a hook whose
// callback is ever too slow, so they are re-armed after sleep and unlock.
func installHooks() {
	if hs.mouseHook != 0 {
		procUnhookWindowsHookEx.Call(hs.mouseHook)
	}
	if hs.keyHook != 0 {
		procUnhookWindowsHookEx.Call(hs.keyHook)
	}
	hinst, _, _ := procGetModuleHandleW.Call(0)
	var err error
	if hs.mouseHook, _, err = procSetWindowsHookExW.Call(whMouseLL, mouseCB, hinst, 0); hs.mouseHook == 0 {
		logf("mouse hook failed: %v", err)
	}
	if hs.keyHook, _, err = procSetWindowsHookExW.Call(whKeyboardLL, keyCB, hinst, 0); hs.keyHook == 0 {
		logf("keyboard hook failed: %v", err)
	}
}

var (
	mouseCB = windows.NewCallback(safeMouseProc)
	keyCB   = windows.NewCallback(safeKeyProc)
)

func hookThread() {
	runtime.LockOSThread()
	hookTID.Store(windows.GetCurrentThreadId())
	refreshMetrics()
	installHooks()
	messageLoop(func(m *winMsg) {
		switch m.Message {
		case wmAppLeave:
			if hs.remote {
				leave(false)
			}
		case wmAppMetrics:
			if hs.remote {
				leave(false)
			}
			refreshMetrics()
		case wmAppRehook:
			if hs.remote {
				leave(false)
			}
			installHooks()
		}
	})
}

func postHook(msg uint32) { procPostThreadMessageW.Call(uintptr(hookTID.Load()), uintptr(msg), 0, 0) }

func callNext(nCode int, wParam, lParam uintptr) uintptr {
	r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
	return r
}

// A bug in a hook must never take the laptop's input down with it.
func safeMouseProc(nCode int, wParam, lParam uintptr) (r uintptr) {
	defer func() {
		if e := recover(); e != nil {
			logf("mouse hook error: %v", e)
			r = callNext(nCode, wParam, lParam)
		}
	}()
	return mouseProc(nCode, wParam, lParam)
}

func safeKeyProc(nCode int, wParam, lParam uintptr) (r uintptr) {
	defer func() {
		if e := recover(); e != nil {
			logf("keyboard hook error: %v", e)
			r = callNext(nCode, wParam, lParam)
		}
	}()
	return keyProc(nCode, wParam, lParam)
}

func mouseProc(nCode int, wParam, lParam uintptr) uintptr {
	if nCode < 0 {
		return callNext(nCode, wParam, lParam)
	}
	m := (*msllhook)(unsafe.Pointer(lParam))
	if m.Flags&llmhfInjected != 0 {
		return callNext(nCode, wParam, lParam)
	}
	if !hs.remote {
		switch wParam {
		case wmLButtonDown, wmRButtonDown, wmMButtonDown, wmXButtonDown:
			hs.localBtns++
		case wmLButtonUp, wmRButtonUp, wmMButtonUp, wmXButtonUp:
			hs.localBtns = max(0, hs.localBtns-1)
		case wmMouseMove:
			if atEdge(m.Pt.X) && hs.localBtns == 0 && connected.Load() && !cfg.Load().Paused &&
				layoutW.Load() > 0 && time.Since(hs.lastLeave) > 400*time.Millisecond && !nearCorner(m.Pt.Y) {
				enter(m.Pt.Y)
				return 1
			}
		}
		return callNext(nCode, wParam, lParam)
	}

	switch wParam {
	case wmMouseMove:
		dx, dy := m.Pt.X-hs.cx, m.Pt.Y-hs.cy
		if dx == 0 && dy == 0 {
			return 1
		}
		if abs32(dx) > hs.vsW/4 || abs32(dy) > hs.vsH/4 { // stale event from before parking
			setCursorPos(hs.cx, hs.cy)
			return 1
		}
		w, h := float64(layoutW.Load()), float64(layoutH.Load())
		hs.px += float64(dx) * hs.scale
		hs.py = clamp(hs.py+float64(dy)*hs.scale, 0, h-1)
		back := hs.px < 0
		if cfg.Load().Edge == "left" {
			back = hs.px > w-1
		}
		if back && len(hs.remoteBtns) == 0 {
			leave(true)
			return 1
		}
		hs.px = clamp(hs.px, 0, w-1) // dragging on the PC stays on the PC
		sendMove()
		setCursorPos(hs.cx, hs.cy)
	case wmLButtonDown, wmLButtonUp:
		remoteButton(btnLeft, wParam == wmLButtonDown)
	case wmRButtonDown, wmRButtonUp:
		remoteButton(btnRight, wParam == wmRButtonDown)
	case wmMButtonDown, wmMButtonUp:
		remoteButton(btnMiddle, wParam == wmMButtonDown)
	case wmXButtonDown, wmXButtonUp:
		b := btnBack
		if m.MouseData>>16 == 2 {
			b = btnForward
		}
		remoteButton(b, wParam == wmXButtonDown)
	case wmMouseWheel:
		emit(mWheel, wheelPayload(int16(m.MouseData>>16), 0))
	case wmMouseHWheel:
		emit(mWheel, wheelPayload(0, int16(m.MouseData>>16)))
	}
	return 1
}

func keyProc(nCode int, wParam, lParam uintptr) uintptr {
	if nCode < 0 {
		return callNext(nCode, wParam, lParam)
	}
	k := (*kbdllhook)(unsafe.Pointer(lParam))
	if k.Flags&llkhfInjected != 0 {
		return callNext(nCode, wParam, lParam)
	}
	ext := k.Flags&llkhfExtended != 0
	id := k.VK << 1
	if ext {
		id |= 1
	}
	down := k.Flags&llkhfUp == 0
	if !hs.remote {
		if down {
			hs.localKeys[id] = true
		} else {
			delete(hs.localKeys, id)
		}
		return callNext(nCode, wParam, lParam)
	}
	if hs.localKeys[id] { // held since before crossing: it belongs to the laptop
		if !down {
			delete(hs.localKeys, id)
		}
		return callNext(nCode, wParam, lParam)
	}
	if down {
		code := evdevKey(k.VK, k.Scan, ext)
		if code == 0 {
			return 1
		}
		hs.remoteKeys[id] = code
		emit(mKey, keyPayload(code, true))
		if escapeCombo() {
			logf("emergency release (Ctrl+Alt+Win)")
			leave(false)
		}
		return 1
	}
	if code, ok := hs.remoteKeys[id]; ok {
		delete(hs.remoteKeys, id)
		emit(mKey, keyPayload(code, false))
	}
	return 1
}

func atEdge(x int32) bool {
	if cfg.Load().Edge == "left" {
		return x <= hs.vsX
	}
	return x >= hs.vsX+hs.vsW-1
}

func enter(y int32) {
	refreshMetrics()
	for id := range hs.localKeys { // forget keys whose release we never saw (e.g. Win+L)
		if !keyDownNow(id >> 1) {
			delete(hs.localKeys, id)
		}
	}
	w, h := float64(layoutW.Load()), float64(layoutH.Load())
	hs.remote = true
	remoteMode.Store(true)
	hs.scale = w / float64(hs.vsW) * cfg.Load().Speed
	hs.px = 0
	if cfg.Load().Edge == "left" {
		hs.px = w - 1
	}
	hs.py = clamp(float64(y-hs.vsY)/float64(hs.vsH)*h, 0, h-1)
	hs.cx, hs.cy = hs.vsX+hs.vsW/2, hs.vsY+hs.vsH/2
	showCapture(true)
	setCursorPos(hs.cx, hs.cy)
	emit(mEnter, nil)
	sendMove()
}

// leave hands control back to the laptop. warp puts the laptop cursor at the
// edge where the PC cursor left; otherwise it stays parked in the middle.
func leave(warp bool) {
	for id, code := range hs.remoteKeys {
		emit(mKey, keyPayload(code, false))
		delete(hs.remoteKeys, id)
	}
	for b := range hs.remoteBtns {
		emit(mButton, []byte{b, 0})
		delete(hs.remoteBtns, b)
	}
	emit(mLeave, nil)
	hs.remote = false
	remoteMode.Store(false)
	showCapture(false)
	if h := float64(layoutH.Load()); warp && h > 0 {
		x := hs.vsX + hs.vsW - 3
		if cfg.Load().Edge == "left" {
			x = hs.vsX + 2
		}
		setCursorPos(x, hs.vsY+int32(hs.py/h*float64(hs.vsH)))
	}
	hs.lastLeave = time.Now()
}

func remoteButton(b byte, down bool) {
	if down {
		hs.remoteBtns[b] = true
	} else if hs.remoteBtns[b] {
		delete(hs.remoteBtns, b)
	} else {
		return
	}
	emit(mButton, []byte{b, byte(b2u(down))})
}

func sendMove() {
	w, h := float64(layoutW.Load()), float64(layoutH.Load())
	x := uint16(clamp(hs.px/max(w-1, 1)*65535, 0, 65535))
	y := uint16(clamp(hs.py/max(h-1, 1)*65535, 0, 65535))
	emit(mMove, append(put16(x), put16(y)...))
}

func escapeCombo() bool {
	has := func(a, b uint16) bool {
		for _, c := range hs.remoteKeys {
			if c == a || c == b {
				return true
			}
		}
		return false
	}
	return has(29, 97) && has(56, 100) && has(125, 126) // Ctrl, Alt, Win
}

func nearCorner(y int32) bool {
	m := hs.vsH / 20 // keeps the close button of maximized windows reachable
	return y < hs.vsY+m || y > hs.vsY+hs.vsH-1-m
}

func keyPayload(code uint16, down bool) []byte { return append(put16(code), byte(b2u(down))) }
func wheelPayload(v, h int16) []byte           { return append(put16(uint16(v)), put16(uint16(h))...) }

func clamp(v, lo, hi float64) float64 { return min(max(v, lo), hi) }

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

func b2u(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

// ---------- network ----------

func netLoop() {
	quiet := false
	for {
		in, cl, fl, addr, w, h, err := connectAny()
		if err != nil {
			if !quiet {
				logf("PC not reachable yet (%v); retrying quietly", err)
				quiet = true
			}
			time.Sleep(2 * time.Second)
			continue
		}
		quiet = false
		os.WriteFile(filepath.Join(appDir, "last_server"), []byte(addr), 0o644)
		connectedTo.Store(addr)
		err = session(in, cl, fl, w, h)
		connectedTo.Store("")
		refreshTray()
		postHook(wmAppLeave)
		logf("disconnected from %s: %v", addr, err)
		time.Sleep(time.Second)
	}
}

// connectAny tries the last good address, the address saved at pairing, a
// LAN broadcast, then the PC's .local name, and opens both channels.
func connectAny() (in, cl, fl *peer, addr string, w, h int, err error) {
	tried := map[string]bool{}
	try := func(ip string) bool {
		if ip == "" || tried[ip] {
			return false
		}
		tried[ip] = true
		in, w, h, err = dial(ip, chInput)
		if err != nil {
			return false
		}
		cl, _, _, err = dial(ip, chClip)
		if err != nil {
			in.c.Close()
			return false
		}
		var ferr error
		if fl, _, _, ferr = dial(ip, chFile); ferr != nil {
			fl = nil // an older PC version: everything but file copying works
			logf("the PC's DeskBridge is too old for copying files; update it to enable that")
		}
		addr = ip
		return true
	}
	if b, e := os.ReadFile(filepath.Join(appDir, "last_server")); e == nil && try(strings.TrimSpace(string(b))) {
		return
	}
	if try(pair.IP) || try(broadcastDiscover()) {
		return
	}
	if pair.Host != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		ips, _ := net.DefaultResolver.LookupIP(ctx, "ip4", pair.Host)
		cancel()
		for _, ip := range ips {
			if try(ip.String()) {
				return
			}
		}
	}
	if err == nil {
		err = fmt.Errorf("no answer on the local network")
	}
	return nil, nil, nil, "", 0, 0, err
}

func port() int {
	if pair.Port > 0 {
		return pair.Port
	}
	return defaultPort
}

func dial(ip string, ch byte) (*peer, int, int, error) {
	d := &net.Dialer{Timeout: 2 * time.Second, KeepAlive: 5 * time.Second}
	c, err := tls.DialWithDialer(d, "tcp", net.JoinHostPort(ip, strconv.Itoa(port())), pinnedTLS(certFP))
	if err != nil {
		return nil, 0, 0, err
	}
	p := &peer{c: c}
	if err := p.send(mHello, append(append([]byte{}, token...), ch, protocolVersion)); err != nil {
		c.Close()
		return nil, 0, 0, err
	}
	t, pl, err := readFrame(c, 5*time.Second, 1024)
	if err != nil || t != mWelcome || len(pl) < 4 {
		c.Close()
		return nil, 0, 0, fmt.Errorf("the PC refused the connection (re-pair with a fresh DeskBridge-Setup.exe?): %v", err)
	}
	return p, int(u16(pl)), int(u16(pl[2:])), nil
}

func broadcastDiscover() string {
	c, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return ""
	}
	defer c.Close()
	msg := append(append([]byte{}, discoverQuery...), discoveryTag(token)...)
	targets := []net.IP{net.IPv4bcast}
	ifs, _ := net.Interfaces()
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagBroadcast == 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil {
				continue
			}
			ip4, mask := ipn.IP.To4(), ipn.Mask
			if len(mask) == 16 {
				mask = mask[12:]
			}
			if len(mask) != 4 {
				continue
			}
			b := make(net.IP, 4)
			for i := range b {
				b[i] = ip4[i] | ^mask[i]
			}
			targets = append(targets, b)
		}
	}
	for _, t := range targets {
		c.WriteToUDP(msg, &net.UDPAddr{IP: t, Port: port()})
	}
	c.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
	buf := make([]byte, 64)
	for {
		n, from, err := c.ReadFromUDP(buf)
		if err != nil {
			return ""
		}
		if string(buf[:n]) == string(discoverReply) {
			return from.IP.String()
		}
	}
}

func session(in, cl, fl *peer, w, h int) error {
	layoutW.Store(int32(w))
	layoutH.Store(int32(h))
	for len(events) > 0 { // drop anything queued while offline
		<-events
	}
	connected.Store(true)
	refreshTray()
	logf("connected to %s (PC screen area %dx%d)", in.c.RemoteAddr(), w, h)

	done := make(chan struct{})
	errc := make(chan error, 6)
	if fl != nil {
		curFilePeer.Store(fl)
		go fileLink(fl, done, errc)
	}
	go func() { // input writer: batches whatever is queued into one write
		t := time.NewTicker(pingEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case f := <-events:
				buf := f
			more:
				for len(buf) < 32<<10 {
					select {
					case g := <-events:
						buf = append(buf, g...)
					default:
						break more
					}
				}
				if err := in.sendRaw(buf); err != nil {
					errc <- err
					return
				}
			case <-t.C:
				if err := in.send(mPing, nil); err != nil {
					errc <- err
					return
				}
			}
		}
	}()
	go func() {
		for {
			if _, _, err := readFrame(in.c, deadAfter, maxFrame); err != nil {
				errc <- fmt.Errorf("input link: %w", err)
				return
			}
		}
	}()
	go func() {
		for {
			t, p, err := readFrame(cl.c, deadAfter, maxFrame)
			if err != nil {
				errc <- fmt.Errorf("clipboard link: %w", err)
				return
			}
			if (t == mClipText || t == mClipPNG) && !cfg.Load().Paused {
				deliverClip(t, p)
			}
		}
	}()
	go func() {
		t := time.NewTicker(pingEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case it := <-clipOut:
				if err := cl.send(it.kind, it.data); err != nil {
					errc <- err
					return
				}
			case <-t.C:
				if err := cl.send(mPing, nil); err != nil {
					errc <- err
					return
				}
			}
		}
	}()
	err := <-errc
	connected.Store(false)
	curFilePeer.Store(nil)
	fileOut.cancel()
	if fl != nil {
		fl.c.Close()
	}
	close(done)
	in.c.Close()
	cl.c.Close()
	return err
}
