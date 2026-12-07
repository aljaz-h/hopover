package pair

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
	"time"
)

// newCert makes a throw-away certificate that lives in memory for one pairing. Nobody verifies its
// name; the client pins its public key, whose hash is inside the code.
func newCert() (tls.Certificate, []byte, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "hopover-pairing"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, pinOf(c.RawSubjectPublicKeyInfo), nil
}

func pinOf(spki []byte) []byte { h := sha256.Sum256(spki); return h[:pinLen] }

// Fingerprint is the pin in a form a person can compare: 3F9A 11C2 ...
func Fingerprint(pin []byte) string {
	h := strings.ToUpper(hex.EncodeToString(pin))
	var parts []string
	for len(h) > 0 {
		parts = append(parts, h[:4])
		h = h[4:]
	}
	return strings.Join(parts, " ")
}

var errPin = errors.New("the server on the other end is not the one this code was made for (certificate does not match): nothing was sent")

func pinned(pin []byte) func(raw [][]byte, _ [][]*x509.Certificate) error {
	return func(raw [][]byte, _ [][]*x509.Certificate) error {
		if len(raw) == 0 {
			return errPin
		}
		c, err := x509.ParseCertificate(raw[0])
		if err != nil || !equal(pinOf(c.RawSubjectPublicKeyInfo), pin) {
			return errPin
		}
		return nil
	}
}
