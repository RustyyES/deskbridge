//go:build linux

package main

import (
	"bufio"
	"context"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The release build places the generic Windows exe here before compiling.
//
//go:embed assets
var assets embed.FS

const windowsAsset = "assets/deskbridge-windows.exe"

var errNoBundledExe = errors.New("this build does not include the Windows program; build with scripts/build.sh or download a release")

type prompt struct {
	yes bool
	in  *bufio.Reader
}

func (p *prompt) ask(q string) bool {
	if p.yes {
		fmt.Printf("    %s [Y/n] y (--yes)\n", q)
		return true
	}
	if !isTerminal(os.Stdin) {
		fmt.Printf("    %s [Y/n] n (not a terminal; rerun with --yes)\n", q)
		return false
	}
	fmt.Printf("    %s [Y/n] ", q)
	line, _ := p.in.ReadString('\n')
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "" || line == "y" || line == "yes"
}

func hasFlag(args []string, names ...string) bool {
	for _, a := range args {
		for _, n := range names {
			if a == n {
				return true
			}
		}
	}
	return false
}

func step(n int, title string)     { fmt.Printf("\n[%d/6] %s\n", n, title) }
func note(format string, a ...any) { fmt.Printf("    "+format+"\n", a...) }

func runSetup(args []string) error {
	if os.Geteuid() == 0 {
		return errors.New("run setup as your normal user, not with sudo (it asks for sudo itself when needed)")
	}
	p := &prompt{yes: hasFlag(args, "--yes", "-y"), in: bufio.NewReader(os.Stdin)}
	fmt.Printf("DeskBridge %s setup\n", version)

	step(1, "Install the program")
	bin, err := installSelf()
	if err != nil {
		return err
	}
	note("installed %s", bin)
	if !strings.Contains(":"+os.Getenv("PATH")+":", ":"+filepath.Dir(bin)+":") {
		note("note: %s is not on your PATH; use the full path to run deskbridge", filepath.Dir(bin))
	}

	step(2, "Pairing keys")
	_, fp, token, err := loadIdentity(configDir())
	if err != nil {
		return err
	}
	note("ready in %s (created once, kept on this PC)", configDir())

	step(3, "Permission to create virtual input devices (/dev/uinput)")
	setupUinput(p)

	step(4, "Start automatically")
	if err := setupAutostart(bin); err != nil {
		note("could not set up autostart: %v", err)
		note("start it yourself with: %s run", bin)
	}

	step(5, "Firewall")
	setupFirewall(p)

	step(6, "Laptop installer")
	out, err := writeInstallerFile(fp, token)
	if errors.Is(err, errNoBundledExe) {
		note("%v", err)
	} else if err != nil {
		return err
	} else {
		printInstallerHelp(out)
	}

	fmt.Println()
	if why := clipboardUnavailable(); why != "" {
		fmt.Println("Clipboard: OFF:", why+". Keyboard and touchpad sharing still work.")
	} else if why := probeClipboardWatch(); why != "" {
		fmt.Println("Clipboard: OFF:", why+". Keyboard and touchpad sharing still work.")
	} else {
		fmt.Println("Clipboard: on (text and images, both ways).")
	}
	fmt.Println("Done. Check on it any time with: deskbridge status")
	return nil
}

// installSelf copies the running binary to ~/.local/bin/deskbridge.
func installSelf() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe, _ = filepath.EvalSymlinks(exe)
	dst := filepath.Join(home(), ".local", "bin", "deskbridge")
	if same, _ := filepath.EvalSymlinks(dst); same == exe {
		return dst, nil
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	return dst, writeFileAtomic(dst, data, 0o755) // rename: safe even while the old binary runs
}

const udevRule = `# Added by DeskBridge: lets the logged-in user create virtual input devices.
KERNEL=="uinput", SUBSYSTEM=="misc", OPTIONS+="static_node=uinput", TAG+="uaccess", GROUP="input", MODE="0660"
`

func uinputWritable() bool { return unix.Access("/dev/uinput", unix.W_OK) == nil }

func setupUinput(p *prompt) {
	if uinputWritable() {
		note("already allowed")
		return
	}
	note("DeskBridge types and moves the pointer through the kernel's uinput device,")
	note("which is locked to root by default. It needs one udev rule (/etc/udev/rules.d/60-deskbridge-uinput.rules).")
	script := "set -e\n" +
		"cat > /etc/udev/rules.d/60-deskbridge-uinput.rules <<'EOF'\n" + udevRule + "EOF\n" +
		"echo uinput > /etc/modules-load.d/deskbridge-uinput.conf\n" +
		"modprobe uinput 2>/dev/null || true\n" +
		"udevadm control --reload-rules\n" +
		"udevadm trigger --subsystem-match=misc 2>/dev/null || udevadm trigger\n" +
		"udevadm settle 2>/dev/null || true\n"
	if !p.ask("Add the rule now with sudo?") {
		note("skipped. Run these as root later:\n%s", indent(script))
		return
	}
	if err := sudo(script); err != nil {
		note("sudo failed: %v", err)
		return
	}
	time.Sleep(500 * time.Millisecond)
	if uinputWritable() {
		note("allowed")
		return
	}
	note("the rule is in place but this session has no access yet (your system may not support")
	note("per-session access). Fallback: join the input group, then log out and back in.")
	if p.ask("Add your user to the input group with sudo?") {
		if err := sudo("usermod -aG input " + shellQuote(os.Getenv("USER"))); err != nil {
			note("sudo failed: %v", err)
		} else {
			note("done; log out and back in, and DeskBridge starts working by itself")
		}
	}
}

const unitFile = `[Unit]
Description=DeskBridge server (keyboard, touchpad and clipboard from a Windows laptop)
Documentation=` + repoURL + `
After=graphical-session.target
StartLimitIntervalSec=0

[Service]
ExecStart=%h/.local/bin/deskbridge run
Restart=always
RestartSec=3

[Install]
WantedBy=default.target
`

func unitPath() string {
	return filepath.Join(home(), ".config", "systemd", "user", "deskbridge.service")
}

func autostartPath() string {
	return filepath.Join(home(), ".config", "autostart", "deskbridge.desktop")
}

func systemdUser() bool {
	return exec.Command("systemctl", "--user", "show-environment").Run() == nil
}

func setupAutostart(bin string) error {
	if systemdUser() {
		if err := os.MkdirAll(filepath.Dir(unitPath()), 0o755); err != nil {
			return err
		}
		if err := writeFileAtomic(unitPath(), []byte(unitFile), 0o644); err != nil {
			return err
		}
		for _, a := range [][]string{{"daemon-reload"}, {"enable", "deskbridge.service"}, {"restart", "deskbridge.service"}} {
			if out, err := exec.Command("systemctl", append([]string{"--user"}, a...)...).CombinedOutput(); err != nil {
				return fmt.Errorf("systemctl --user %s: %v %s", strings.Join(a, " "), err, out)
			}
		}
		note("systemd user service enabled and started; it restarts itself if it ever stops")
		return nil
	}
	desktop := "[Desktop Entry]\nType=Application\nName=DeskBridge\nComment=Keyboard, touchpad and clipboard from a Windows laptop\nExec=" + bin + " run\nX-GNOME-Autostart-enabled=true\nNoDisplay=true\n"
	if err := os.MkdirAll(filepath.Dir(autostartPath()), 0o755); err != nil {
		return err
	}
	if err := writeFileAtomic(autostartPath(), []byte(desktop), 0o644); err != nil {
		return err
	}
	stopOthers()
	cmd := exec.Command(bin, "run")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	note("no systemd user session found; added a desktop autostart entry and started it now")
	note("minimal compositors may ignore autostart entries: add `%s run` to your compositor's startup", bin)
	return nil
}

// stopOthers stops other running deskbridge processes of this user.
func stopOthers() {
	out, _ := exec.Command("pgrep", "-u", fmt.Sprint(os.Getuid()), "-x", "deskbridge").Output()
	for _, f := range strings.Fields(string(out)) {
		var pid int
		if _, err := fmt.Sscan(f, &pid); err == nil && pid != os.Getpid() {
			syscall.Kill(pid, syscall.SIGTERM)
		}
	}
}

func setupFirewall(p *prompt) {
	port := fmt.Sprint(defaultPort)
	switch {
	case exec.Command("firewall-cmd", "--state").Run() == nil:
		// Check the saved config as well as the live one: a rule opened without
		// --permanent works until the next reboot, then silently blocks the laptop.
		open := true
		for _, q := range [][]string{
			{"--query-port=" + port + "/tcp"}, {"--query-port=" + port + "/udp"},
			{"--permanent", "--query-port=" + port + "/tcp"}, {"--permanent", "--query-port=" + port + "/udp"},
		} {
			if exec.Command("firewall-cmd", q...).Run() != nil {
				open = false
			}
		}
		if open {
			note("firewalld: port %s already open (also after reboots)", port)
			return
		}
		script := "firewall-cmd --permanent --add-port=" + port + "/tcp --add-port=" + port + "/udp && firewall-cmd --reload"
		note("firewalld is active and blocks the laptop.")
		if p.ask("Open TCP+UDP port " + port + " with sudo?") {
			if err := sudo(script); err != nil {
				note("sudo failed: %v", err)
			}
		} else {
			note("skipped. Run later: sudo sh -c '%s'", script)
		}
	case exec.Command("systemctl", "is-active", "--quiet", "ufw").Run() == nil:
		script := "ufw allow " + port + "/tcp && ufw allow " + port + "/udp"
		note("ufw is active and blocks the laptop.")
		if p.ask("Open TCP+UDP port " + port + " with sudo?") {
			if err := sudo(script); err != nil {
				note("sudo failed: %v", err)
			}
		} else {
			note("skipped. Run later: sudo sh -c '%s'", script)
		}
	default:
		note("no firewalld or ufw found. If you run another firewall, allow TCP and UDP port %s from your local network.", port)
	}
}

func sudo(script string) error {
	if os.Geteuid() == 0 {
		return run("sh", "-c", script)
	}
	if _, err := exec.LookPath("sudo"); err == nil {
		return run("sudo", "sh", "-c", script)
	}
	if _, err := exec.LookPath("doas"); err == nil {
		return run("doas", "sh", "-c", script)
	}
	return errors.New("neither sudo nor doas found")
}

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func installerPath() string { return filepath.Join(home(), "DeskBridge-Setup.exe") }

// writeInstallerFile writes the Windows exe with this PC's pairing filled in.
func writeInstallerFile(fp [32]byte, token []byte) (string, error) {
	exe, err := assets.ReadFile(windowsAsset)
	if err != nil {
		return "", errNoBundledExe
	}
	host, _ := os.Hostname()
	pr := pairing{
		Fingerprint: hex.EncodeToString(fp[:]),
		Token:       hex.EncodeToString(token),
		Host:        host + ".local",
		IP:          lanIP(),
		Port:        defaultPort,
	}
	out, err := writePairing(exe, pr)
	if err != nil {
		return "", err
	}
	return installerPath(), writeFileAtomic(installerPath(), out, 0o600)
}

func printInstallerHelp(path string) {
	note("written: %s", path)
	note("Copy it to the Windows laptop (USB stick, KDE Connect, LocalSend, ...) and double-click it.")
	note("Treat it like a password: it lets that laptop control this PC. Delete spare copies.")
}

// lanIP finds the address other machines reach this PC on (no packet is sent).
func lanIP() string {
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		return ""
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}

// probeClipboardWatch checks that the desktop allows clipboard watching.
func probeClipboardWatch() string {
	ensureSessionEnv()
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "wl-paste", "--watch", "true").CombinedOutput()
	if ctx.Err() != nil {
		return "" // still watching when the timeout hit: supported
	}
	return "this desktop does not allow clipboard watching (" + firstLine(string(out), err) + ")"
}

