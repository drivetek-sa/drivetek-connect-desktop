package blockpage

// Drivetek: readCA uses only a CA shaped like the one generateCA makes.

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// ourTemplate is generateCA's template for key.
func ourTemplate(t *testing.T, key *ecdsa.PrivateKey) *x509.Certificate {
	t.Helper()
	serial, err := randomSerial()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	return &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: caCommonName + " (host)", Organization: []string{caOrganization}},
		NotBefore:             now.Add(-backdate),
		NotAfter:              now.Add(caValidity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		SubjectKeyId:          keyID(&key.PublicKey),
	}
}

func writeTestCA(t *testing.T, dir string, tmpl *x509.Certificate, key *ecdsa.PrivateKey) {
	t.Helper()
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, caCertFile), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, caKeyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGeneratedCAPassesTemplateCheck(t *testing.T) {
	cert, _, err := generateCA()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkCATemplate(cert, time.Now()); err != nil {
		t.Fatalf("generateCA's certificate fails the check: %v", err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	dir := t.TempDir()
	writeTestCA(t, dir, ourTemplate(t, key), key)
	if _, _, err := readCA(dir); err != nil {
		t.Fatalf("a CA made from generateCA's template is refused: %v", err)
	}
}

// A CA someone else made, even with olm's subject, is replaced instead of
// used (and so never added to the trusted roots).
func TestForeignCAIsReplaced(t *testing.T) {
	cases := map[string]func(*x509.Certificate){
		// The finding: no EKU restriction, or code signing.
		"no extended key usage": func(c *x509.Certificate) { c.ExtKeyUsage = nil },
		"code signing":          func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning} },
		"server and code signing": func(c *x509.Certificate) {
			c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageCodeSigning}
		},
		"allows intermediates": func(c *x509.Certificate) { c.MaxPathLen, c.MaxPathLenZero = -1, false },
		"path length 1":        func(c *x509.Certificate) { c.MaxPathLen, c.MaxPathLenZero = 1, false },
		"digital signature":    func(c *x509.Certificate) { c.KeyUsage |= x509.KeyUsageDigitalSignature },
		"other subject": func(c *x509.Certificate) {
			c.Subject = pkix.Name{CommonName: "Evil Root", Organization: []string{"Pangolin"}}
		},
		"extra subject field": func(c *x509.Certificate) { c.Subject.Country = []string{"US"} },
		"wrong key ID":        func(c *x509.Certificate) { c.SubjectKeyId = []byte{1, 2, 3} },
		"name in SAN":         func(c *x509.Certificate) { c.DNSNames = []string{"example.com"} },
		"longer validity":     func(c *x509.Certificate) { c.NotAfter = c.NotAfter.Add(365 * 24 * time.Hour) },
		"starts later": func(c *x509.Certificate) {
			c.NotBefore, c.NotAfter = c.NotBefore.Add(48*time.Hour), c.NotAfter.Add(48*time.Hour)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			tmpl := ourTemplate(t, key)
			mutate(tmpl)
			dir := t.TempDir()
			writeTestCA(t, dir, tmpl, key)

			if _, _, err := readCA(dir); err == nil {
				t.Fatal("readCA accepted the foreign CA")
			}
			ca, err := LoadOrCreateCA(dir)
			if err != nil {
				t.Fatal(err)
			}
			if ca.Certificate().PublicKey.(*ecdsa.PublicKey).Equal(&key.PublicKey) {
				t.Fatal("LoadOrCreateCA kept the foreign CA")
			}
			if err := checkCATemplate(ca.Certificate(), time.Now()); err != nil {
				t.Fatalf("replacement fails the check: %v", err)
			}
		})
	}
}

// A CA signed by another key, with olm's subject and template, is refused.
func TestCANotSelfSignedIsReplaced(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := ourTemplate(t, key)
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, other)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkCATemplate(cert, time.Now()); err == nil {
		t.Fatal("a CA signed by another key passed")
	}
}

// swiftDER mirrors the DER helpers in the macOS app's BlockPageCA.swift
// (drivetek-connect-apple), so the test builds its CA byte for byte.
type swiftDER struct{}

func (swiftDER) tlv(tag byte, content []byte) []byte {
	n := len(content)
	out := []byte{tag}
	if n < 0x80 {
		out = append(out, byte(n))
	} else {
		var l []byte
		for v := n; v > 0; v >>= 8 {
			l = append([]byte{byte(v)}, l...)
		}
		out = append(out, 0x80|byte(len(l)))
		out = append(out, l...)
	}
	return append(out, content...)
}

func (d swiftDER) seq(parts ...[]byte) []byte       { return d.tlv(0x30, bytes.Join(parts, nil)) }
func (d swiftDER) set(parts ...[]byte) []byte       { return d.tlv(0x31, bytes.Join(parts, nil)) }
func (d swiftDER) explicit(n byte, c []byte) []byte { return d.tlv(0xA0|n, c) }
func (d swiftDER) boolean(v bool) []byte {
	if v {
		return d.tlv(0x01, []byte{0xff})
	}
	return d.tlv(0x01, []byte{0})
}
func (d swiftDER) integer(b []byte) []byte {
	b = bytes.TrimLeft(b, "\x00")
	if len(b) == 0 || b[0]&0x80 != 0 {
		b = append([]byte{0}, b...)
	}
	return d.tlv(0x02, b)
}
func (d swiftDER) bitString(b []byte, unused byte) []byte {
	return d.tlv(0x03, append([]byte{unused}, b...))
}
func (d swiftDER) octets(b []byte) []byte { return d.tlv(0x04, b) }
func (d swiftDER) utf8(s string) []byte   { return d.tlv(0x0C, []byte(s)) }
func (d swiftDER) oid(o asn1.ObjectIdentifier) []byte {
	b, err := asn1.Marshal(o)
	if err != nil {
		panic(err)
	}
	return b
}
func (d swiftDER) time(t time.Time) []byte {
	t = t.UTC()
	if t.Year() < 2050 {
		return d.tlv(0x17, []byte(t.Format("060102150405Z")))
	}
	return d.tlv(0x18, []byte(t.Format("20060102150405Z")))
}
func (d swiftDER) ext(o asn1.ObjectIdentifier, critical bool, v []byte) []byte {
	if critical {
		return d.seq(d.oid(o), d.boolean(true), d.octets(v))
	}
	return d.seq(d.oid(o), d.octets(v))
}

// swiftCA builds a CA the way BlockPageCA.generate does: subject
// organization then common name as UTF8String, the same bytes as issuer,
// and a subject key ID that is the SHA-1 of the raw public key point.
// extraSubject, when set, is appended to the subject (and issuer).
func swiftCA(t *testing.T, key *ecdsa.PrivateKey, extraSubject []byte) []byte {
	t.Helper()
	var d swiftDER
	parts := [][]byte{
		d.set(d.seq(d.oid(asn1.ObjectIdentifier{2, 5, 4, 10}), d.utf8(caOrganization))),
		d.set(d.seq(d.oid(asn1.ObjectIdentifier{2, 5, 4, 3}), d.utf8(caCommonName+" (Owner's Mac)"))),
	}
	if extraSubject != nil {
		parts = append(parts, extraSubject)
	}
	subject := d.seq(parts...)

	serial := make([]byte, 16)
	if _, err := rand.Read(serial); err != nil {
		t.Fatal(err)
	}
	serial[0] = serial[0]&0x7f | 0x01

	ecdhKey, err := key.PublicKey.ECDH()
	if err != nil {
		t.Fatal(err)
	}
	keyID := sha1.Sum(ecdhKey.Bytes())
	exts := d.seq(
		d.ext(asn1.ObjectIdentifier{2, 5, 29, 19}, true, d.seq(d.boolean(true), d.integer([]byte{0}))),
		d.ext(asn1.ObjectIdentifier{2, 5, 29, 15}, true, d.bitString([]byte{0x06}, 1)),
		d.ext(asn1.ObjectIdentifier{2, 5, 29, 37}, false, d.seq(d.oid(asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 1}))),
		d.ext(asn1.ObjectIdentifier{2, 5, 29, 14}, false, d.octets(keyID[:])),
	)
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	sigAlg := d.seq(d.oid(asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 2}))
	now := time.Now()
	tbs := d.seq(
		d.explicit(0, d.integer([]byte{2})),
		d.integer(serial),
		sigAlg,
		subject,
		d.seq(d.time(now.Add(-backdate)), d.time(now.Add(caValidity))),
		subject,
		spki,
		d.explicit(3, exts),
	)
	digest := sha256.Sum256(tbs)
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return d.seq(tbs, sigAlg, d.bitString(sig, 0))
}

func writeRawCA(t *testing.T, dir string, der []byte, key *ecdsa.PrivateKey) {
	t.Helper()
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, caCertFile), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, caKeyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Drivetek: the CA the macOS app installs for olm is used, not replaced
// (which would leave the app's trusted CA unused and prompt again).
func TestMacAppCAPassesTemplateCheck(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der := swiftCA(t, key, nil)
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(cert.SubjectKeyId, keyID(&key.PublicKey)) {
		t.Fatal("test CA uses generateCA's key ID; it should use the macOS app's")
	}
	if err := checkCATemplate(cert, time.Now()); err != nil {
		t.Fatalf("the macOS app's CA fails the check: %v", err)
	}
	dir := t.TempDir()
	writeRawCA(t, dir, der, key)
	ca, err := LoadOrCreateCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !ca.Certificate().PublicKey.(*ecdsa.PublicKey).Equal(&key.PublicKey) {
		t.Fatal("LoadOrCreateCA replaced the macOS app's CA")
	}
}

// The looser name comparison still refuses a subject with anything but the
// two names, and an issuer that differs from the subject.
func TestMacAppCANameChecks(t *testing.T) {
	var d swiftDER
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	extra := d.set(d.seq(d.oid(asn1.ObjectIdentifier{2, 5, 4, 6}), d.utf8("US")))
	cert, err := x509.ParseCertificate(swiftCA(t, key, extra))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkCATemplate(cert, time.Now()); err == nil {
		t.Error("a subject with a country passed")
	}
	dup := d.set(d.seq(d.oid(asn1.ObjectIdentifier{2, 5, 4, 10}), d.utf8(caOrganization)))
	if cert, err = x509.ParseCertificate(swiftCA(t, key, dup)); err != nil {
		t.Fatal(err)
	}
	if err := checkCATemplate(cert, time.Now()); err == nil {
		t.Error("a subject with two organizations passed")
	}

	tmpl := ourTemplate(t, key)
	issuer := pkix.Name{CommonName: caCommonName + " (other)", Organization: []string{caOrganization}}
	parent := *tmpl
	parent.Subject = issuer
	der, err := x509.CreateCertificate(rand.Reader, tmpl, &parent, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if cert, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	if err := checkCATemplate(cert, time.Now()); err == nil {
		t.Error("a CA whose issuer is not its subject passed")
	}
}
