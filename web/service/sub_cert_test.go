package service

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alireza0/x-ui/web/network"
)

// Runs against a test authority: SHABAH_ACME is its directory, SHABAH_ACME_PORT
// is where it looks for the answer.
func TestSubscriptionCertificateIsRenewed(t *testing.T) {
	url := os.Getenv("SHABAH_ACME")
	if url == "" {
		t.Skip("needs a test authority")
	}
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	cs := newClusterForTest(t)
	oldURL, oldPort, oldClient := acmeURL, acmePort, acmeClient
	defer func() { acmeURL, acmePort, acmeClient = oldURL, oldPort, oldClient }()
	acmeURL, acmePort = url, 5002
	acmeClient = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	must(t, os.MkdirAll(mirrorFiles(), 0o700))
	c, k := filepath.Join(mirrorFiles(), "a.pem"), filepath.Join(mirrorFiles(), "b.pem")
	selfSigned(t, c, k, "sub.example.com", time.Now().Add(10*24*time.Hour))
	must(t, cs.settingService.saveSetting("subCertFile", c))
	must(t, cs.settingService.saveSetting("subKeyFile", k))
	RenewSubCert()
	pair, err := tls.LoadX509KeyPair(c, k)
	must(t, err)
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	must(t, err)
	if leaf.Issuer.String() == leaf.Subject.String() || leaf.DNSNames[0] != "sub.example.com" || len(pair.Certificate) < 2 {
		t.Fatal("not renewed:", leaf.NotAfter, leaf.DNSNames)
	}
	if _, err := network.ChosenTLS(c, k, "sub.example.com"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(c)
	RenewSubCert()
	if after, _ := os.ReadFile(c); string(after) != string(before) {
		t.Error("renewed again at once")
	}
}

func selfSigned(t *testing.T, certFile, keyFile, name string, end time.Time) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{name}, NotBefore: end.Add(-90 * 24 * time.Hour), NotAfter: end}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	must(t, err)
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	must(t, err)
	must(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	must(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0o600))
}
