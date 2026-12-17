//go:build linux

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// ensureSessionEnv locates the live desktop session's sockets, so the service
// works whether it started before the desktop or the desktop restarted.
func ensureSessionEnv() {
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		rt = fmt.Sprintf("/run/user/%d", os.Getuid())
		os.Setenv("XDG_RUNTIME_DIR", rt)
	}
	fix := func(env, glob string, keep func(string) bool, value func(string) string) {
		if v := os.Getenv(env); v != "" && exists(value2path(rt, v)) {
			return
		}
		if s := newest(filepath.Join(rt, glob), keep); s != "" {
			os.Setenv(env, value(s))
		}
	}
	fix("WAYLAND_DISPLAY", "wayland-*", func(p string) bool { return !strings.HasSuffix(p, ".lock") }, filepath.Base)
	fix("HYPRLAND_INSTANCE_SIGNATURE", "hypr/*/.socket.sock", nil, func(p string) string { return filepath.Base(filepath.Dir(p)) })
	fix("SWAYSOCK", "sway-ipc.*.sock", nil, func(p string) string { return p })
	fix("NIRI_SOCKET", "niri.*.sock", nil, func(p string) string { return p })
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" && exists(filepath.Join(rt, "bus")) {
		os.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(rt, "bus"))
	}
	if os.Getenv("WAYLAND_DISPLAY") == "" && os.Getenv("DISPLAY") == "" && exists("/tmp/.X11-unix/X0") {
		os.Setenv("DISPLAY", ":0")
	}
}

// value2path maps an env value to the socket it names, for the staleness check.
func value2path(rt, v string) string {
	switch {
	case filepath.IsAbs(v):
		return v
	case strings.HasPrefix(v, "wayland-"):
		return filepath.Join(rt, v)
	default: // Hyprland instance signature
		return filepath.Join(rt, "hypr", v)
	}
}

func newest(glob string, keep func(string) bool) string {
	matches, _ := filepath.Glob(glob)
	var best string
	var bestT time.Time
	for _, m := range matches {
		if keep != nil && !keep(m) {
			continue
		}
		if st, err := os.Stat(m); err == nil && st.ModTime().After(bestT) {
			best, bestT = m, st.ModTime()
		}
	}
	return best
}

// layoutSize returns the size of the area the absolute pointer spans (the
// bounding box of all monitors, in logical pixels). It only shapes pointer
// speed and aspect; positions are sent normalized, so a guess still works.
// Override with a file ~/.config/deskbridge/layout containing e.g. 3840x1080.
func layoutSize() (int, int) {
	ensureSessionEnv()
	if b, err := os.ReadFile(filepath.Join(configDir(), "layout")); err == nil {
		var w, h int
		if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%dx%d", &w, &h); err == nil && w > 0 && h > 0 {
			return w, h
		}
	}
	for _, f := range []func() []rect{layoutHyprland, layoutSway, layoutNiri, layoutKDE, layoutWlrRandr, layoutXrandr, layoutDRM} {
		if w, h, ok := bbox(f()); ok {
			return w, h
		}
	}
	return 1920, 1080
}

type rect struct{ x, y, w, h float64 }

func bbox(rs []rect) (int, int, bool) {
	if len(rs) == 0 {
		return 0, 0, false
	}
	minX, minY := math.MaxFloat64, math.MaxFloat64
	maxX, maxY := -math.MaxFloat64, -math.MaxFloat64
	for _, r := range rs {
		minX, minY = math.Min(minX, r.x), math.Min(minY, r.y)
		maxX, maxY = math.Max(maxX, r.x+r.w), math.Max(maxY, r.y+r.h)
	}
	w, h := int(math.Round(maxX-minX)), int(math.Round(maxY-minY))
	return w, h, w > 0 && h > 0 && w < 65536 && h < 65536
}

func cmdJSON(v any, name string, args ...string) bool {
	if _, err := exec.LookPath(name); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	return err == nil && json.Unmarshal(out, v) == nil
}

func logical(w, h, scale float64, rotated bool) (float64, float64) {
	if scale <= 0 {
		scale = 1
	}
	w, h = w/scale, h/scale
	if rotated {
		w, h = h, w
	}
	return w, h
}

func layoutHyprland() []rect {
	if os.Getenv("HYPRLAND_INSTANCE_SIGNATURE") == "" {
		return nil
	}
	var mons []struct {
		X, Y, Width, Height int
		Scale               float64
		Transform           int
		Disabled            bool
	}
	if !cmdJSON(&mons, "hyprctl", "monitors", "-j") {
		return nil
	}
	var rs []rect
	for _, m := range mons {
		if m.Disabled {
			continue
		}
		w, h := logical(float64(m.Width), float64(m.Height), m.Scale, m.Transform%2 == 1)
		rs = append(rs, rect{float64(m.X), float64(m.Y), w, h})
	}
	return rs
}

