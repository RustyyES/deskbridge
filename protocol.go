// DeskBridge: use a Windows laptop's keyboard and touchpad on a Linux PC, and
// share the clipboard (text and images) between them, over the local network.
//
// The Linux build is the server: it receives input and replays it through the
// kernel's uinput virtual devices, so it works on any desktop and any distro.
// The Windows build is the client: low-level hooks capture input once the
// cursor crosses a screen edge.
//
// Wire protocol v1 (frozen: new fields are appended, unknown message types
// are ignored, so old and new builds keep talking to each other):
// one TLS 1.3 connection per channel, frames of [u32 length][u8 type][payload].
package main

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

// version is set at release build time with -ldflags "-X main.version=...".
var version = "dev"

const (
	defaultPort     = 24801
	protocolVersion = 1
	maxFrame        = 48 << 20 // hard ceiling for one frame
	maxHello        = 64       // the only frame an unauthenticated peer may send
	maxClip         = 40 << 20 // clipboard items above this are not synced

	chInput byte = 1 // small, latency-critical input events
	chClip  byte = 2 // clipboard items, kept apart so a big image never delays a keystroke
	chFile  byte = 3 // copied files (see files.go); older servers refuse it and files are just not shared

	mHello    byte = 1  // client->server: token[32] channel[1] protocolVersion[1]
	mWelcome  byte = 2  // server->client: layoutW u16, layoutH u16 (more may follow)
	mPing     byte = 3  // both ways every pingEvery; silence for deadAfter = dead link
	mEnter    byte = 10 // cursor crossed onto the PC
	mLeave    byte = 11 // cursor went back; server releases every held key/button
	mMove     byte = 12 // x u16, y u16: absolute, normalized 0..65535 over the PC layout
	mButton   byte = 13 // button u8, down u8
	mWheel    byte = 14 // vertical i16, horizontal i16, in 1/120 notch units
	mKey      byte = 15 // evdev code u16, down u8
	mLog      byte = 20 // client log line, written to the server's log
	mClipText byte = 30 // UTF-8, LF line endings
	mClipPNG  byte = 31 // PNG bytes

	mFilesBegin  byte = 40 // JSON filesHeader
	mFileData    byte = 41 // next bytes of the current file
	mFilesEnd    byte = 42 // transfer complete
	mFilesAbort  byte = 43 // sender gave up (superseded by a newer copy)
	mFilesReject byte = 44 // receiver cannot take the transfer; sender stops

	mClipFiles byte = 0xF0 // internal only: clipboard holds files (never sent)

	pingEvery = time.Second
	deadAfter = 4 * time.Second
)

const (
	btnLeft    byte = 1
	btnRight   byte = 2
	btnMiddle  byte = 3
	btnBack    byte = 4
	btnForward byte = 5
)

var (
	discoverQuery = []byte("DESKBRIDGE?")
	discoverReply = []byte("DESKBRIDGE!")
)

func appendFrame(dst []byte, t byte, p []byte) []byte {
	var h [5]byte
	binary.BigEndian.PutUint32(h[:4], uint32(1+len(p)))
	h[4] = t
	dst = append(dst, h[:]...)
	return append(dst, p...)
}

// readFrame reads one frame of at most limit bytes. idle bounds the wait for
// the frame to start; the body then gets extra time in proportion to its size,
// so a large image on slow Wi-Fi is not mistaken for a dead link.
func readFrame(c net.Conn, idle time.Duration, limit int) (byte, []byte, error) {
	var h [5]byte
	c.SetReadDeadline(time.Now().Add(idle))
	if _, err := io.ReadFull(c, h[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint32(h[:4]))
	if n < 1 || n > limit+1 {
		return 0, nil, errors.New("frame size out of range")
	}
	p := make([]byte, n-1)
	c.SetReadDeadline(time.Now().Add(idle + transferTime(len(p))))
	if _, err := io.ReadFull(c, p); err != nil {
		return 0, nil, err
	}
	return h[4], p, nil
}

// transferTime is a generous allowance for moving n bytes (about 4 Mbit/s).
func transferTime(n int) time.Duration {
	return time.Duration(n/(512<<10)) * time.Second
}

// peer serializes writes to one connection and bounds each with a deadline,
// so a stuck link fails fast instead of blocking forever.
type peer struct {
	c  net.Conn
	mu sync.Mutex
}

func (p *peer) send(t byte, payload []byte) error {
	return p.sendRaw(appendFrame(make([]byte, 0, 5+len(payload)), t, payload))
}

func (p *peer) sendRaw(b []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.c.SetWriteDeadline(time.Now().Add(5*time.Second + transferTime(len(b))))
	_, err := p.c.Write(b)
	return err
}

// discoveryTag lets the server answer broadcast discovery only for its own client.
func discoveryTag(token []byte) []byte {
	s := sha256.Sum256(append([]byte("deskbridge-discovery:"), token...))
	return s[:8]
}

func clipHash(kind byte, b []byte) [32]byte {
	h := sha256.New()
	h.Write([]byte{kind})
	h.Write(b)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func u16(b []byte) uint16 { return binary.BigEndian.Uint16(b) }

func put16(v uint16) []byte {
	var b [2]byte
	binary.BigEndian.PutUint16(b[:], v)
	return b[:]
}
