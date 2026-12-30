package network

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeCert(t *testing.T, dir string, serial int64) (string, string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "x"}, DNSNames: []string{"sub.example.com"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(k)
	c, f := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	for p, b := range map[string]*pem.Block{c: {Type: "CERTIFICATE", Bytes: der}, f: {Type: "PRIVATE KEY", Bytes: kb}} {
		if err := os.WriteFile(p, pem.EncodeToMemory(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return c, f
}

// A certificate that was renewed on the disk is used without a restart, and
// half a renewal changes nothing.
func TestRenewedCertificateIsUsed(t *testing.T) {
	old := certLookEvery
	defer func() { certLookEvery = old }()
	certLookEvery = 0
	for _, domain := range []string{"", "sub.example.com"} {
		dir := t.TempDir()
		c, k := writeCert(t, dir, 1)
		conf, err := ChosenTLS(c, k, domain)
		if err != nil {
			t.Fatal(err)
		}
		serial := func() int64 {
			got, err := conf.GetCertificate(&tls.ClientHelloInfo{ServerName: "sub.example.com"})
			if err != nil {
				t.Fatal(err)
			}
			leaf, _ := x509.ParseCertificate(got.Certificate[0])
			return leaf.SerialNumber.Int64()
		}
		if serial() != 1 {
			t.Fatal("not the first")
		}
		time.Sleep(10 * time.Millisecond)
		if err := os.WriteFile(k, []byte("half"), 0o600); err != nil {
			t.Fatal(err)
		}
		if serial() != 1 {
			t.Fatal("half a renewal was taken")
		}
		writeCert(t, dir, 2)
		if serial() != 2 {
			t.Error("the renewed one is not used")
		}
		if domain != "" {
			if _, err := conf.GetCertificate(&tls.ClientHelloInfo{ServerName: "other.example.com"}); err == nil {
				t.Error("another name was let in")
			}
		}
	}
}
