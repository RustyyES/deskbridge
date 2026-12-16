//go:build windows

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// runInstall copies the exe to %LOCALAPPDATA%\DeskBridge and registers a
// sign-in task that runs it with highest privileges (so it also sees keys
// typed into admin windows), never times out, and restarts it if it fails.
// Running it again over an existing install upgrades or re-pairs it.
func runInstall(args []string) {
	exe, _ := os.Executable()
	if _, ok := loadPairing(filepath.Dir(exe)); !ok {
		msgBox("DeskBridge", notPairedText)
		return
	}
	if !elevate("install", args) {
		return
	}
	user, lad := os.Getenv("USERNAME"), os.Getenv("LOCALAPPDATA")
	if len(args) >= 2 {
		user, lad = args[0], args[1]
	}
	appDir = filepath.Join(lad, "DeskBridge")
	openLog()
	target := filepath.Join(appDir, "deskbridge.exe")

	out, _ := powershell(fmt.Sprintf(`$ErrorActionPreference='SilentlyContinue'
Stop-ScheduledTask -TaskName DeskBridge
Get-Process deskbridge | Where-Object { $_.Id -ne %d } | Stop-Process -Force
Start-Sleep -Milliseconds 700`, os.Getpid()))
	logf("install %s: stopped previous copy %s", version, strings.TrimSpace(out))

	if !strings.EqualFold(filepath.Clean(exe), filepath.Clean(target)) {
		if err := copyFile(exe, target); err != nil {
			logf("install: copy failed: %v", err)
			msgBox("DeskBridge", "Install failed: could not copy the program:\n"+err.Error())
			return
		}
		if side := filepath.Join(filepath.Dir(exe), "pairing.json"); exists(side) {
			copyFile(side, filepath.Join(appDir, "pairing.json"))
		}
	}
	os.Remove(filepath.Join(appDir, "last_server")) // a re-pair may point at a different PC

	out, err := powershell(fmt.Sprintf(`$ErrorActionPreference='Stop'
$exe = %s; $u = %s
$a = New-ScheduledTaskAction -Execute $exe
$t = New-ScheduledTaskTrigger -AtLogOn -User $u
$p = New-ScheduledTaskPrincipal -UserId $u -RunLevel Highest -LogonType Interactive
$s = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -MultipleInstances IgnoreNew -StartWhenAvailable
Register-ScheduledTask -TaskName DeskBridge -Action $a -Trigger $t -Principal $p -Settings $s -Force | Out-Null
$ErrorActionPreference='SilentlyContinue'
Remove-NetFirewallRule -DisplayName DeskBridge
New-NetFirewallRule -DisplayName DeskBridge -Direction Inbound -Program $exe -Action Allow | Out-Null
Get-NetAdapter -Physical | Where-Object { $_.MediaType -eq 'Native 802.11' } | ForEach-Object { Disable-NetAdapterPowerManagement -Name $_.Name -NoRestart }
Start-ScheduledTask -TaskName DeskBridge
Start-Sleep -Seconds 2
'task state: ' + (Get-ScheduledTask -TaskName DeskBridge).State`, psq(target), psq(user)))
	logf("install: %s (err=%v)", strings.TrimSpace(out), err)
	if err != nil {
		msgBox("DeskBridge", "Install failed:\n"+out)
		return
	}
	msgBox("DeskBridge", "DeskBridge is installed and running. It starts by itself at every sign-in.\n\n"+
		"Push the pointer off the RIGHT edge of this screen to use the PC (change the side in the tray icon menu).\n"+
		"The clipboard (text and images) is shared both ways.\n"+
		"Emergency release: Ctrl + Alt + Win.\n\n"+
		"You can now delete the setup file you ran: it contains the pairing key.")
}

func runUninstall(args []string) {
	if !elevate("uninstall", args) {
		return
	}
	out, _ := powershell(fmt.Sprintf(`$ErrorActionPreference='SilentlyContinue'
Stop-ScheduledTask -TaskName DeskBridge
Unregister-ScheduledTask -TaskName DeskBridge -Confirm:$false
Get-Process deskbridge | Where-Object { $_.Id -ne %d } | Stop-Process -Force
Remove-NetFirewallRule -DisplayName DeskBridge
'done'`, os.Getpid()))
	lad := os.Getenv("LOCALAPPDATA")
	if len(args) >= 2 {
		lad = args[1]
	}
	dir := filepath.Join(lad, "DeskBridge")
	// The running exe cannot delete itself; remove everything else.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !strings.EqualFold(e.Name(), "deskbridge.exe") {
			os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
	msgBox("DeskBridge", "DeskBridge is uninstalled ("+strings.TrimSpace(out)+").\n\nThe program file is left in "+dir+" and can be deleted.")
}

// elevate re-launches through UAC when needed. It returns true when the
// current process is already elevated and should do the work itself.
func elevate(verb string, args []string) bool {
	if windows.GetCurrentProcessToken().IsElevated() {
		return true
	}
	exe, _ := os.Executable()
	params := fmt.Sprintf(`%s "%s" "%s"`, verb, os.Getenv("USERNAME"), os.Getenv("LOCALAPPDATA"))
	if err := windows.ShellExecute(0, u16p("runas"), u16p(exe), u16p(params), nil, windows.SW_NORMAL); err != nil {
		msgBox("DeskBridge", "DeskBridge needs administrator approval to "+verb+".\n"+err.Error())
	}
	return false
}

func powershell(script string) (string, error) {
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// psq quotes a string as a PowerShell single-quoted literal.
func psq(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
