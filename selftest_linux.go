//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// runSelftest talks to the running service exactly like the laptop does:
// discovery, pinned TLS, pointer moves, clipboard both ways.
func runSelftest() error {
	_, fp, token, err := loadIdentity(configDir())
	if err != nil {
		return err
	}
	uc, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return err
	}
	uc.WriteTo(append(append([]byte{}, discoverQuery...), discoveryTag(token)...), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: defaultPort})
	uc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 64)
	n, _, err := uc.ReadFrom(buf)
	uc.Close()
	if err != nil || !bytes.Equal(buf[:n], discoverReply) {
		return fmt.Errorf("discovery: no answer (is the service running? `deskbridge status`)")
	}
	fmt.Println("ok   discovery")

	dial := func(ch byte) (*peer, error) {
		c, err := tls.Dial("tcp", "127.0.0.1:"+strconv.Itoa(defaultPort), pinnedTLS(fp))
		if err != nil {
			return nil, err
		}
		p := &peer{c: c}
		if err := p.send(mHello, append(append([]byte{}, token...), ch, protocolVersion)); err != nil {
			return nil, err
		}
		t, pl, err := readFrame(c, 5*time.Second, maxFrame)
		if err != nil || t != mWelcome || len(pl) < 4 {
			return nil, fmt.Errorf("handshake: %v", err)
		}
		fmt.Printf("ok   channel %d connected, PC screen area %dx%d\n", ch, u16(pl), u16(pl[2:]))
		return p, nil
	}
	in, err := dial(chInput)
	if err != nil {
		return err
	}
	defer in.c.Close()
	in.send(mEnter, nil)
	in.send(mMove, append(put16(65535/2), put16(65535/2)...))
	in.send(mLeave, nil)
	fmt.Println("ok   pointer moved to the screen centre")

	cl, err := dial(chClip)
	if err != nil {
		return err
	}
	defer cl.c.Close()
	if why := clipboardUnavailable(); why != "" {
		fmt.Println("skip clipboard:", why)
		return nil
	}
	want := fmt.Sprintf("deskbridge selftest %d", time.Now().UnixNano())
	cl.send(mClipText, []byte(want))
	time.Sleep(700 * time.Millisecond)
	if got, _ := wlPaste("--no-newline"); string(got) != want {
		return fmt.Errorf("laptop->PC text: clipboard holds %q", got)
	}
	fmt.Println("ok   laptop -> PC text")

	want2 := fmt.Sprintf("deskbridge selftest reverse %d", time.Now().UnixNano())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "wl-copy")
	cmd.Stdin = strings.NewReader(want2)
	if err := cmd.Run(); err != nil {
		return err
	}
	for deadline := time.Now().Add(5 * time.Second); ; {
		if time.Now().After(deadline) {
			return fmt.Errorf("PC->laptop text: nothing arrived")
		}
		t, p, err := readFrame(cl.c, 5*time.Second, maxFrame)
		if err != nil {
			return fmt.Errorf("PC->laptop text: %v", err)
		}
		if t == mClipText {
			if string(p) != want2 {
				return fmt.Errorf("PC->laptop text: got %q", p)
			}
			break
		}
	}
	fmt.Println("ok   PC -> laptop text")

	img := testPNG()
	cl.send(mClipPNG, img)
	time.Sleep(700 * time.Millisecond)
	if got, _ := wlPaste("--type", "image/png"); !bytes.Equal(got, img) {
		return fmt.Errorf("laptop->PC image: got %d bytes", len(got))
	}
	fmt.Println("ok   laptop -> PC image")

	fl, err := dial(chFile)
	if err != nil {
		return err
	}
	defer fl.c.Close()
	if err := selftestFiles(fl); err != nil {
		return err
	}
	fmt.Println("all checks passed")
	return nil
}

// selftestFiles copies a folder and a file "from the laptop", checks they can
// be pasted on the PC, then copies a file on the PC and checks it arrives.
func selftestFiles(fl *peer) error {
	src := filepath.Join(home(), ".cache", "deskbridge", "selftest")
	os.RemoveAll(src)
	defer os.RemoveAll(src)
	stamp := fmt.Sprint(time.Now().UnixNano())
	os.MkdirAll(filepath.Join(src, "folder"), 0o755)
	os.WriteFile(filepath.Join(src, "folder", "inner.txt"), []byte("inner "+stamp), 0o644)
	os.WriteFile(filepath.Join(src, "top file.txt"), []byte("top "+stamp), 0o644)
	job, err := collectFiles([]string{filepath.Join(src, "folder"), filepath.Join(src, "top file.txt")})
	if err != nil {
		return err
	}
	job.hdr.ID = uint64(time.Now().UnixNano())
	if err := streamFiles(fl, job, func() bool { return false }); err != nil {
		return err
	}
	time.Sleep(time.Second)
	types, _ := wlPaste("--list-types")
	if !strings.Contains(string(types), "x-special/gnome-copied-files") || !strings.Contains(string(types), "text/uri-list") {
		return fmt.Errorf("laptop->PC files: clipboard offers %q", types)
	}
	list, _ := wlPaste("--type", "text/uri-list")
	paths := fileListPaths(list)
	if len(paths) != 2 {
		return fmt.Errorf("laptop->PC files: clipboard lists %q", list)
	}
	if b, _ := os.ReadFile(filepath.Join(paths[0], "inner.txt")); string(b) != "inner "+stamp {
		return fmt.Errorf("laptop->PC files: folder content wrong")
	}
	if b, _ := os.ReadFile(paths[1]); string(b) != "top "+stamp {
		return fmt.Errorf("laptop->PC files: file content wrong")
	}
	fmt.Println("ok   laptop -> PC files (folder + file, pastable in Nautilus and Dolphin)")

	back := filepath.Join(src, "from pc.txt")
	os.WriteFile(back, []byte("back "+stamp), 0o644)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "wl-copy", "--type", "text/uri-list")
	cmd.Stdin = strings.NewReader((&url.URL{Scheme: "file", Path: back}).String() + "\r\n")
	if err := cmd.Run(); err != nil {
		return err
	}
	recvDir := filepath.Join(src, "recv")
	r := &fileReceiver{base: recvDir, free: freeSpace}
	for {
		t, p, err := readFrame(fl.c, 5*time.Second, maxFrame)
		if err != nil {
			return fmt.Errorf("PC->laptop files: %v", err)
		}
		roots, err := r.handle(t, p)
		if err != nil {
			return fmt.Errorf("PC->laptop files: %v", err)
		}
		if roots != nil {
			if b, _ := os.ReadFile(roots[0]); len(roots) != 1 || string(b) != "back "+stamp {
				return fmt.Errorf("PC->laptop files: wrong content")
			}
			break
		}
	}
	fmt.Println("ok   PC -> laptop files")
	return nil
}

func testPNG() []byte {
	dib := make([]byte, 40+8)
	binary.LittleEndian.PutUint32(dib[0:], 40)
	binary.LittleEndian.PutUint32(dib[4:], 2)
	binary.LittleEndian.PutUint32(dib[8:], 1)
	binary.LittleEndian.PutUint16(dib[12:], 1)
	binary.LittleEndian.PutUint16(dib[14:], 32)
	copy(dib[40:], []byte{0, 0, 255, 0, 255, 0, 0, 0})
	p, _ := dibToPNG(dib)
	return p
}