func layoutSway() []rect {
	if os.Getenv("SWAYSOCK") == "" {
		return nil
	}
	var outs []struct {
		Active bool
		Rect   struct{ X, Y, Width, Height float64 }
	}
	if !cmdJSON(&outs, "swaymsg", "-t", "get_outputs", "-r") {
		return nil
	}
	var rs []rect
	for _, o := range outs {
		if o.Active {
			rs = append(rs, rect{o.Rect.X, o.Rect.Y, o.Rect.Width, o.Rect.Height})
		}
	}
	return rs
}

func layoutNiri() []rect {
	if os.Getenv("NIRI_SOCKET") == "" {
		return nil
	}
	var outs map[string]struct {
		Logical *struct{ X, Y, Width, Height float64 }
	}
	if !cmdJSON(&outs, "niri", "msg", "--json", "outputs") {
		return nil
	}
	var rs []rect
	for _, o := range outs {
		if o.Logical != nil {
			rs = append(rs, rect{o.Logical.X, o.Logical.Y, o.Logical.Width, o.Logical.Height})
		}
	}
	return rs
}

func layoutKDE() []rect {
	if !strings.Contains(strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP")), "kde") {
		return nil
	}
	var doc struct {
		Outputs []struct {
			Enabled  bool
			Pos      struct{ X, Y float64 }
			Size     struct{ Width, Height float64 }
			Scale    float64
			Rotation int
		}
	}
	if !cmdJSON(&doc, "kscreen-doctor", "-j") {
		return nil
	}
	var rs []rect
	for _, o := range doc.Outputs {
		if o.Enabled && o.Size.Width > 0 {
			w, h := logical(o.Size.Width, o.Size.Height, o.Scale, o.Rotation == 2 || o.Rotation == 8)
			rs = append(rs, rect{o.Pos.X, o.Pos.Y, w, h})
		}
	}
	return rs
}

func layoutWlrRandr() []rect {
	if os.Getenv("WAYLAND_DISPLAY") == "" {
		return nil
	}
	var outs []struct {
		Enabled   bool
		Position  struct{ X, Y float64 }
		Scale     float64
		Transform string
		Modes     []struct {
			Width, Height float64
			Current       bool
		}
	}
	if !cmdJSON(&outs, "wlr-randr", "--json") {
		return nil
	}
	var rs []rect
	for _, o := range outs {
		if !o.Enabled {
			continue
		}
		for _, m := range o.Modes {
			if m.Current {
				rot := strings.Contains(o.Transform, "90") || strings.Contains(o.Transform, "270")
				w, h := logical(m.Width, m.Height, o.Scale, rot)
				rs = append(rs, rect{o.Position.X, o.Position.Y, w, h})
			}
		}
	}
	return rs
}

var xrandrCurrent = regexp.MustCompile(`current (\d+) x (\d+)`)

func layoutXrandr() []rect {
	if os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("DISPLAY") == "" {
		return nil
	}
	if _, err := exec.LookPath("xrandr"); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "xrandr", "--current").Output()
	if err != nil {
		return nil
	}
	m := xrandrCurrent.FindSubmatch(out)
	if m == nil {
		return nil
	}
	w, _ := strconv.Atoi(string(m[1]))
	h, _ := strconv.Atoi(string(m[2]))
	return []rect{{0, 0, float64(w), float64(h)}}
}

// layoutDRM is the last resort: connected screens' current modes from sysfs,
// assumed side by side at scale 1.
func layoutDRM() []rect {
	dirs, _ := filepath.Glob("/sys/class/drm/card*-*")
	var rs []rect
	x := 0.0
	for _, d := range dirs {
		if st, _ := os.ReadFile(filepath.Join(d, "status")); strings.TrimSpace(string(st)) != "connected" {
			continue
		}
		if en, err := os.ReadFile(filepath.Join(d, "enabled")); err == nil && strings.TrimSpace(string(en)) != "enabled" {
			continue
		}
		f, err := os.Open(filepath.Join(d, "modes"))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		if sc.Scan() {
			var w, h int
			if _, err := fmt.Sscanf(sc.Text(), "%dx%d", &w, &h); err == nil {
				rs = append(rs, rect{x, 0, float64(w), float64(h)})
				x += float64(w)
			}
		}
		f.Close()
	}
	return rs
}

func receivedDir() string {
	if d := os.Getenv("XDG_CACHE_HOME"); d != "" {
		return filepath.Join(d, "deskbridge", "received")
	}
	return filepath.Join(home(), ".cache", "deskbridge", "received")
}

func freeSpace(dir string) (uint64, bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return st.Bavail * uint64(st.Bsize), true
}

// notifyDesktop logs msg and, when popup is set, also shows it as a desktop
// notification (if a notification tool is installed).
func notifyDesktop(msg string, popup bool) {
	log.Print(msg)
	if !popup {
		return
	}
	if _, err := exec.LookPath("notify-send"); err != nil {
		return
	}
	ensureSessionEnv()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	exec.CommandContext(ctx, "notify-send", "--app-name=DeskBridge", "DeskBridge", msg).Run()
}
