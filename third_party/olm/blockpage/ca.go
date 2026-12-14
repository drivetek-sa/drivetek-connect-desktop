// Package blockpage shows users a page saying a site is blocked when they open
// a domain that their organization blocks. olm answers DNS for such a domain
// with its own utility address and serves HTTP and HTTPS there, redirecting the
// browser to the block page on the Pangolin server.
//
// HTTPS needs a certificate the browser trusts for the blocked name, so each
// device gets its own certificate authority. Its private key is created on the
// device and never leaves it; the certificate is added to the operating
// system's trust store. Where that is not possible, olm does not redirect and
// blocked lookups fail instead.
package blockpage

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fosrl/newt/logger"
)

const (
	// caCommonName starts the subject of every CA olm creates. Trust store
	// cleanup matches on it to find CAs left behind by earlier installs.
	caCommonName   = "Pangolin Block Page CA"
	caOrganization = "Pangolin"

	// Long enough that nobody has to replace it in practice. Leaves are what
	// browsers limit, and those last a week.
	caValidity = 20 * 365 * 24 * time.Hour
	// A CA closer than this to expiring is replaced.
	caRenewBefore = 30 * 24 * time.Hour

	leafValidity = 7 * 24 * time.Hour
	// A cached leaf closer than this to expiring is minted again.
	leafRenewBefore = 24 * time.Hour
	// Clock skew allowance on certificate start times.
	backdate = time.Hour

	maxCachedLeaves = 1024

	caCertFile = "ca.pem"
	caKeyFile  = "ca-key.pem"
)

// CA is this device's block page certificate authority. It mints short-lived
// certificates for blocked domains on demand.
type CA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	// leafKey is shared by every leaf. It lives only in memory.
	leafKey *ecdsa.PrivateKey

	mu     sync.Mutex
	leaves map[string]*tls.Certificate
}

// Certificate returns the CA certificate.
func (c *CA) Certificate() *x509.Certificate {
	return c.cert
}

// CertPEM returns the CA certificate in PEM form.
func (c *CA) CertPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.cert.Raw})
}

// LoadOrCreateCA loads the CA kept in dir, creating it when there is none. It
// does not touch the system trust store; Manager.Prepare does that.
func LoadOrCreateCA(dir string) (*CA, error) {
	ca, _, err := loadOrCreateCA(dir)
	return ca, err
}

// loadOrCreateCA reads the CA from dir, or creates and saves a new one when
// there is none or it is about to expire. replaced is the previous CA when one
// was replaced, so the caller can take it out of the trust store.
func loadOrCreateCA(dir string) (ca *CA, replaced *x509.Certificate, err error) {
	// Drivetek: check the folder before trusting anything in it.
	if err := prepareCADir(dir); err != nil {
		return nil, nil, err
	}
	cert, key, err := readCA(dir)
	switch {
	case err == nil && time.Until(cert.NotAfter) > caRenewBefore:
		return newCA(cert, key)
	case err == nil:
		replaced = cert
	case errors.Is(err, errUntrustedCADir):
		// Drivetek: changed since prepareCADir; use nothing from it.
		return nil, nil, err
	case !errors.Is(err, os.ErrNotExist):
		// Unreadable or corrupt: start over rather than stay broken. Installing
		// the new CA also clears out trust store entries of earlier ones.
		logger.Warn("Block page CA in %s is unusable, creating a new one: %v", dir, err)
	}

	cert, key, err = generateCA()
	if err != nil {
		return nil, nil, err
	}
	if err := writeCA(dir, cert, key); err != nil {
		return nil, nil, err
	}
	ca, _, err = newCA(cert, key)
	return ca, replaced, err
}

func newCA(cert *x509.Certificate, key *ecdsa.PrivateKey) (*CA, *x509.Certificate, error) {
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate leaf key: %w", err)
	}
	return &CA{
		cert:    cert,
		key:     key,
		leafKey: leafKey,
		leaves:  make(map[string]*tls.Certificate),
	}, nil, nil
}

func generateCA() (*x509.Certificate, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate CA key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}

	name := caCommonName
	if host, err := os.Hostname(); err == nil && host != "" {
		name = fmt.Sprintf("%s (%s)", caCommonName, host)
	}

	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   name,
			Organization: []string{caOrganization},
		},
		NotBefore:             now.Add(-backdate),
		NotAfter:              now.Add(caValidity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		// Leaves only: no intermediate can be chained under this CA.
		MaxPathLen:     0,
		MaxPathLenZero: true,
		KeyUsage:       x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		// Restricts everything it signs to TLS server certificates.
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		SubjectKeyId: keyID(&key.PublicKey),
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, fmt.Errorf("create CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}
	return cert, key, nil
}

// Leaf returns a certificate for host signed by the CA, minting one if there
// is no cached one that is still good.
func (c *CA) Leaf(host string) (*tls.Certificate, error) {
	host = normalizeHost(host)
	if host == "" {
		return nil, errors.New("no host name")
	}

	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()

	if leaf, ok := c.leaves[host]; ok && leaf.Leaf != nil && leaf.Leaf.NotAfter.Sub(now) > leafRenewBefore {
		return leaf, nil
	}

	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	notAfter := now.Add(leafValidity)
	if notAfter.After(c.cert.NotAfter) {
		notAfter = c.cert.NotAfter
	}
	template := &x509.Certificate{
		SerialNumber:   serial,
		Subject:        pkix.Name{CommonName: host},
		DNSNames:       []string{host},
		NotBefore:      now.Add(-backdate),
		NotAfter:       notAfter,
		KeyUsage:       x509.KeyUsageDigitalSignature,
		ExtKeyUsage:    []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		AuthorityKeyId: c.cert.SubjectKeyId,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, c.cert, &c.leafKey.PublicKey, c.key)
	if err != nil {
		return nil, fmt.Errorf("create certificate for %s: %w", host, err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}

	leaf := &tls.Certificate{
		Certificate: [][]byte{der, c.cert.Raw},
		PrivateKey:  c.leafKey,
		Leaf:        parsed,
	}
	if len(c.leaves) >= maxCachedLeaves {
		clear(c.leaves)
	}
	c.leaves[host] = leaf
	return leaf, nil
}

// readCA loads the CA certificate and key from dir. The error wraps
// os.ErrNotExist when there is no CA yet, and errUntrustedCADir when dir or
// its parent is not trusted.
func readCA(dir string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	// Drivetek: check the folder again right before trusting what's in it.
	if err := checkCADir(dir); err != nil {
		return nil, nil, err
	}
	certPEM, err := os.ReadFile(filepath.Join(dir, caCertFile))
	if err != nil {
		return nil, nil, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, caKeyFile))
	if err != nil {
		return nil, nil, err
	}

	certBlock, _ := pem.Decode(certPEM)
	if certBlock == nil || certBlock.Type != "CERTIFICATE" {
		return nil, nil, errors.New("CA certificate file is not a PEM certificate")
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse CA certificate: %w", err)
	}

	keyBlock, _ := pem.Decode(keyPEM)
	if keyBlock == nil {
		return nil, nil, errors.New("CA key file is not PEM")
	}
	parsedKey, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse CA key: %w", err)
	}
	key, ok := parsedKey.(*ecdsa.PrivateKey)
	if !ok || !key.PublicKey.Equal(cert.PublicKey) {
		return nil, nil, errors.New("CA key does not match its certificate")
	}
	// Drivetek: olm adds this certificate to the machine's trusted roots, so
	// only use one shaped exactly like generateCA makes it. A CA planted in
	// the folder (or left by something else) could otherwise be trusted
	// for code signing, client auth or intermediates.
	if err := checkCATemplate(cert, time.Now()); err != nil {
		return nil, nil, fmt.Errorf("CA certificate is not one olm made: %w", err)
	}
	return cert, key, nil
}

// caExtensions are the only extensions generateCA's certificate carries:
// key usage, basic constraints, extended key usage, subject key ID and
// authority key ID.
var caExtensions = map[string]bool{
	"2.5.29.15": true,
	"2.5.29.19": true,
	"2.5.29.37": true,
	"2.5.29.14": true,
	"2.5.29.35": true,
}

// checkCATemplate reports how cert differs from the CA generateCA makes
// (Drivetek): a self-signed P-256 ECDSA CA with olm's subject, no
// intermediates, key usage cert and CRL sign only, extended key usage
// server auth only, nothing else, and a validity of caValidity that has
// started by now. The CA the macOS app makes passes too: it encodes the
// same names differently and derives its subject key ID another way.
func checkCATemplate(cert *x509.Certificate, now time.Time) error {
	switch {
	case !isOurCA(cert):
		return errors.New("not a block page CA subject")
	case !cert.BasicConstraintsValid || !cert.MaxPathLenZero || cert.MaxPathLen != 0:
		return errors.New("allows intermediates")
	case cert.KeyUsage != x509.KeyUsageCertSign|x509.KeyUsageCRLSign:
		return fmt.Errorf("key usage %#x", cert.KeyUsage)
	case len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth || len(cert.UnknownExtKeyUsage) != 0:
		return errors.New("extended key usage is not server auth only")
	case cert.SignatureAlgorithm != x509.ECDSAWithSHA256 || cert.PublicKeyAlgorithm != x509.ECDSA:
		return errors.New("not an ECDSA certificate")
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return errors.New("key is not P-256")
	}
	// The macOS app's CA (BlockPageCA.swift in drivetek-connect-apple)
	// takes the ID from the raw public key point, RFC 5280's method 1
	// as written; generateCA hashes the whole SubjectPublicKeyInfo. Either
	// names this key.
	if !bytes.Equal(cert.SubjectKeyId, keyID(pub)) && !bytes.Equal(cert.SubjectKeyId, pointKeyID(pub)) {
		return errors.New("subject key ID does not match the key")
	}
	cn := cert.Subject.CommonName
	if cn != caCommonName && !(strings.HasPrefix(cn, caCommonName+" (") && strings.HasSuffix(cn, ")")) {
		return errors.New("unexpected common name")
	}
	// Compared as parsed attributes, not DER: the macOS app encodes the
	// names as UTF8String where Go uses PrintableString, and in another
	// order.
	if !onlyCAName(cert.Subject.Names, cn) {
		return errors.New("subject has other attributes")
	}
	if !sameNames(cert.Issuer.Names, cert.Subject.Names) {
		return errors.New("not self-issued")
	}
	if err := cert.CheckSignatureFrom(cert); err != nil {
		return fmt.Errorf("not self-signed: %w", err)
	}
	for _, ext := range cert.Extensions {
		if !caExtensions[ext.Id.String()] {
			return fmt.Errorf("unexpected extension %s", ext.Id)
		}
	}
	// generateCA sets NotBefore backdate before now and NotAfter caValidity
	// after; allow a minute for the time between the two.
	if d := cert.NotAfter.Sub(cert.NotBefore) - (caValidity + backdate); d < -time.Minute || d > time.Minute {
		return fmt.Errorf("validity of %v", cert.NotAfter.Sub(cert.NotBefore))
	}
	if cert.NotBefore.After(now.Add(backdate)) {
		return errors.New("not valid yet")
	}
	return nil
}

var (
	oidCommonName   = asn1.ObjectIdentifier{2, 5, 4, 3}
	oidOrganization = asn1.ObjectIdentifier{2, 5, 4, 10}
)

// onlyCAName reports whether names (a parsed subject) is exactly common
// name cn and organization caOrganization, once each, in any order and any
// string encoding (Drivetek, see checkCATemplate).
func onlyCAName(names []pkix.AttributeTypeAndValue, cn string) bool {
	if len(names) != 2 {
		return false
	}
	var sawCN, sawOrg bool
	for _, n := range names {
		v, ok := n.Value.(string)
		switch {
		case !ok:
			return false
		case n.Type.Equal(oidCommonName) && v == cn && !sawCN:
			sawCN = true
		case n.Type.Equal(oidOrganization) && v == caOrganization && !sawOrg:
			sawOrg = true
		default:
			return false
		}
	}
	return sawCN && sawOrg
}

// sameNames reports whether two parsed names hold the same attribute types
// and values in the same order (Drivetek).
func sameNames(a, b []pkix.AttributeTypeAndValue) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		av, aok := a[i].Value.(string)
		bv, bok := b[i].Value.(string)
		if !aok || !bok || !a[i].Type.Equal(b[i].Type) || av != bv {
			return false
		}
	}
	return true
}

// pointKeyID is the SHA-1 of the uncompressed public key point, the
// subject key ID the macOS app gives its CA (Drivetek).
func pointKeyID(pub *ecdsa.PublicKey) []byte {
	k, err := pub.ECDH()
	if err != nil {
		return nil
	}
	sum := sha1.Sum(k.Bytes())
	return sum[:]
}

func writeCA(dir string, cert *x509.Certificate, key *ecdsa.PrivateKey) error {
	// Drivetek: prepareCADir created and restricted dir; upstream did that
	// here. Check it is still trusted right before the key goes in it.
	if err := checkCADir(dir); err != nil {
		return err
	}

	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(dir, caKeyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, caCertFile), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0o644)
}

// writeFileAtomic replaces path with data through a temporary file in the
// same folder.
//
// Drivetek: upstream wrote to the fixed name path+".tmp" with os.WriteFile,
// which follows a symlink someone planted under that name, so root (or
// SYSTEM) truncated and overwrote the file it pointed to. os.CreateTemp
// creates a new, randomly named file with O_CREATE|O_EXCL, which fails
// rather than follow a symlink. Callers that write into folders other users
// might control check those folders first (checkPolicyDir on Linux).
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	err = f.Chmod(mode)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// removeCAFiles deletes the CA certificate and key from dir.
//
// Drivetek: it runs with root or SYSTEM rights (the uninstall cleanup), so
// it refuses a dir or parent that is not trusted, which someone else could
// have pointed at files that aren't olm's. A missing folder has nothing to
// delete.
func removeCAFiles(dir string) error {
	for _, p := range []string{filepath.Dir(dir), dir} {
		if _, exists, _ := pathTrusted(p); !exists {
			return nil
		}
	}
	if err := checkCADir(dir); err != nil {
		return fmt.Errorf("not deleting the block page CA: %w", err)
	}
	var errs []error
	for _, name := range []string{caKeyFile, caCertFile} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// isOurCA reports whether cert is a block page CA created by olm, on this or
// an earlier install.
func isOurCA(cert *x509.Certificate) bool {
	return cert.IsCA &&
		strings.HasPrefix(cert.Subject.CommonName, caCommonName) &&
		len(cert.Subject.Organization) == 1 &&
		cert.Subject.Organization[0] == caOrganization
}

func randomSerial() (*big.Int, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, fmt.Errorf("generate serial: %w", err)
	}
	return serial, nil
}

func keyID(pub *ecdsa.PublicKey) []byte {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil
	}
	sum := sha1.Sum(der)
	return sum[:]
}

// normalizeHost lowercases a host name and drops a port and trailing dot.
func normalizeHost(host string) string {
	host = strings.TrimSpace(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.TrimSuffix(strings.ToLower(host), ".")
}
