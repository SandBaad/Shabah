package sub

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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/web/network"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func set(t *testing.T, key, value string) {
	t.Helper()
	check(t, database.GetDB().Where("key = ?", key).Delete(&model.Setting{}).Error)
	check(t, database.GetDB().Create(&model.Setting{Key: key, Value: value}).Error)
}

func TestStopLetsAnswersFinish(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	in, out := make(chan bool), make(chan bool)
	h := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(in)
		<-out
		_, _ = io.WriteString(w, "whole")
	})}
	go h.Serve(l)
	got := make(chan string, 1)
	go func() {
		r, err := http.Get("http://" + l.Addr().String())
		if err != nil {
			got <- err.Error()
			return
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		got <- string(b)
	}()
	<-in
	s := NewServer()
	s.httpServer, s.listener = h, l
	done := make(chan error, 1)
	go func() { done <- s.Stop() }()
	for { // new requests are turned away already
		c, err := net.DialTimeout("tcp", l.Addr().String(), time.Second)
		if err != nil {
			break
		}
		c.Close()
	}
	select {
	case <-done:
		t.Fatal("did not wait")
	default:
	}
	close(out)
	if a := <-got; a != "whole" {
		t.Error("the answer:", a)
	}
	check(t, <-done)
	check(t, network.Drain(nil, nil))
}

// A certificate that was chosen and cannot be read must not lead to plain HTTP
// for everybody, but a proxy on the same server keeps working.
func TestCertificateThatCannotBeRead(t *testing.T) {
	outside := ""
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			outside = n.IP.String()
		}
	}
	if outside == "" {
		t.Skip("no address but the loopback")
	}
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	check(t, database.InitDB(config.GetDBPath()))
	t.Cleanup(func() { _ = database.CloseDB() })
	check(t, database.GetDB().Create(&model.Inbound{Tag: "one", Port: 1, Protocol: "vless", Settings: `{"clients":[]}`}).Error)
	l, err := net.Listen("tcp", ":0")
	check(t, err)
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	set(t, "subEnable", "true")
	set(t, "subPort", port)
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	c := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	reach := func(url string) bool {
		r, err := c.Get(url + ":" + port + "/nothing")
		if err == nil {
			r.Body.Close()
		}
		return err == nil
	}
	try := func(what string, plainOut, plainIn, secure bool) {
		t.Helper()
		s := NewServer()
		check(t, s.Start())
		if a, b, d := reach("http://"+outside), reach("http://127.0.0.1"), reach("https://"+outside); a != plainOut || b != plainIn || d != secure {
			t.Errorf("%s: http outside %v, http inside %v, https %v", what, a, b, d)
		}
		if h := s.httpServer; h.ReadHeaderTimeout == 0 || h.ReadTimeout == 0 || h.WriteTimeout == 0 || h.IdleTimeout == 0 {
			t.Error("a connection could stay open for good")
		}
		check(t, s.Reload())
		check(t, s.Stop())
	}
	try("no certificate chosen", true, true, false)
	set(t, "subCertFile", cert)
	set(t, "subKeyFile", key)
	try("missing", false, true, false)
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	check(t, err)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	check(t, err)
	raw, err := x509.MarshalPKCS8PrivateKey(k)
	check(t, err)
	check(t, os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	check(t, os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw}), 0o600))
	try("there again", true, true, true) // http is sent on to https
	check(t, os.WriteFile(cert, []byte(strings.Repeat("x", 20)), 0o600))
	try("broken", false, true, false)
}
