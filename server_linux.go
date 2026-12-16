//go:build linux

package main

import (
	"bytes"
	"crypto/subtle"
	"crypto/tls"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

type server struct {
	token []byte
	inj   *injector
	clip  *linuxClip

	mu       sync.Mutex
	input    *peer
	clipPeer *peer
}

func runServer() {
	cert, _, token, err := loadIdentity(configDir())
	if err != nil {
		log.Fatalf("cannot load or create the pairing identity in %s: %v", configDir(), err)
	}
	s := &server{token: token}
	s.clip = &linuxClip{send: s.sendClip}

	ln, err := tls.Listen("tcp", ":"+strconv.Itoa(defaultPort), &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
	})
	if err != nil {
		log.Printf("cannot listen on TCP port %d: %v (is another DeskBridge already running?)", defaultPort, err)
		os.Exit(1)
	}

	// Virtual devices: keep retrying, so granting /dev/uinput access later
	// (deskbridge setup) takes effect without a restart.
	for {
		s.inj, err = newInjector()
		if err == nil {
			break
		}
		logOnce("cannot create virtual input devices: %v. Run `deskbridge setup` to grant access to /dev/uinput; retrying every 10s", err)
		time.Sleep(10 * time.Second)
	}

	go s.clip.watchLoop()
	go s.discovery()
	log.Printf("DeskBridge %s listening on port %d", version, defaultPort)
	for {
		c, err := ln.Accept()
		if err != nil {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		go s.handle(c)
	}
}

func (s *server) handle(c net.Conn) {
	defer c.Close()
	t, p, err := readFrame(c, 10*time.Second, maxHello)
	if err != nil || t != mHello || len(p) < 33 || subtle.ConstantTimeCompare(p[:32], s.token) != 1 {
		log.Printf("refused a connection from %s (not the paired laptop)", c.RemoteAddr())
		return
	}
	ch := p[32]
	if ch != chInput && ch != chClip {
		return
	}
	pr := &peer{c: c}
	w, h := layoutSize()
	if err := pr.send(mWelcome, append(put16(uint16(w)), put16(uint16(h))...)); err != nil {
		return
	}

	stop := make(chan struct{})
	defer close(stop)
	go func() {
		t := time.NewTicker(pingEvery)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if pr.send(mPing, nil) != nil {
					c.Close()
					return
				}
			}
		}
	}()

	slot := &s.input
	if ch == chClip {
		slot = &s.clipPeer
	}
	s.mu.Lock()
	old := *slot
	*slot = pr
	s.mu.Unlock()
	if old != nil {
		old.c.Close() // the laptop reconnected: the old link is dead
	}
	if ch == chInput {
		log.Printf("laptop connected from %s (PC screen area %dx%d)", c.RemoteAddr(), w, h)
	}
	defer func() {
		s.mu.Lock()
		mine := *slot == pr
		if mine {
			*slot = nil
		}
		s.mu.Unlock()
		if mine && ch == chInput {
			s.inj.releaseAll()
		}
	}()

	for {
		t, p, err := readFrame(c, deadAfter, maxFrame)
		if err != nil {
			if ch == chInput {
				log.Printf("laptop disconnected: %v", err)
			}
			return
		}
		switch t {
		case mMove:
			if len(p) >= 4 {
				s.inj.move(u16(p[0:]), u16(p[2:]))
			}
		case mKey:
			if len(p) >= 3 {
				s.inj.key(u16(p), p[2] == 1)
			}
		case mButton:
			if len(p) >= 2 {
				s.inj.button(p[0], p[1] == 1)
			}
		case mWheel:
			if len(p) >= 4 {
				s.inj.wheel(int16(u16(p[0:])), int16(u16(p[2:])))
			}
		case mLeave:
			s.inj.releaseAll()
			if !exists(filepath.Join(configDir(), "keep-cursor")) {
				// Tuck the pointer into the bottom-right corner pixel so it is out of
				// sight while the laptop is in use; the PC's own mouse brings it back.
				s.inj.move(65535, 65535)
			}
		case mLog:
			log.Printf("laptop: %s", p)
		case mClipText, mClipPNG:
			if ch == chClip && len(p) <= maxClip {
				s.clip.set(t, p)
			}
		}
	}
}

func (s *server) sendClip(kind byte, data []byte) {
	s.mu.Lock()
	p := s.clipPeer
	s.mu.Unlock()
	if p != nil && p.send(kind, data) != nil {
		p.c.Close()
	}
}

// discovery answers the laptop's LAN broadcast, so a changed PC address never
// needs reconfiguring.
func (s *server) discovery() {
	want := append(append([]byte{}, discoverQuery...), discoveryTag(s.token)...)
	for {
		pc, err := net.ListenPacket("udp4", ":"+strconv.Itoa(defaultPort))
		if err != nil {
			logOnce("discovery unavailable (UDP port %d): %v", defaultPort, err)
			time.Sleep(10 * time.Second)
			continue
		}
		buf := make([]byte, 64)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				break
			}
			if bytes.Equal(buf[:n], want) {
				pc.WriteTo(discoverReply, addr)
			}
		}
		pc.Close()
	}
}