func runInstaller() error {
	_, fp, token, err := loadIdentity(configDir())
	if err != nil {
		return err
	}
	out, err := writeInstallerFile(fp, token)
	if err != nil {
		return err
	}
	printInstallerHelp(out)
	return nil
}

func runResetPairing(args []string) error {
	fmt.Println("This makes every existing DeskBridge-Setup.exe useless and creates a new one.")
	p := &prompt{yes: hasFlag(args, "--yes", "-y"), in: bufio.NewReader(os.Stdin)}
	if !p.ask("Continue?") {
		return nil
	}
	if err := os.RemoveAll(configDir()); err != nil {
		return err
	}
	if err := runInstaller(); err != nil {
		return err
	}
	restartService()
	fmt.Println("Done. Run the new DeskBridge-Setup.exe on the laptop (it replaces the old install).")
	return nil
}

func restartService() {
	if systemdUser() && exists(unitPath()) {
		exec.Command("systemctl", "--user", "restart", "deskbridge.service").Run()
		return
	}
	stopOthers()
	if bin := filepath.Join(home(), ".local", "bin", "deskbridge"); exists(bin) {
		cmd := exec.Command(bin, "run")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.Start()
	}
}

func runStatus() error {
	fmt.Printf("DeskBridge %s\n", version)
	if systemdUser() && exists(unitPath()) {
		out, _ := exec.Command("systemctl", "--user", "is-active", "deskbridge.service").Output()
		fmt.Printf("service: %s\n\n", strings.TrimSpace(string(out)))
		cmd := exec.Command("journalctl", "--user", "-u", "deskbridge.service", "-n", "25", "--no-pager", "-o", "short-iso")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	}
	out, _ := exec.Command("pgrep", "-u", fmt.Sprint(os.Getuid()), "-x", "deskbridge").Output()
	if len(strings.Fields(string(out))) > 1 || (len(out) > 0 && !strings.Contains(string(out), fmt.Sprint(os.Getpid()))) {
		fmt.Println("running (desktop autostart)")
	} else {
		fmt.Println("not running")
	}
	if b, err := os.ReadFile(filepath.Join(stateDir(), "deskbridge.log")); err == nil {
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		fmt.Println(strings.Join(lines[max(0, len(lines)-25):], "\n"))
	}
	return nil
}

