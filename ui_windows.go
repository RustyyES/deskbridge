//go:build windows

package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"runtime"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	captureHwnd atomic.Uintptr
	trayHwnd    atomic.Uintptr
	trayIcons   = map[string]uintptr{}
)

// uiThread owns two windows:
//   - the capture window: invisible (alpha 1/255), shown only while the PC is
//     controlled. It sits under the parked cursor so touchpad scrolling, which
//     Windows delivers as window messages, lands here. It also hides the cursor
//     and listens for clipboard, session and power changes.
//   - the tray window: hidden, owns the tray icon and its menu.
func uiThread() {
	runtime.LockOSThread()
	hinst, _, _ := procGetModuleHandleW.Call(0)

	cls := registerWindowClass("DeskBridgeCapture", windows.NewCallback(captureProc))
	hwnd, _, err := procCreateWindowExW.Call(wsExTopmost|wsExToolWindow|wsExLayered|wsExNoActivate,
		uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(cls)), wsPopup, 0, 0, 1, 1, 0, 0, hinst, 0)
	if hwnd == 0 {
		logf("capture window failed: %v", err)
	} else {
		procSetLayeredWindowAttributes.Call(hwnd, 0, 1, lwaAlpha)
		if callIfPresent(procAddClipboardFormatListener, hwnd) == 0 {
			logf("clipboard listener unavailable; clipboard sharing is off")
		}
		callIfPresent(procWTSRegisterSessionNotification, hwnd, 0)
		pngFormat = registerFormat("PNG")
		excludeFormat = registerFormat("ExcludeClipboardContentFromMonitorProcessing")
		dropEffectFormat = registerFormat("Preferred DropEffect")
		captureHwnd.Store(hwnd)
	}

	tcls := registerWindowClass("DeskBridgeTray", windows.NewCallback(trayProc))
	th, _, _ := procCreateWindowExW.Call(wsExToolWindow, uintptr(unsafe.Pointer(tcls)), uintptr(unsafe.Pointer(tcls)), wsPopup, 0, 0, 0, 0, 0, 0, hinst, 0)
	if th != 0 {
		trayHwnd.Store(th)
		trayUpdate(nimAdd)
	}
	messageLoop(nil)
}

func captureProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	switch uint32(msg) {
	case wmSetCursor:
		procSetCursor.Call(0) // hide the laptop cursor while controlling the PC
		return 1
	case wmMouseActivate:
		return maNoActivate
	case wmMouseWheel, wmMouseHWheel:
		if remoteMode.Load() {
			d := int16(wParam >> 16)
			if msg == wmMouseWheel {
				emit(mWheel, wheelPayload(d, 0))
			} else {
				emit(mWheel, wheelPayload(0, d))
			}
		}
		return 0
	case wmClipboardUpdate:
		onClipboardUpdate(hwnd)
		return 0
	case wmAppSetClip:
		applyPendingClip(hwnd)
		return 0
	case wmWTSSessionChange: // lock, unlock, user switch: give control back
		postHook(wmAppLeave)
		if wParam == wtsSessionUnlock {
			postHook(wmAppRehook)
		}
	case wmPowerBroadcast:
		if wParam == pbtResumeAutomatic {
			postHook(wmAppRehook)
		}
	case wmDisplayChange:
		postHook(wmAppMetrics)
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
}

func showCapture(on bool) {
	h := captureHwnd.Load()
	if h == 0 {
		return
	}
	if on {
		procSetWindowPos.Call(h, ^uintptr(0) /* HWND_TOPMOST */, uintptr(hs.vsX), uintptr(hs.vsY),
			uintptr(hs.vsW), uintptr(hs.vsH), swpNoActivate|swpShowWindow|swpAsyncWindowPos)
	} else {
		procShowWindowAsync.Call(h, swHide)
	}
}

// ---------- tray icon ----------

const (
	idStatus = 1 + iota
	idEdgeRight
	idEdgeLeft
	idPause
	idOpenLog
	idUninstall
	idQuit
	idSpeedBase = 100
)

var speeds = []float64{0.5, 0.75, 1, 1.25, 1.5, 2, 3}

func refreshTray() {
	if h := trayHwnd.Load(); h != 0 {
		procPostMessageW.Call(h, wmAppTrayRefresh, 0, 0)
	}
}

func trayState() (key, tip string) {
	switch {
	case cfg.Load().Paused:
		return "paused", "DeskBridge: paused"
	case connected.Load():
		to, _ := connectedTo.Load().(string)
		return "on", "DeskBridge: connected to " + to
	default:
		return "off", "DeskBridge: looking for the PC..."
	}
}

func trayUpdate(op uintptr) {
	h := trayHwnd.Load()
	if h == 0 {
		return
	}
	key, tip := trayState()
	nid := notifyIconData{Wnd: h, ID: 1, Flags: nifMsg | nifIcon | nifTip, CallbackMessage: wmAppTray, Icon: trayIcon(key)}
	nid.Size = uint32(unsafe.Sizeof(nid))
	t, _ := windows.UTF16FromString(tip)
	copy(nid.Tip[:len(nid.Tip)-1], t)
	if r, _, _ := procShellNotifyIconW.Call(op, uintptr(unsafe.Pointer(&nid))); r == 0 && op == nimModify {
		procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid))) // Explorer restarted: add it again
	}
}

