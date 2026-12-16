package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestPairingSlotMarker(t *testing.T) {
	if got := string(pairingSlot[:len(pairingMarker())]); got != string(pairingMarker()) {
		t.Fatalf("slot starts with %q, want the marker", got)
	}
}

func TestPairingRoundTrip(t *testing.T) {
	exe := append(append([]byte("MZ...code..."), pairingSlot[:]...), []byte("...more code")...)
	p := pairing{Fingerprint: strings.Repeat("ab", 32), Token: strings.Repeat("cd", 32), Host: "pc.local", IP: "192.168.1.2", Port: 24801}
	out, err := writePairing(exe, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(exe) {
		t.Fatalf("size changed: %d -> %d", len(exe), len(out))
	}
	i := bytes.Index(out, pairingMarker())
	got, ok := readPairing(out[i : i+pairingSlotSize])
	if !ok || got != p {
		t.Fatalf("read back %+v ok=%v", got, ok)
	}
	// An empty slot is "not paired".
	if _, ok := readPairing(pairingSlot[:]); ok {
		t.Fatal("empty slot reported as paired")
	}
	// Two markers must be refused rather than patching the wrong one.
	if _, err := writePairing(append(exe, pairingSlot[:]...), p); err == nil {
		t.Fatal("duplicate marker accepted")
	}
}
