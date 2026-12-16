package main

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
)

// pinnedTLS trusts exactly one server certificate, identified by its SHA-256.
func pinnedTLS(fp [32]byte) *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true, // replaced by the exact-certificate pin below
		MinVersion:         tls.VersionTLS13,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 || sha256.Sum256(raw[0]) != fp {
				return errors.New("server certificate does not match the pinned one")
			}
			return nil
		},
	}
}
