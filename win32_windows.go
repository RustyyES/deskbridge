//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// Only long-standing Win32 APIs are used (all present since Windows Vista/7).
// Calls that may be missing on older builds go through callIfPresent.

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	wtsapi32 = windows.NewLazySystemDLL("wtsapi32.dll")

	procSetWindowsHookExW              = user32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx            = user32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx                 = user32.NewProc("CallNextHookEx")
	procGetMessageW                    = user32.NewProc("GetMessageW")
	procTranslateMessage               = user32.NewProc("TranslateMessage")
	procDispatchMessageW               = user32.NewProc("DispatchMessageW")
	procPostThreadMessageW             = user32.NewProc("PostThreadMessageW")
	procPostMessageW                   = user32.NewProc("PostMessageW")
	procRegisterClassExW               = user32.NewProc("RegisterClassExW")
	procCreateWindowExW                = user32.NewProc("CreateWindowExW")
	procDefWindowProcW                 = user32.NewProc("DefWindowProcW")
	procShowWindowAsync                = user32.NewProc("ShowWindowAsync")
	procSetWindowPos                   = user32.NewProc("SetWindowPos")
	procSetForegroundWindow            = user32.NewProc("SetForegroundWindow")
	procSetLayeredWindowAttributes     = user32.NewProc("SetLayeredWindowAttributes")
	procSetCursorPos                   = user32.NewProc("SetCursorPos")
	procGetCursorPos                   = user32.NewProc("GetCursorPos")
	procSetCursor                      = user32.NewProc("SetCursor")
	procGetSystemMetrics               = user32.NewProc("GetSystemMetrics")
	procGetAsyncKeyState               = user32.NewProc("GetAsyncKeyState")
	procCreatePopupMenu                = user32.NewProc("CreatePopupMenu")
	procAppendMenuW                    = user32.NewProc("AppendMenuW")
	procTrackPopupMenu                 = user32.NewProc("TrackPopupMenu")
	procDestroyMenu                    = user32.NewProc("DestroyMenu")
	procCreateIconFromResourceEx       = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon                    = user32.NewProc("DestroyIcon")
	procAddClipboardFormatListener     = user32.NewProc("AddClipboardFormatListener")
	procOpenClipboard                  = user32.NewProc("OpenClipboard")
	procCloseClipboard                 = user32.NewProc("CloseClipboard")
	procEmptyClipboard                 = user32.NewProc("EmptyClipboard")
	procGetClipboardData               = user32.NewProc("GetClipboardData")
	procSetClipboardData               = user32.NewProc("SetClipboardData")
	procIsClipboardFormatAvailable     = user32.NewProc("IsClipboardFormatAvailable")
	procRegisterClipboardFormatW       = user32.NewProc("RegisterClipboardFormatW")
	procGetClipboardOwner              = user32.NewProc("GetClipboardOwner")
	procSetProcessDpiAwarenessContext  = user32.NewProc("SetProcessDpiAwarenessContext")
	procMessageBoxW                    = user32.NewProc("MessageBoxW")
	procGlobalAlloc                    = kernel32.NewProc("GlobalAlloc")
	procGlobalLock                     = kernel32.NewProc("GlobalLock")
	procGlobalUnlock                   = kernel32.NewProc("GlobalUnlock")
	procGlobalSize                     = kernel32.NewProc("GlobalSize")
	procGlobalFree                     = kernel32.NewProc("GlobalFree")
	procGetModuleHandleW               = kernel32.NewProc("GetModuleHandleW")
	procShellNotifyIconW               = shell32.NewProc("Shell_NotifyIconW")
	procWTSRegisterSessionNotification = wtsapi32.NewProc("WTSRegisterSessionNotification")
)

const (
	whKeyboardLL = 13
	whMouseLL    = 14

	wmSetCursor        = 0x0020
	wmMouseActivate    = 0x0021
	wmDisplayChange    = 0x007E
	wmCommand          = 0x0111
	wmMouseMove        = 0x0200
	wmLButtonDown      = 0x0201
	wmLButtonUp        = 0x0202
	wmRButtonDown      = 0x0204
	wmRButtonUp        = 0x0205
	wmMButtonDown      = 0x0207
	wmMButtonUp        = 0x0208
	wmMouseWheel       = 0x020A
	wmXButtonDown      = 0x020B
	wmXButtonUp        = 0x020C
	wmMouseHWheel      = 0x020E
	wmPowerBroadcast   = 0x0218
	wmWTSSessionChange = 0x02B1
	wmClipboardUpdate  = 0x031D
	wmAppLeave         = 0x8001
	wmAppMetrics       = 0x8002
	wmAppSetClip       = 0x8003
	wmAppRehook        = 0x8004
	wmAppTray          = 0x8005 // tray icon callback
	wmAppTrayRefresh   = 0x8006

	pbtResumeAutomatic = 0x12
	wtsSessionUnlock   = 0x8

	llkhfExtended = 0x01
	llkhfInjected = 0x10
	llkhfUp       = 0x80
	llmhfInjected = 0x01

	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	smCXSmIcon        = 49

	wsPopup           = 0x80000000
	wsExTopmost       = 0x00000008
	wsExToolWindow    = 0x00000080
	wsExLayered       = 0x00080000
	wsExNoActivate    = 0x08000000
	lwaAlpha          = 2
	swpNoActivate     = 0x0010
	swpShowWindow     = 0x0040
	swpAsyncWindowPos = 0x4000
	swHide            = 0
	maNoActivate      = 3

	mfString    = 0x0000
	mfGrayed    = 0x0001
	mfChecked   = 0x0008
	mfPopup     = 0x0010
	mfSeparator = 0x0800
	tpmReturn   = 0x0100
	tpmRightBtn = 0x0002

	nimAdd    = 0
	nimModify = 1
	nimDelete = 2
	nifMsg    = 0x1
	nifIcon   = 0x2
	nifTip    = 0x4
	nifInfo   = 0x10
	niifInfo  = 0x1

	cfDIB         = 8
	cfUnicodeText = 13
	cfHDROP       = 15
	gmemMoveable  = 2
)

type point struct{ X, Y int32 }

type winMsg struct {
	Hwnd     uintptr
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	Pt       point
	LPrivate uint32
}

type msllhook struct {
	Pt        point
	MouseData uint32
	Flags     uint32
	Time      uint32
	Extra     uintptr
}

type kbdllhook struct {
	VK, Scan, Flags, Time uint32
	Extra                 uintptr
}

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type notifyIconData struct {
	Size             uint32
	Wnd              uintptr
	ID               uint32
	Flags            uint32
	CallbackMessage  uint32
	Icon             uintptr
	Tip              [128]uint16
	State, StateMask uint32
	Info             [256]uint16
	Version          uint32
	InfoTitle        [64]uint16
	InfoFlags        uint32
	GUID             windows.GUID
	BalloonIcon      uintptr
}

// messageLoop pumps this thread's messages; thread messages (no window) go to onThread.
func messageLoop(onThread func(m *winMsg)) {
	var m winMsg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		if m.Hwnd == 0 && onThread != nil {
			onThread(&m)
			continue
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// callIfPresent calls an API only if this Windows version has it.
func callIfPresent(p *windows.LazyProc, args ...uintptr) uintptr {
	if p.Find() != nil {
		return 0
	}
	r, _, _ := p.Call(args...)
	return r
}

func registerWindowClass(name string, proc uintptr) *uint16 {
	hinst, _, _ := procGetModuleHandleW.Call(0)
	cls := u16p(name)
	wc := wndClassEx{WndProc: proc, Instance: hinst, ClassName: cls}
	wc.Size = uint32(unsafe.Sizeof(wc))
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	return cls
}

func sysMetric(i int) int32 {
	r, _, _ := procGetSystemMetrics.Call(uintptr(i))
	return int32(r)
}

func setCursorPos(x, y int32) { procSetCursorPos.Call(uintptr(x), uintptr(y)) }

func keyDownNow(vk uint32) bool {
	r, _, _ := procGetAsyncKeyState.Call(uintptr(vk))
	return r&0x8000 != 0
}

func u16p(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(s)
	return p
}

func msgBox(title, text string) {
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(u16p(text))), uintptr(unsafe.Pointer(u16p(title))), 0x40|0x40000) // info icon, topmost
}
