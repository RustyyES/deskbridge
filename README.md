# DeskBridge

**Use a Windows laptop's keyboard and touchpad on a Linux PC, and share the clipboard (text and images) between them.** Push the pointer off the edge of the laptop screen and it appears on the PC. Copy on one machine, paste on the other.

A small, self-contained software KVM for **Windows → Linux** over your local network. It works on **Wayland** (Hyprland, KDE Plasma, Sway, niri, GNOME, …) and X11, on any Linux distribution. It is a lightweight alternative to Synergy, Barrier, Input Leap, Deskflow, lan-mouse and Mouse Without Borders for this one setup.

- **One file on each side.** There are no dependencies and no packages to install. The Linux program is a static binary that runs on any distro, x86_64 or ARM64.
- **Pairing in one step.** `deskbridge setup` on the PC creates a Windows installer that is already paired with that PC. Double-click it on the laptop and you're done. There are no IP addresses to type and no certificates to copy.
- **Works on every Linux desktop.** Input goes through the kernel's `uinput`, not through a compositor-specific protocol. Hyprland, Sway, KDE, GNOME, niri and X11 all behave the same.
- **Clipboard with images.** Text and screenshots go both ways. Password managers that mark their entries as sensitive are respected.
- **Copy and paste files.** Copy files or folders in Explorer and paste them in Nautilus, Dolphin or Thunar, or the other way round.
- **Encrypted and LAN-only.** It uses TLS 1.3 with a pinned certificate plus a 256-bit shared secret. There is no cloud, no account and no telemetry.
- **Recovers by itself.** It reconnects automatically, keeps working when the PC's IP changes, releases stuck keys when the Wi-Fi drops, and comes back after sleep, lock and reboot.