func runUninstall(args []string) error {
	purge := hasFlag(args, "--purge")
	p := &prompt{yes: hasFlag(args, "--yes", "-y"), in: bufio.NewReader(os.Stdin)}
	if systemdUser() {
		exec.Command("systemctl", "--user", "disable", "--now", "deskbridge.service").Run()
		os.Remove(unitPath())
		exec.Command("systemctl", "--user", "daemon-reload").Run()
	}
	os.Remove(autostartPath())
	stopOthers()
	os.Remove(filepath.Join(home(), ".local", "bin", "deskbridge"))
	fmt.Println("Removed the service and the program.")
	if purge {
		os.RemoveAll(configDir())
		os.RemoveAll(stateDir())
		os.Remove(installerPath())
		fmt.Println("Removed the pairing keys and logs; existing laptop installers no longer work.")
	} else {
		fmt.Printf("Kept the pairing keys in %s (use --purge to remove them).\n", configDir())
	}
	if exists("/etc/udev/rules.d/60-deskbridge-uinput.rules") && p.ask("Remove the uinput udev rule with sudo?") {
		sudo("rm -f /etc/udev/rules.d/60-deskbridge-uinput.rules /etc/modules-load.d/deskbridge-uinput.conf && udevadm control --reload-rules")
	}
	fmt.Printf("If you opened port %d in your firewall, you can close it again.\n", defaultPort)
	fmt.Println("On the laptop: run `deskbridge.exe uninstall` from %LOCALAPPDATA%\\DeskBridge, or use the tray icon > Uninstall.")
	return nil
}

func indent(s string) string {
	return "      " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n      ")
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
