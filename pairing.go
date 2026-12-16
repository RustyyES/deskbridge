package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// Pairing: the PC owns a self-generated TLS certificate and a random token.
// `deskbridge setup` on the PC writes the certificate's fingerprint and the
// token into a fixed slot inside a copy of the Windows exe. Carrying that file
// to the laptop is the pairing: no codes, no accounts, no cloud.

const pairingSlotSize = 512

// pairingSlot is the slot. It is the only copy of the marker in the Windows
// exe: the marker string itself is stored reversed (see pairingMarker), so the
// writer always finds exactly one match.
var pairingSlot = [pairingSlotSize]byte{'D', 'E', 'S', 'K', 'B', 'R', 'I', 'D', 'G', 'E', '-', 'P', 'A', 'I', 'R', '-', 'S', 'L', 'O', 'T', '-', 'V', '1', ':'}

func pairingMarker() []byte {
	r := []byte(":1V-TOLS-RIAP-EGDIRBKSED")
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return r
}

type pairing struct {
	Fingerprint string `json:"fp"`              // hex SHA-256 of the PC's certificate
	Token       string `json:"token"`           // hex shared secret
	Host        string `json:"host,omitempty"`  // e.g. mypc.local
	IP          string `json:"ip,omitempty"`    // first guess; discovery finds the PC anyway
	Port        int    `json:"port,omitempty"`  // defaultPort when 0
}

func (p pairing) keys() (fp [32]byte, token []byte, err error) {
	f, err1 := hex.DecodeString(p.Fingerprint)
	t, err2 := hex.DecodeString(p.Token)
	if err1 != nil || err2 != nil || len(f) != 32 || len(t) != 32 {
		return fp, nil, errors.New("pairing data is malformed")
	}
	copy(fp[:], f)
	return fp, t, nil
}

// writePairing returns a copy of exe with the slot filled in.
func writePairing(exe []byte, p pairing) ([]byte, error) {
	m := pairingMarker()
	i := bytes.Index(exe, m)
	if i < 0 || bytes.Contains(exe[i+1:], m) {
		return nil, errors.New("pairing slot not found exactly once in the Windows exe")
	}
	js, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	if len(js) > pairingSlotSize-len(m)-1 {
		return nil, fmt.Errorf("pairing data too large (%d bytes)", len(js))
	}
	out := bytes.Clone(exe)
	area := out[i+len(m) : i+pairingSlotSize]
	clear(area)
	copy(area, js)
	return out, nil
}

// readPairing parses a filled slot (or a standalone JSON pairing file).
func readPairing(b []byte) (pairing, bool) {
	if m := pairingMarker(); bytes.HasPrefix(b, m) {
		b = b[len(m):]
		if n := bytes.IndexByte(b, 0); n >= 0 {
			b = b[:n]
		}
	}
	var p pairing
	if len(bytes.TrimSpace(b)) == 0 || json.Unmarshal(b, &p) != nil {
		return pairing{}, false
	}
	if _, _, err := p.keys(); err != nil {
		return pairing{}, false
	}
	return p, true
}