> **Status:** actively maintained. Found a bug, or does it not work on your distro or desktop? **[Open an issue](https://github.com/RustyyES/deskbridge/issues/new/choose)**. Reports, questions and pull requests are all welcome. DeskBridge uses only long-standing OS interfaces (Win32, Linux uinput, TLS) and has no runtime dependencies, so it should keep working for a long time.

⭐ **If DeskBridge saves you time, a star on GitHub helps other people find it.**

## How it works

```
 Windows laptop  ── TLS 1.3 over your LAN ──▶  Linux PC
 (keyboard + touchpad;                         (receives input through
  low-level input hooks)                        virtual uinput devices)
         ◀──────── clipboard, both ways ────────▶
```

The laptop is in charge. When the pointer hits the screen edge you chose (right by default), DeskBridge on Windows captures the keyboard and touchpad and streams them to the PC. On the PC they come out of a virtual keyboard and a virtual absolute pointer (like a drawing tablet), so every desktop accepts them. Move back across the edge and the laptop gets its input back. The PC's own mouse and keyboard keep working normally the whole time.

## Install

You need a Linux PC and a Windows 10 or 11 laptop on the same local network.

### 1. On the Linux PC

Download `deskbridge-linux-amd64` from the [latest release](https://github.com/RustyyES/deskbridge/releases/latest). Use `-arm64` on ARM boards such as a Raspberry Pi. Then run:

```sh
chmod +x deskbridge-linux-amd64
./deskbridge-linux-amd64 setup
```

Setup explains each step and asks before it uses `sudo`:

1. It installs itself to `~/.local/bin/deskbridge`.
2. It creates the pairing keys in `~/.config/deskbridge/`.
3. It adds one udev rule so your user may create virtual input devices (`/dev/uinput`).
4. It starts a systemd user service. Without systemd it uses a desktop autostart entry.
5. It opens TCP and UDP port 24801 in firewalld or ufw, if either is active.
6. It writes **`~/DeskBridge-Setup.exe`**, which is the laptop installer, already paired with this PC.

### 2. On the Windows laptop

Copy `DeskBridge-Setup.exe` to the laptop (USB stick, LocalSend, KDE Connect, …) and double-click it. Accept the administrator prompt. Then:

- DeskBridge installs to `%LOCALAPPDATA%\DeskBridge`.
- It starts at every sign-in.
- It shows a tray icon: green is connected, grey is looking for the PC, amber is paused.

Windows SmartScreen may warn about an unrecognised app, because the program is not code-signed. Choose **More info → Run anyway**. The program reads the keyboard globally, which is exactly what a KVM must do, so some antivirus tools may flag it. The full source is here for you to review and build yourself.

**Then push the pointer off the right edge of the laptop screen.**

## Using it

| | |
|---|---|
| Go to the PC | Move the pointer off the laptop screen's edge (right by default) |
| Come back | Move the pointer back off the PC's left edge |
| PC on the other side | Tray icon → *PC is to the left of this screen* |
| Pointer too fast or slow on the PC | Tray icon → *Pointer speed on the PC* |
| Pause sharing | Tray icon → *Pause* |
| Emergency release | **Ctrl + Alt + Win** gives control back to the laptop immediately |

When you go back to the laptop, the PC's pointer is tucked into the bottom-right corner of the screen so it is out of sight. Moving the PC's own mouse brings it back. To turn this off, create an empty file `~/.config/deskbridge/keep-cursor`.

The PC's own mouse and keyboard always keep working. The corners of the edge are excluded, so the close button of a maximized window stays easy to hit.

### Copying files

Copy files or folders on one machine (Ctrl+C in Explorer, Nautilus, Dolphin, Thunar, …) and paste them on the other with Ctrl+V.

- **The files travel when you copy, not when you paste.** File managers paste by copying from a real file on disk, so the files must already be on the other machine. Small files arrive before you can press Ctrl+V. For copies over 20 MB a notification says when they are on the way and when they are ready.
- **They wait here:** `~/.cache/deskbridge/received/` on the PC and `%LOCALAPPDATA%\DeskBridge\received\` on the laptop. Pasting copies them to where you paste. They are deleted 10 minutes after you copy something else (so a copy you only pasted on the same machine does not stay on the other one), and interrupted transfers are deleted right away.
- **Limits:** up to 2 GB and 10,000 files per copy. Larger copies are not sent and a notification says so. A transfer only starts if the receiving disk has room. Copying something else cancels a transfer still in progress.
- **Cut and paste** works as copy and paste: the originals are not deleted.
- Files go over a connection of their own, so a big copy never holds up typing or text copies. A very large copy can still slow down the pointer on a weak Wi-Fi while it transfers.

## Compatibility

| PC desktop | Keyboard + touchpad | Clipboard and files |
|---|---|---|
| Hyprland, Sway, river, niri, labwc, Wayfire and other wlroots-style compositors | ✅ | ✅ needs `wl-clipboard` |
| KDE Plasma 6 (Wayland) | ✅ | ✅ needs `wl-clipboard` |
| COSMIC | ✅ | ✅ if its data-control protocol is enabled |
| GNOME (Wayland) | ✅ | ❌ GNOME does not let apps watch the clipboard |
| Any X11 session | ✅ | ❌ |

- **Linux:** any distribution with a kernel from the last decade (the uinput setup API dates from Linux 4.5), on x86_64 or ARM64. The pointer area is detected automatically for Hyprland, Sway, niri, KDE, wlr-randr and X11, with a sysfs fallback. To set it manually, write `WIDTHxHEIGHT` (for example `3840x1080`) to `~/.config/deskbridge/layout`.
- **Windows:** Windows 10 and 11, 64-bit.
- **Network:** both machines on the same LAN. The laptop finds the PC by broadcast, by the PC's last known IP, or by its `hostname.local` name, so DHCP changes don't matter.

Clipboard support is checked by `deskbridge setup`. When the clipboard is unavailable, keyboard and pointer sharing keep working and the log says why.

## Limitations

- **One direction.** The laptop drives the PC. The PC's mouse cannot move onto the laptop.
- **One laptop per PC.** To pair a different laptop, run `deskbridge reset-pairing`, which also locks out the old one.
- **Windows secure screens.** While the Windows lock screen, sign-in screen or a UAC prompt is showing, Windows hands input back to the laptop. This is by design in Windows, and DeskBridge returns control to the laptop.
- **Games with exclusive or raw input on the laptop** may not hand the pointer over.
- **Files in a ZIP or on a phone/cloud location in Explorer** (anything without a real file path) are not sent. Extract or download them first.
- **IPv4 local networks.** Networks that block broadcast and mDNS (some guest or campus Wi-Fi) still work through the PC's saved IP, as long as it doesn't change.

## Security

- All traffic is TLS 1.3. The laptop accepts only the PC's own certificate, pinned by its SHA-256 fingerprint, so there is no certificate authority to trust and nothing to intercept.
- The PC accepts only a client that presents the 256-bit secret created at setup. Anyone else is disconnected before they can send input.
- **`DeskBridge-Setup.exe` contains that secret.** Treat it like a password: anyone who has it and is on your network can control the PC. Delete spare copies. If one leaks, run `deskbridge reset-pairing`.
- Nothing leaves your local network. There are no accounts, no servers and no telemetry.
- Clipboard items that password managers mark as sensitive are not sent: Windows' `ExcludeClipboardContentFromMonitorProcessing` and KDE's `x-kde-passwordManagerHint`.

## Troubleshooting

On the PC, run:

```sh
deskbridge status      # is the service running? recent log
deskbridge selftest    # end-to-end check: discovery, TLS, pointer, clipboard
```

On the laptop, use tray icon → *Open log*. The laptop's log lines also appear in the PC's log while connected.

| Symptom | Fix |
|---|---|
| Tray icon stays grey | The PC isn't reachable. Check that port 24801 TCP+UDP is open in the PC's firewall and that both machines are on the same network. |
| Log says `cannot create virtual input devices` | Run `deskbridge setup` again and allow the udev rule. On unusual systems, add yourself to the `input` group and log in again. |
| Pointer speed or position is off on the PC | Set the area manually in `~/.config/deskbridge/layout` (see Compatibility), or change the speed from the tray. |
| Clipboard doesn't sync | Run `deskbridge status`; the log says why. Usually `wl-clipboard` is missing, or the desktop is GNOME or X11. |
| A key seems stuck on the PC | Press Ctrl + Alt + Win, or just move back to the laptop. Leaving releases every key. |
| Moved the PC to another network | Nothing to do. If the PC was reinstalled, run `deskbridge setup` and the new `DeskBridge-Setup.exe` on the laptop. |

Still stuck? [Open an issue](https://github.com/RustyyES/deskbridge/issues/new/choose) with the output of `deskbridge status` and the laptop log (tray icon → *Open log*).

## Uninstall

- **PC:** `deskbridge uninstall`. Add `--purge` to also delete the pairing keys.
- **Laptop:** tray icon → *Uninstall DeskBridge…*, then delete `%LOCALAPPDATA%\DeskBridge`.

## Build from source

You only need [Go](https://go.dev/dl/). There is no C compiler and there are no system libraries.

```sh
git clone https://github.com/RustyyES/deskbridge
cd deskbridge
./scripts/build.sh          # → dist/deskbridge-linux-amd64, -arm64, deskbridge-windows.exe
./dist/deskbridge-linux-amd64 setup
```

The Linux binary embeds the Windows program, and `setup` writes this PC's pairing into a reserved, fixed-size slot of it. Nothing is compiled on the user's machine. `go test ./...` runs the unit tests, and `deskbridge selftest` runs an end-to-end check against the running service.

The wire protocol is documented at the top of [`protocol.go`](protocol.go). Its version is frozen, and new features may only append fields, so mixed old and new builds keep working.

## FAQ

**How do I share a keyboard and mouse between Windows and Linux?** Install DeskBridge on both machines as described above. The Windows laptop's keyboard and touchpad then control the Linux PC when the pointer crosses the screen edge.

**Does it work on Wayland?** Yes. Unlike many older KVM tools, it does not need X11 or compositor-specific input protocols, because input goes through the Linux kernel's uinput.

**Can I copy a screenshot on Windows and paste it on Linux?** Yes. Images and text are shared both ways on desktops that allow clipboard access (see Compatibility).

**Is there a version for macOS, or Linux → Windows?** No. This project covers Windows → Linux only.

---

Found it useful? [Give it a star ⭐](https://github.com/RustyyES/deskbridge) so the next person searching for this finds it too.

## License and disclaimer

MIT. See [LICENSE](LICENSE).

**DISCLAIMER: USE AT YOUR OWN RISK.** DeskBridge is provided "AS IS", without warranty of any kind, express or implied, including but not limited to the warranties of merchantability, fitness for a particular purpose and non-infringement. In no event shall the authors or contributors be liable for any claim, damages, data loss, security incident, system instability or other liability, whether in an action of contract, tort or otherwise, arising from, out of or in connection with the software or its use, installation or removal, whether such issues occur now or in the future, including with future versions of Windows, Linux or any other software.

DeskBridge captures keyboard and pointer input and changes system configuration (udev rules, firewall rules, scheduled tasks, network adapter power settings). You are solely responsible for deciding whether it is suitable and safe for your systems and network, and for complying with any policy that applies to the devices you install it on (for example, an employer's). The project is not affiliated with Microsoft, the Linux Foundation or any desktop environment project. All trademarks belong to their owners.
