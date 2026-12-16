//go:build linux

package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"time"
)

// loadIdentity loads the PC's TLS key pair and shared token, creating them on
// first use. They never leave this PC except inside DeskBridge-Setup.exe.
func loadIdentity(dir string) (tls.Certificate, [32]byte, []byte, error) {
	var fp [32]byte
	certPath, keyPath, tokPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"), filepath.Join(dir, "token")
	if !exists(certPath) || !exists(keyPath) || !exists(tokPath) {
		if err := createIdentity(dir, certPath, keyPath, tokPath); err != nil {
			return tls.Certificate{}, fp, nil, err
		}
	}
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, fp, nil, err
	}
	raw, err := os.ReadFile(tokPath)
	if err != nil {
		return tls.Certificate{}, fp, nil, err
	}
	tok, err := hex.DecodeString(string(bytes.TrimSpace(raw)))
	if err != nil || len(tok) != 32 {
		return tls.Certificate{}, fp, nil, errors.New("token file is damaged; run `deskbridge reset-pairing`")
	}
	return cert, sha256.Sum256(cert.Certificate[0]), tok, nil
}

func createIdentity(dir, certPath, keyPath, tokPath string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "deskbridge"},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     time.Now().AddDate(50, 0, 0), // pinned by fingerprint, so expiry only needs to never arrive
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	tok := make([]byte, 32)
	if _, err := rand.Read(tok); err != nil {
		return err
	}
	return errors.Join(
		writeFileAtomic(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600),
		writeFileAtomic(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600),
		writeFileAtomic(tokPath, []byte(hex.EncodeToString(tok)), 0o600),
	)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }
