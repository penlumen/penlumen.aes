// Package tlscert gives Exams its own https:// certificate for the school
// network. Browsers only let pages use the camera, microphone and screen
// sharing over https:// (or on localhost), so students on other computers
// need it for monitored exams.
//
// Exams makes a small certificate authority of its own (kept next to its
// settings file) and, from it, a certificate for this computer's names and
// network addresses. Each student computer installs the authority's
// certificate once (see the /certificate page); after that browsers trust
// Exams without a warning.
package tlscert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	caCertFile     = "aes-ca.crt"
	caKeyFile      = "aes-ca.key"
	serverCertFile = "aes-https.crt"
	serverKeyFile  = "aes-https.key"
	// legacyPrefix named the files before Exams was renamed from AMS to AES.
	legacyPrefix = "ams-"
	// Leaf certificates are renewed well before they run out.
	serverLife = 397 * 24 * time.Hour
	renewAfter = 300 * 24 * time.Hour
)

// Files is what Exams serves https:// with.
type Files struct {
	// Certificate is the server certificate, for the https:// listener.
	Certificate tls.Certificate
	// CAPEM is the authority's certificate, which student computers install.
	CAPEM []byte
	// Names are the host names and addresses the certificate covers.
	Names []string
}

// Ensure loads Exams' certificates from dir, making them on first use, and
// remakes the server certificate when this computer's network addresses
// change or it nears its end.
func Ensure(dir string) (Files, error) {
	renameLegacy(dir)
	caCert, caKey, caPEM, err := loadOrMakeCA(dir)
	if err != nil {
		return Files{}, fmt.Errorf("certificate authority: %w", err)
	}
	names, ips := localNames()
	cert, err := loadServer(dir, names, ips, caCert)
	if err != nil {
		if cert, err = makeServer(dir, names, ips, caCert, caKey); err != nil {
			return Files{}, fmt.Errorf("https certificate: %w", err)
		}
	}
	all := append([]string{}, names...)
	for _, ip := range ips {
		all = append(all, ip.String())
	}
	return Files{Certificate: cert, CAPEM: caPEM, Names: all}, nil
}

// renameLegacy gives certificates made before the rename (ams-ca.crt, …)
// their new names, so student computers that already trust the school's
// authority keep trusting it. A file that already has its new name is left.
func renameLegacy(dir string) {
	for _, name := range []string{caCertFile, caKeyFile, serverCertFile, serverKeyFile} {
		newPath := filepath.Join(dir, name)
		oldPath := filepath.Join(dir, legacyPrefix+name[len("aes-"):])
		if _, err := os.Stat(newPath); err == nil {
			continue
		}
		if _, err := os.Stat(oldPath); err == nil {
			_ = os.Rename(oldPath, newPath)
		}
	}
}

// LocalIPv4 are this computer's network addresses (not loopback), for the
// address students open.
func LocalIPv4() []net.IP {
	var out []net.IP
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if ip := n.IP.To4(); ip != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				out = append(out, ip)
			}
		}
	}
	return out
}

func localNames() ([]string, []net.IP) {
	names := []string{"localhost"}
	if h, err := os.Hostname(); err == nil && h != "" {
		names = append(names, h)
	}
	ips := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	ips = append(ips, LocalIPv4()...)
	return names, ips
}

func loadOrMakeCA(dir string) (*x509.Certificate, *ecdsa.PrivateKey, []byte, error) {
	certPEM, errC := os.ReadFile(filepath.Join(dir, caCertFile))
	keyPEM, errK := os.ReadFile(filepath.Join(dir, caKeyFile))
	if errC == nil && errK == nil {
		cert, key, err := parsePair(certPEM, keyPEM)
		if err == nil && time.Now().Before(cert.NotAfter) {
			return cert, key, certPEM, nil
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	host, _ := os.Hostname()
	tmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: "Exams (Penlumen AES) on " + host, Organization: []string{"Penlumen Exams"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, nil, err
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := writePair(dir, caCertFile, caKeyFile, certPEM, key); err != nil {
		return nil, nil, nil, err
	}
	cert, _ := x509.ParseCertificate(der)
	// A new authority: the old server certificate was signed by another.
	_ = os.Remove(filepath.Join(dir, serverCertFile))
	return cert, key, certPEM, nil
}

// loadServer reads the server certificate if it's still good: signed by the
// authority, not near its end, and covering every current name and address.
func loadServer(dir string, names []string, ips []net.IP, ca *x509.Certificate) (tls.Certificate, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, serverCertFile))
	if err != nil {
		return tls.Certificate{}, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, serverKeyFile))
	if err != nil {
		return tls.Certificate{}, err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return pair, err
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return pair, err
	}
	if leaf.CheckSignatureFrom(ca) != nil || time.Since(leaf.NotBefore) > renewAfter || time.Now().After(leaf.NotAfter) {
		return pair, errors.New("renew")
	}
	for _, n := range names {
		if !slices.Contains(leaf.DNSNames, n) {
			return pair, errors.New("new name")
		}
	}
	for _, ip := range ips {
		if !slices.ContainsFunc(leaf.IPAddresses, ip.Equal) {
			return pair, errors.New("new address")
		}
	}
	pair.Certificate = append(pair.Certificate, ca.Raw)
	return pair, nil
}

func makeServer(dir string, names []string, ips []net.IP, ca *x509.Certificate, caKey *ecdsa.PrivateKey) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: "Exams (Penlumen AES)"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(serverLife),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     names,
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := writePair(dir, serverCertFile, serverKeyFile, certPEM, key); err != nil {
		return tls.Certificate{}, err
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	pair, err := tls.X509KeyPair(certPEM, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	if err != nil {
		return pair, err
	}
	pair.Certificate = append(pair.Certificate, ca.Raw)
	return pair, nil
}

func parsePair(certPEM, keyPEM []byte) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cb, _ := pem.Decode(certPEM)
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || kb == nil {
		return nil, nil, errors.New("unreadable")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	return cert, key, err
}

func writePair(dir, certName, keyName string, certPEM []byte, key *ecdsa.PrivateKey) error {
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, keyName), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, certName), certPEM, 0o644)
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	return n
}
