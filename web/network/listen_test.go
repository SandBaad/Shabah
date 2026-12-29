package network

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChosenCertificate(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "c"), filepath.Join(dir, "k")
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	for f, b := range map[string]*pem.Block{cert: {Type: "CERTIFICATE", Bytes: der}, key: {Type: "PRIVATE KEY", Bytes: raw}} {
		if err := os.WriteFile(f, pem.EncodeToMemory(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, cert, key string
		tls, fails      bool
	}{
		{"none: HTTP on purpose", "", "", false, false},
		{"good", cert, key, true, false},
		{"certificate gone", cert + "-gone", key, false, true},
		{"key gone", cert, key + "-gone", false, true},
		{"only one of the two", cert, "", false, true},
		{"mixed up", key, cert, false, true},
	} {
		conf, err := ChosenTLS(c.cert, c.key, "")
		if (conf != nil) != c.tls || (err != nil) != c.fails {
			t.Errorf("%s: %v %v", c.name, conf != nil, err)
		}
		if c.fails {
			continue
		}
		l, err := Listen(Inside, 0, conf)
		if err != nil {
			t.Fatal(err)
		}
		go http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (r.TLS != nil) == c.tls {
				_, _ = io.WriteString(w, "yes")
			}
		}))
		scheme := map[bool]string{true: "https://", false: "http://"}[c.tls]
		cl := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
		r, err := cl.Get(scheme + l.Addr().String())
		if err != nil {
			t.Fatal(c.name, err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if c.tls { // plain HTTP is sent to the same address with HTTPS
			raw, err := net.Dial("tcp", l.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.WriteString(raw, "GET /x?y=1 HTTP/1.1\r\nHost: panel.test:99\r\n\r\n")
			got, _ := io.ReadAll(raw)
			raw.Close()
			if a := string(got); !strings.HasPrefix(a, "HTTP/1.1 307 ") || !strings.Contains(a, "Location: https://panel.test:99/x?y=1\r\n") {
				t.Errorf("sent on: %q", a)
			}
		}
		l.Close()
		if string(b) != "yes" {
			t.Errorf("%s: %q", c.name, b)
		}
	}
	if !net.ParseIP(Inside).IsLoopback() {
		t.Error("not inside")
	}
}
