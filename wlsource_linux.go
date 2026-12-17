//go:build linux

package main

// A minimal Wayland client that puts data on the clipboard in several MIME
// types at once (wl-copy offers only one type per item, and Nautilus pastes
// files only from its own type while KDE uses text/uri-list). It speaks the
// data-control protocol, the same one wl-clipboard uses, and serves pastes
// until another program takes the clipboard.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

type wlConn struct {
	c      *net.UnixConn
	nextID uint32
	buf    []byte
	fds    []int
}

type wlMsg struct {
	obj  uint32
	op   uint16
	data []byte
}

func (m *wlMsg) u32() uint32 {
	if len(m.data) < 4 {
		return 0
	}
	v := binary.NativeEndian.Uint32(m.data)
	m.data = m.data[4:]
	return v
}

func (m *wlMsg) str() string {
	n := int(m.u32())
	if n == 0 || n > len(m.data) {
		return ""
	}
	s := string(m.data[:n-1])
	m.data = m.data[min(len(m.data), (n+3)&^3):]
	return s
}

func wlU32(v uint32) []byte { return binary.NativeEndian.AppendUint32(nil, v) }

func wlStr(s string) []byte {
	b := wlU32(uint32(len(s) + 1))
	b = append(b, s...)
	b = append(b, 0)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

func (w *wlConn) newID() uint32 { w.nextID++; return w.nextID }

func (w *wlConn) request(obj uint32, op uint16, args ...[]byte) error {
	var body []byte
	for _, a := range args {
		body = append(body, a...)
	}
	msg := wlU32(obj)
	msg = append(msg, wlU32(uint32(8+len(body))<<16|uint32(op))...)
	msg = append(msg, body...)
	w.c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, err := w.c.Write(msg)
	return err
}

func (w *wlConn) read(timeout time.Duration) (wlMsg, error) {
	for {
		if len(w.buf) >= 8 {
			size := int(binary.NativeEndian.Uint32(w.buf[4:]) >> 16)
			if size < 8 {
				return wlMsg{}, errors.New("wayland: bad message")
			}
			if len(w.buf) >= size {
				m := wlMsg{
					obj:  binary.NativeEndian.Uint32(w.buf),
					op:   uint16(binary.NativeEndian.Uint32(w.buf[4:])),
					data: append([]byte(nil), w.buf[8:size]...),
				}
				w.buf = w.buf[size:]
				return m, nil
			}
		}
		if timeout > 0 {
			w.c.SetReadDeadline(time.Now().Add(timeout))
		} else {
			w.c.SetReadDeadline(time.Time{})
		}
		b := make([]byte, 4096)
		oob := make([]byte, unix.CmsgSpace(28*4))
		n, oobn, _, _, err := w.c.ReadMsgUnix(b, oob)
		if oobn > 0 {
			if scms, e := unix.ParseSocketControlMessage(oob[:oobn]); e == nil {
				for _, s := range scms {
					if fds, e := unix.ParseUnixRights(&s); e == nil {
						w.fds = append(w.fds, fds...)
					}
				}
			}
		}
		if err != nil {
			return wlMsg{}, err
		}
		w.buf = append(w.buf, b[:n]...)
	}
}

func (w *wlConn) close() {
	w.c.Close()
	for _, fd := range w.fds {
		unix.Close(fd)
	}
}

// wlSetSelection sets the clipboard to offers (MIME type -> bytes). It returns
// once the compositor has accepted it and keeps serving pastes in the
// background until the clipboard is replaced.
func wlSetSelection(offers map[string][]byte) error {
	path := os.Getenv("WAYLAND_DISPLAY")
	if path == "" {
		return errors.New("no Wayland session")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), path)
	}
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	w := &wlConn{c: c, nextID: 1} // 1 is wl_display
	keep := false
	defer func() {
		if !keep {
			w.close()
		}
	}()

	registry := w.newID()
	w.request(1, 1, wlU32(registry)) // wl_display.get_registry
	sync := w.newID()
	if err := w.request(1, 0, wlU32(sync)); err != nil { // wl_display.sync
		return err
	}
	var seatName, mgrName, mgrVer uint32
	var mgrIface string
	for done := false; !done; {
		m, err := w.read(3 * time.Second)
		if err != nil {
			return err
		}
		switch {
		case m.obj == 1 && m.op == 0:
			return wlError(m)
		case m.obj == registry && m.op == 0: // global
			name, iface, ver := m.u32(), m.str(), m.u32()
			switch {
			case iface == "wl_seat" && seatName == 0:
				seatName = name
			case iface == "ext_data_control_manager_v1":
				mgrName, mgrIface, mgrVer = name, iface, 1
			case iface == "zwlr_data_control_manager_v1" && mgrIface == "":
				mgrName, mgrIface, mgrVer = name, iface, min(ver, 2)
			}
		case m.obj == sync && m.op == 0:
			done = true
		}
	}
	if seatName == 0 || mgrIface == "" {
		return errors.New("this desktop does not offer the Wayland data-control protocol")
	}
	bind := func(name uint32, iface string, ver uint32) uint32 {
		id := w.newID()
		w.request(registry, 0, wlU32(name), wlStr(iface), wlU32(ver), wlU32(id))
		return id
	}
	seat := bind(seatName, "wl_seat", 1)
	mgr := bind(mgrName, mgrIface, mgrVer)
	src := w.newID()
	w.request(mgr, 0, wlU32(src)) // create_data_source
	for mime := range offers {
		w.request(src, 0, wlStr(mime)) // offer
	}
	dev := w.newID()
	w.request(mgr, 1, wlU32(dev), wlU32(seat)) // get_data_device
	w.request(dev, 0, wlU32(src))              // set_selection
	sync2 := w.newID()
	if err := w.request(1, 0, wlU32(sync2)); err != nil {
		return err
	}
	if cancelled, err := w.serve(src, offers, sync2, 3*time.Second); err != nil {
		return err
	} else if cancelled {
		return nil // replaced already
	}
	keep = true
	go func() {
		defer w.close()
		w.serve(src, offers, 0, 0)
	}()
	return nil
}

// serve answers paste requests until the source is cancelled, the callback
// "until" fires (when non-zero), or the connection fails.
func (w *wlConn) serve(src uint32, offers map[string][]byte, until uint32, timeout time.Duration) (cancelled bool, err error) {
	for {
		m, err := w.read(timeout)
		if err != nil {
			return false, err
		}
		switch {
		case m.obj == 1 && m.op == 0:
			return false, wlError(m)
		case until != 0 && m.obj == until && m.op == 0:
			return false, nil
		case m.obj == src && m.op == 0: // send(mime, fd)
			mime := m.str()
			if len(w.fds) == 0 {
				continue
			}
			fd := w.fds[0]
			w.fds = w.fds[1:]
			data, ok := offers[mime]
			go func() {
				f := os.NewFile(uintptr(fd), "paste")
				if ok {
					f.Write(data)
				}
				f.Close()
			}()
		case m.obj == src && m.op == 1: // cancelled: someone else owns the clipboard now
			return true, nil
		}
	}
}

func wlError(m wlMsg) error {
	obj, code, msg := m.u32(), m.u32(), m.str()
	return fmt.Errorf("wayland error on object %d (code %d): %s", obj, code, msg)
}