// trayNotify shows a short notification from the tray icon.
func trayNotify(msg string) {
	h := trayHwnd.Load()
	if h == 0 {
		return
	}
	nid := notifyIconData{Wnd: h, ID: 1, Flags: nifInfo, InfoFlags: niifInfo}
	nid.Size = uint32(unsafe.Sizeof(nid))
	if m, err := windows.UTF16FromString(msg); err == nil {
		copy(nid.Info[:len(nid.Info)-1], m)
	}
	if t, err := windows.UTF16FromString("DeskBridge"); err == nil {
		copy(nid.InfoTitle[:len(nid.InfoTitle)-1], t)
	}
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

var taskbarCreated = registerWindowMessage("TaskbarCreated")

func registerWindowMessage(name string) uintptr {
	p := user32.NewProc("RegisterWindowMessageW")
	r, _, _ := p.Call(uintptr(unsafe.Pointer(u16p(name))))
	return r
}

func trayProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	switch {
	case msg == wmAppTray && (lParam == wmRButtonUp || lParam == wmLButtonUp):
		showTrayMenu(hwnd)
		return 0
	case msg == wmAppTrayRefresh:
		trayUpdate(nimModify)
		return 0
	case msg == taskbarCreated && taskbarCreated != 0:
		trayUpdate(nimAdd)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
}

func showTrayMenu(hwnd uintptr) {
	s := cfg.Load()
	_, status := trayState()
	m, _, _ := procCreatePopupMenu.Call()
	add := func(menu uintptr, flags uintptr, id int, text string) {
		procAppendMenuW.Call(menu, flags, uintptr(id), uintptr(unsafe.Pointer(u16p(text))))
	}
	check := func(b bool) uintptr {
		if b {
			return mfChecked
		}
		return 0
	}
	add(m, mfGrayed, idStatus, status)
	add(m, mfSeparator, 0, "")
	add(m, check(s.Edge == "right"), idEdgeRight, "PC is to the right of this screen")
	add(m, check(s.Edge == "left"), idEdgeLeft, "PC is to the left of this screen")
	sub, _, _ := procCreatePopupMenu.Call()
	for i, v := range speeds {
		add(sub, check(math.Abs(v-s.Speed) < 0.01), idSpeedBase+i, fmt.Sprintf("%gx", v))
	}
	procAppendMenuW.Call(m, mfPopup, sub, uintptr(unsafe.Pointer(u16p("Pointer speed on the PC"))))
	add(m, check(s.Paused), idPause, "Pause")
	add(m, mfSeparator, 0, "")
	add(m, 0, idOpenLog, "Open log")
	add(m, 0, idUninstall, "Uninstall DeskBridge...")
	add(m, 0, idQuit, "Quit (starts again at next sign-in)")

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(hwnd) // required so the menu closes when clicking elsewhere
	id, _, _ := procTrackPopupMenu.Call(m, tpmReturn|tpmRightBtn, uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
	procDestroyMenu.Call(m)

	switch {
	case id == idEdgeRight || id == idEdgeLeft:
		updateSettings(func(s *settings) {
			s.Edge = map[uintptr]string{idEdgeRight: "right", idEdgeLeft: "left"}[id]
		})
		postHook(wmAppLeave)
	case id == idPause:
		updateSettings(func(s *settings) { s.Paused = !s.Paused })
		postHook(wmAppLeave)
	case id >= idSpeedBase && int(id-idSpeedBase) < len(speeds):
		updateSettings(func(s *settings) { s.Speed = speeds[id-idSpeedBase] })
	case id == idOpenLog:
		windows.ShellExecute(0, u16p("open"), u16p(logPath()), nil, nil, windows.SW_SHOWNORMAL)
	case id == idUninstall:
		exe, _ := os.Executable()
		windows.ShellExecute(0, u16p("open"), u16p(exe), u16p("uninstall"), nil, windows.SW_SHOWNORMAL)
	case id == idQuit:
		trayUpdate(nimDelete)
		logf("quit from the tray menu")
		os.Exit(0)
	}
	trayUpdate(nimModify)
}

// trayIcon draws a small round status icon (green connected, grey searching,
// amber paused) without shipping any image files.
func trayIcon(key string) uintptr {
	if h, ok := trayIcons[key]; ok {
		return h
	}
	fill := map[string]color.NRGBA{
		"on":     {46, 160, 67, 255},
		"off":    {139, 148, 158, 255},
		"paused": {210, 153, 34, 255},
	}[key]
	const n = 32
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	c := float64(n-1) / 2
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			d := math.Hypot(float64(x)-c, float64(y)-c)
			switch {
			case d <= 9: // inner dot
				img.SetNRGBA(x, y, color.NRGBA{255, 255, 255, 255})
			case d <= 14.5:
				img.SetNRGBA(x, y, fill)
			case d <= 15.5: // soft edge
				a := uint8(255 * (15.5 - d))
				img.SetNRGBA(x, y, color.NRGBA{fill.R, fill.G, fill.B, a})
			}
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	b := buf.Bytes()
	size := uintptr(sysMetric(smCXSmIcon))
	h, _, _ := procCreateIconFromResourceEx.Call(uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 1, 0x00030000, size, size, 0)
	trayIcons[key] = h
	return h
}
