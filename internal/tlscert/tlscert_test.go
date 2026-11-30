package tlscert

import (
	"crypto/x509"
	"encoding/pem"
	"testing"
)

func TestEnsureMakesAndReusesCertificates(t *testing.T) {
	dir := t.TempDir()
	first, err := Ensure(dir)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(first.CAPEM)
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !ca.IsCA {
		t.Fatalf("authority: %v", err)
	}
	leaf, err := x509.ParseCertificate(first.Certificate.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := leaf.CheckSignatureFrom(ca); err != nil {
		t.Fatalf("server certificate not signed by the authority: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	for _, name := range []string{"localhost", "127.0.0.1"} {
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: name}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, ip := range LocalIPv4() {
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: ip.String()}); err != nil {
			t.Errorf("network address %s: %v", ip, err)
		}
	}

	// A second start reuses both.
	again, err := Ensure(dir)
	if err != nil {
		t.Fatal(err)
	}
	if string(again.CAPEM) != string(first.CAPEM) || string(again.Certificate.Certificate[0]) != string(first.Certificate.Certificate[0]) {
		t.Error("certificates were remade on a second start")
	}
}
