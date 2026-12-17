//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"
)

var (
	appDir string
	pair   pairing
	token  []byte
	certFP [32]byte
)

func main() {
	appDir = filepath.Join(os.Getenv("LOCALAPPDATA"), "DeskBridge")
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "install":
			runInstall(os.Args[2:])
			return
		case "uninstall":
			runUninstall(os.Args[2:])
			return
		case "version", "--version":
			msgBox("DeskBridge", "DeskBridge "+version)
			return
		}
	}
	exe, _ := os.Executable()
	if !strings.EqualFold(filepath.Clean(filepath.Dir(exe)), filepath.Clean(appDir)) {
		runInstall(nil) // double-clicked from Downloads or a USB stick: install it
		return
	}
	runClient()
}

// loadPairing reads the pairing written into this exe by `deskbridge setup`,
// or a pairing.json next to it (for builds whose exe must not be modified).
func loadPairing(dir string) (pairing, bool) {
	if p, ok := readPairing(pairingSlot[:]); ok {
		return p, true
	}
	if b, err := os.ReadFile(filepath.Join(dir, "pairing.json")); err == nil {
		return readPairing(b)
	}
	return pairing{}, false
}

func runClient() {
	if _, err := windows.CreateMutex(nil, false, u16p(`Local\DeskBridgeClient`)); err == windows.ERROR_ALREADY_EXISTS {
		return // already running
	}
	openLog()
	var ok bool
	if pair, ok = loadPairing(appDir); !ok {
		logf("not paired with a PC")
		msgBox("DeskBridge", notPairedText)
		return
	}
	certFP, token, _ = pair.keys()
	os.RemoveAll(receivedDir()) // files received before a restart are on no clipboard any more
	loadSettings()
	callIfPresent(procSetProcessDpiAwarenessContext, ^uintptr(3)) // per-monitor v2: hook coordinates in real pixels
	logf("DeskBridge %s starting (admin=%v)", version, windows.GetCurrentProcessToken().IsElevated())
	go uiThread()
	go netLoop()
	hookThread()
}

const notPairedText = "This copy of DeskBridge is not paired with a PC.\n\n" +
	"On the Linux PC run:  deskbridge setup\n" +
	"then copy the DeskBridge-Setup.exe it creates to this laptop and run that."

// ---------- settings (tray menu) ----------

type settings struct {
	Edge   string  `json:"edge"`  // "right" or "left": the side of this screen the PC is on
	Speed  float64 `json:"speed"` // pointer speed multiplier on the PC
	Paused bool    `json:"paused"`
}

var cfg atomic.Pointer[settings]

func loadSettings() {
	s := settings{Edge: "right", Speed: 1}
	if b, err := os.ReadFile(filepath.Join(appDir, "settings.json")); err == nil {
		json.Unmarshal(b, &s)
	}
	if s.Edge != "left" {
		s.Edge = "right"
	}
	if s.Speed < 0.25 || s.Speed > 4 {
		s.Speed = 1
	}
	cfg.Store(&s)
}

func updateSettings(f func(*settings)) {
	s := *cfg.Load()
	f(&s)
	cfg.Store(&s)
	if b, err := json.MarshalIndent(s, "", "  "); err == nil {
		tmp := filepath.Join(appDir, "settings.json.tmp")
		if os.WriteFile(tmp, b, 0o644) == nil {
			os.Rename(tmp, filepath.Join(appDir, "settings.json"))
		}
	}
}

// ---------- logging (file, plus the PC's log while connected) ----------

var (
	logMu   sync.Mutex
	logFile *os.File
)

func logPath() string { return filepath.Join(appDir, "deskbridge.log") }

func openLog() {
	os.MkdirAll(appDir, 0o755)
	if st, err := os.Stat(logPath()); err == nil && st.Size() > 1<<20 {
		os.Rename(logPath(), logPath()+".old")
	}
	logFile, _ = os.OpenFile(logPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
}

func logf(format string, a ...any) {
	s := fmt.Sprintf(format, a...)
	logMu.Lock()
	if logFile != nil {
		fmt.Fprintf(logFile, "%s %s\n", time.Now().Format("2006-01-02 15:04:05"), s)
	}
	logMu.Unlock()
	if connected.Load() {
		emit(mLog, []byte(s))
	}
}
