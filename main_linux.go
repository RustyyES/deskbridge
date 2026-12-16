//go:build linux

package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

const repoURL = "https://github.com/RustyyES/deskbridge"

const usage = `DeskBridge %s: use a Windows laptop's keyboard, touchpad and clipboard on this Linux PC.

Usage: deskbridge <command>

  setup           Install on this PC and create DeskBridge-Setup.exe for the laptop
  status          Show whether the service is running and its recent log
  installer       Write DeskBridge-Setup.exe again (e.g. for a second laptop)
  reset-pairing   Revoke the current laptop installer and make a new one
  uninstall       Remove DeskBridge from this PC (--purge also removes the pairing keys)
  run             Run the server in the foreground (what the service runs)
  selftest        End-to-end check against the running service (moves the cursor,
                  overwrites the clipboard, briefly disconnects the laptop)
  version         Print the version

Docs: ` + repoURL + `
`

func main() {
	cmd := "help"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	args := os.Args[min(2, len(os.Args)):]
	var err error
	switch cmd {
	case "run":
		setupServerLog()
		runServer()
	case "setup":
		err = runSetup(args)
	case "status":
		err = runStatus()
	case "installer":
		err = runInstaller()
	case "reset-pairing":
		err = runResetPairing(args)
	case "uninstall":
		err = runUninstall(args)
	case "selftest":
		err = runSelftest()
	case "version", "--version", "-v":
		fmt.Println("deskbridge", version)
	default:
		fmt.Printf(usage, version)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// setupServerLog sends the log to the journal when run by systemd, to the
// terminal when interactive, and otherwise (desktop autostart) to a file.
func setupServerLog() {
	log.SetFlags(0)
	if os.Getenv("JOURNAL_STREAM") != "" || isTerminal(os.Stderr) {
		return
	}
	log.SetFlags(log.LstdFlags)
	p := filepath.Join(stateDir(), "deskbridge.log")
	os.MkdirAll(filepath.Dir(p), 0o700)
	if st, err := os.Stat(p); err == nil && st.Size() > 1<<20 {
		os.Rename(p, p+".old")
	}
	if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		log.SetOutput(io.MultiWriter(f, os.Stderr))
	}
}

var (
	onceMu   sync.Mutex
	onceSeen = map[string]bool{}
)

// logOnce logs a message only the first time it is seen, so retry loops stay quiet.
func logOnce(format string, a ...any) {
	s := fmt.Sprintf(format, a...)
	onceMu.Lock()
	defer onceMu.Unlock()
	if !onceSeen[s] {
		onceSeen[s] = true
		log.Print(s)
	}
}

func home() string { h, _ := os.UserHomeDir(); return h }

func configDir() string {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "deskbridge")
	}
	return filepath.Join(home(), ".config", "deskbridge")
}

func stateDir() string {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "deskbridge")
	}
	return filepath.Join(home(), ".local", "state", "deskbridge")
}

func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	return err == nil
}
