//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// linuxClip watches the Wayland clipboard and applies items from the laptop.
// It needs a compositor with the data-control protocol (wlroots compositors
// such as Hyprland, Sway, river; KDE Plasma 6; COSMIC; niri) and wl-clipboard.
// Without them, keyboard and pointer sharing keep working; only the
// clipboard is off, and the log says why.
type linuxClip struct {
	mu       sync.Mutex
	fromPeer [32]byte // last item set from the laptop: never echo it back
	lastSent [32]byte
	send     func(kind byte, data []byte)
}

func (c *linuxClip) watchLoop() {
	for {
		ensureSessionEnv()
		if why := clipboardUnavailable(); why != "" {
			logOnce("clipboard sharing is off: %s", why)
			time.Sleep(30 * time.Second)
			continue
		}
		if kind, data, ok := readClipboard(); ok { // the current content is not "new"
			c.mu.Lock()
			c.lastSent = clipHash(kind, data)
			c.mu.Unlock()
		}
		// The spawned command reports the state, then drains the content it is handed.
		cmd := exec.Command("wl-paste", "--watch", "sh", "-c", `echo "$CLIPBOARD_STATE"; exec cat >/dev/null`)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			logOnce("clipboard watcher failed to start: %v", err)
			time.Sleep(10 * time.Second)
			continue
		}
		started := time.Now()
		logOnce("clipboard sharing is on")
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if strings.TrimSpace(sc.Text()) == "data" { // "nil", "clear" and "sensitive" are skipped
				c.changed()
			}
		}
		err = cmd.Wait()
		if time.Since(started) < 5*time.Second {
			// Exiting at once means the desktop refuses clipboard watching (GNOME does).
			logOnce("clipboard sharing is off: this desktop does not allow clipboard watching (%s)", firstLine(stderr.String(), err))
			time.Sleep(5 * time.Minute)
			continue
		}
		log.Printf("clipboard watcher stopped (%v); restarting", err)
		time.Sleep(2 * time.Second)
	}
}

func clipboardUnavailable() string {
	if os.Getenv("WAYLAND_DISPLAY") == "" {
		return "no Wayland session found (X11 sessions are not supported for the clipboard)"
	}
	for _, t := range []string{"wl-paste", "wl-copy"} {
		if _, err := exec.LookPath(t); err != nil {
			return "install the wl-clipboard package (" + t + " not found)"
		}
	}
	return ""
}

func firstLine(s string, err error) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if s == "" && err != nil {
		s = err.Error()
	}
	return s
}

func (c *linuxClip) changed() {
	kind, data, ok := readClipboard()
	if !ok {
		return
	}
	h := clipHash(kind, data)
	c.mu.Lock()
	if h == c.fromPeer || h == c.lastSent {
		c.mu.Unlock()
		return
	}
	c.lastSent = h
	c.mu.Unlock()
	c.send(kind, data)
}

// set puts an item from the laptop on the PC clipboard.
func (c *linuxClip) set(kind byte, data []byte) {
	h := clipHash(kind, data)
	c.mu.Lock()
	c.fromPeer, c.lastSent = h, h
	c.mu.Unlock()
	ensureSessionEnv()
	if why := clipboardUnavailable(); why != "" {
		logOnce("clipboard item from the laptop dropped: %s", why)
		return
	}
	typ := "text/plain;charset=utf-8"
	if kind == mClipPNG {
		typ = "image/png"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "wl-copy", "--type", typ)
	cmd.Stdin = bytes.NewReader(data)
	if err := cmd.Run(); err != nil { // stdout is not captured: wl-copy leaves a server running
		log.Printf("could not set the clipboard: %v", err)
	}
}

func readClipboard() (byte, []byte, bool) {
	out, err := wlPaste("--list-types")
	if err != nil {
		return 0, nil, false
	}
	types := map[string]bool{}
	var order []string
	for _, t := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		t = strings.TrimSpace(t)
		types[t] = true
		order = append(order, t)
	}
	if types["x-kde-passwordManagerHint"] {
		return 0, nil, false
	}
	for _, t := range []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain"} {
		if types[t] {
			data, err := wlPaste("--no-newline", "--type", t)
			if err != nil || len(data) == 0 || len(data) > maxClip {
				return 0, nil, false
			}
			return mClipText, data, true
		}
	}
	if types["image/png"] {
		data, err := wlPaste("--type", "image/png")
		if err != nil || len(data) == 0 || len(data) > maxClip {
			return 0, nil, false
		}
		return mClipPNG, data, true
	}
	for _, t := range order {
		if strings.HasPrefix(t, "image/") {
			raw, err := wlPaste("--type", t)
			if err != nil || len(raw) > maxClip {
				return 0, nil, false
			}
			if p, err := toPNG(raw); err == nil {
				return mClipPNG, p, true
			}
		}
	}
	return 0, nil, false
}

func wlPaste(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "wl-paste", args...).Output()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, ctx.Err()
	}
	return out, err
}
