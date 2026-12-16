//go:build linux

package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	evSyn = 0
	evKey = 1
	evRel = 2
	evAbs = 3

	relHWheel      = 6
	relWheel       = 8
	relWheelHiRes  = 11
	relHWheelHiRes = 12

	absX   = 0
	absY   = 1
	absMax = 65535

	uiSetEvBit  = 0x40045564
	uiSetKeyBit = 0x40045565
	uiSetRelBit = 0x40045566
	uiSetAbsBit = 0x40045567
	uiDevCreate = 0x5501
	uiDevSetup  = 0x405c5503 // struct uinput_setup, 92 bytes
	uiAbsSetup  = 0x401c5504 // struct uinput_abs_setup, 28 bytes
)

var buttonCodes = map[byte]uint16{
	btnLeft: 0x110, btnRight: 0x111, btnMiddle: 0x112, btnBack: 0x113, btnForward: 0x114,
}

type uidev struct{ f *os.File }

func ioctlPtr(fd uintptr, req uintptr, p unsafe.Pointer) error {
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, fd, req, uintptr(p)); e != 0 {
		return e
	}
	return nil
}

func ioctlInt(fd uintptr, req uintptr, v uintptr) error {
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, fd, req, v); e != 0 {
		return e
	}
	return nil
}

func newUidev(name string, product uint16, setup func(fd uintptr) error) (*uidev, error) {
	f, err := os.OpenFile("/dev/uinput", os.O_WRONLY, 0)
	if err != nil {
		return nil, err
	}
	fd := f.Fd()
	if err := setup(fd); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s setup: %w", name, err)
	}
	s := make([]byte, 92)
	binary.LittleEndian.PutUint16(s[0:], 0x06) // BUS_VIRTUAL
	binary.LittleEndian.PutUint16(s[2:], 0x1209)
	binary.LittleEndian.PutUint16(s[4:], product)
	binary.LittleEndian.PutUint16(s[6:], 1)
	copy(s[8:87], name)
	if err := ioctlPtr(fd, uiDevSetup, unsafe.Pointer(&s[0])); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s UI_DEV_SETUP: %w", name, err)
	}
	if err := ioctlInt(fd, uiDevCreate, 0); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s UI_DEV_CREATE: %w", name, err)
	}
	return &uidev{f: f}, nil
}

// emit writes the events followed by SYN_REPORT in a single write.
func (d *uidev) emit(evs ...[3]int32) error {
	buf := make([]byte, 24*(len(evs)+1)) // struct input_event on 64-bit; trailing zeros = SYN_REPORT
	for i, e := range evs {
		o := i * 24
		binary.LittleEndian.PutUint16(buf[o+16:], uint16(e[0]))
		binary.LittleEndian.PutUint16(buf[o+18:], uint16(e[1]))
		binary.LittleEndian.PutUint32(buf[o+20:], uint32(e[2]))
	}
	_, err := d.f.Write(buf)
	return err
}

// injector owns two virtual devices: a keyboard and an absolute pointer
// (the same shape as a VM "tablet" mouse, which libinput handles natively).
type injector struct {
	mu         sync.Mutex
	kbd, ptr   *uidev
	keys       map[uint16]bool
	btns       map[uint16]bool
	accV, accH int32
}

func newInjector() (*injector, error) {
	kbd, err := newUidev("DeskBridge Keyboard", 0xdb01, func(fd uintptr) error {
		if err := ioctlInt(fd, uiSetEvBit, evKey); err != nil {
			return err
		}
		for c := uintptr(1); c < 256; c++ {
			if err := ioctlInt(fd, uiSetKeyBit, c); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	ptr, err := newUidev("DeskBridge Pointer", 0xdb02, func(fd uintptr) error {
		for _, ev := range []uintptr{evKey, evAbs, evRel} {
			if err := ioctlInt(fd, uiSetEvBit, ev); err != nil {
				return err
			}
		}
		for _, c := range buttonCodes {
			if err := ioctlInt(fd, uiSetKeyBit, uintptr(c)); err != nil {
				return err
			}
		}
		for _, r := range []uintptr{relWheel, relHWheel, relWheelHiRes, relHWheelHiRes} {
			if err := ioctlInt(fd, uiSetRelBit, r); err != nil {
				return err
			}
		}
		for _, a := range []uint16{absX, absY} {
			if err := ioctlInt(fd, uiSetAbsBit, uintptr(a)); err != nil {
				return err
			}
			s := make([]byte, 28)
			binary.LittleEndian.PutUint16(s[0:], a)
			binary.LittleEndian.PutUint32(s[12:], absMax) // absinfo.maximum
			if err := ioctlPtr(fd, uiAbsSetup, unsafe.Pointer(&s[0])); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		kbd.f.Close()
		return nil, err
	}
	return &injector{kbd: kbd, ptr: ptr, keys: map[uint16]bool{}, btns: map[uint16]bool{}}, nil
}

// key presses or releases a key. Windows auto-repeat downs are dropped: the
// compositor generates its own repeat for held keys.
func (in *injector) key(code uint16, down bool) {
	if code == 0 || code > 255 {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.keys[code] == down {
		return
	}
	in.keys[code] = down
	in.kbd.emit([3]int32{evKey, int32(code), b2i(down)})
}

func (in *injector) button(b byte, down bool) {
	code, ok := buttonCodes[b]
	if !ok {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.btns[code] == down {
		return
	}
	in.btns[code] = down
	in.ptr.emit([3]int32{evKey, int32(code), b2i(down)})
}

func (in *injector) move(x, y uint16) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.ptr.emit([3]int32{evAbs, absX, int32(x)}, [3]int32{evAbs, absY, int32(y)})
}

// wheel takes Windows-style deltas (120 = one notch) and emits both the
// high-resolution axis and whole notches for older clients.
func (in *injector) wheel(v, h int16) {
	in.mu.Lock()
	defer in.mu.Unlock()
	var evs [][3]int32
	if v != 0 {
		in.accV += int32(v)
		evs = append(evs, [3]int32{evRel, relWheelHiRes, int32(v)})
		if n := in.accV / 120; n != 0 {
			in.accV -= n * 120
			evs = append(evs, [3]int32{evRel, relWheel, n})
		}
	}
	if h != 0 {
		in.accH += int32(h)
		evs = append(evs, [3]int32{evRel, relHWheelHiRes, int32(h)})
		if n := in.accH / 120; n != 0 {
			in.accH -= n * 120
			evs = append(evs, [3]int32{evRel, relHWheel, n})
		}
	}
	if len(evs) > 0 {
		in.ptr.emit(evs...)
	}
}

// releaseAll lifts every key and button still held, so a dropped link or a
// leave can never leave a stuck modifier on the PC.
func (in *injector) releaseAll() {
	in.mu.Lock()
	defer in.mu.Unlock()
	for code, down := range in.keys {
		if down {
			in.kbd.emit([3]int32{evKey, int32(code), 0})
		}
	}
	for code, down := range in.btns {
		if down {
			in.ptr.emit([3]int32{evKey, int32(code), 0})
		}
	}
	in.keys = map[uint16]bool{}
	in.btns = map[uint16]bool{}
	in.accV, in.accH = 0, 0
}

func b2i(b bool) int32 {
	if b {
		return 1
	}
	return 0
}
