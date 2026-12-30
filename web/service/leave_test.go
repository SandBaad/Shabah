package service

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// joinedNode writes the files of a server that joined the main panel at addr,
// with a control link up, and returns the interfaces that exist.
func joinedNode(t *testing.T, addr string, key ed25519.PrivateKey, certDER []byte) map[string]bool {
	t.Helper()
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	links := map[string]bool{}
	calls := []string{}
	old := ctlLinks
	ctlLinks = &tunnelManager{owned: map[string]TunnelSpec{}, status: map[int]*TunnelStatus{}, run: fakeIP(links, "", &calls), file: "ctllinks.json"}
	oldRetry, oldTry := byeRetry, byeTryLimit
	byeRetry, byeTryLimit = 50*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { stopGoodbye(); ctlLinks, byeRetry, byeTryLimit = old, oldRetry, oldTry })

	cert, _ := x509.ParseCertificate(certDER)
	pin := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	id, _ := json.Marshal(NodeIdentity{Cluster: "c", Name: "shelter", Role: "entry", Addr: addr, Pin: base64.RawURLEncoding.EncodeToString(pin[:]), NodeID: 1})
	kb, _ := x509.MarshalPKCS8PrivateKey(key)
	cp := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	for name, b := range map[string][]byte{"identity.json": id, "cert.pem": cp, "ca.pem": cp, "key.pem": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})} {
		if err := writeSecret(name, b); err != nil {
			t.Fatal(err)
		}
	}
	spec := TunnelSpec{Pair: 7, Name: "shbc7", Key: 9, MTU: 1400, Local: "203.0.113.1", Remote: "203.0.113.2", Addr: "10.9.0.1", Peer: "10.9.0.2"}
	applyNodeCtl(&spec)
	if LoadNodeIdentity() == nil || !links["shbc7"] {
		t.Fatal("test setup: not joined")
	}
	return links
}

func controllerCert(t *testing.T) (ed25519.PrivateKey, []byte) {
	t.Helper()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: controllerName}, DNSNames: []string{controllerName},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return key, der
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("timed out: ", what)
}

// A main panel whose packets are lost must not hold up leaving.
func TestLeaveDoesNotWaitForAnUnreachablePanel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // accepts, never answers
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	key, der := controllerCert(t)
	links := joinedNode(t, ln.Addr().String(), key, der)

	start := time.Now()
	confirmed, err := LeaveCluster(200*time.Millisecond, 1500*time.Millisecond)
	if took := time.Since(start); took > time.Second {
		t.Fatalf("leaving took %s", took)
	}
	if err != nil || confirmed {
		t.Fatalf("confirmed=%v err=%v", confirmed, err)
	}
	if LoadNodeIdentity() != nil {
		t.Fatal("still a member after leaving")
	}
	// the goodbye still needs its link; a restart now would find the record
	byeMu.Lock()
	done := byeDone
	byeMu.Unlock()
	if _, err := os.Stat(filepath.Join(nodeDir(), "ctllinks.json")); err != nil {
		select {
		case <-done:
		default:
			t.Fatal("link record lost while the link is up")
		}
	}
	// a second click answers at once
	start = time.Now()
	if _, err := LeaveCluster(5*time.Second, 5*time.Second); err != nil || time.Since(start) > 200*time.Millisecond {
		t.Fatalf("second leave: %v after %s", err, time.Since(start))
	}
	<-done
	if links["shbc7"] {
		t.Fatal("link left behind")
	}
	if _, err := os.Stat(nodeDir()); !os.IsNotExist(err) {
		t.Fatal("node folder left behind")
	}
}

// If the main panel answers late, it is still told.
func TestLeaveTellsThePanelLater(t *testing.T) {
	newTestDB(t) // also when it runs alone
	key, der := controllerCert(t)
	var up, told atomic.Bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/v1/leave" {
			told.Store(true)
		}
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	defer srv.Close()
	links := joinedNode(t, srv.Listener.Addr().String(), key, der)
	if confirmed, err := LeaveCluster(150*time.Millisecond, 10*time.Second); err != nil || confirmed {
		t.Fatalf("confirmed=%v err=%v", confirmed, err)
	}
	if !ctlLinks.linkExists("shbc7") {
		t.Fatal("the link must stay until the main panel was told")
	}
	up.Store(true)
	waitFor(t, "main panel told", told.Load)
	stopGoodbye()
	if links["shbc7"] {
		t.Fatal("link left behind")
	}

	// and one that answers right away is confirmed
	joinedNode(t, srv.Listener.Addr().String(), key, der)
	if confirmed, err := LeaveCluster(5*time.Second, 10*time.Second); err != nil || !confirmed {
		t.Fatalf("confirmed=%v err=%v", confirmed, err)
	}
}

// Joining another network ends a goodbye that is still going on.
func TestJoinEndsTheGoodbye(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	key, der := controllerCert(t)
	links := joinedNode(t, ln.Addr().String(), key, der)
	if _, err := LeaveCluster(10*time.Millisecond, time.Hour); err != nil {
		t.Fatal(err)
	}
	stopGoodbye()
	if links["shbc7"] {
		t.Fatal("old link still up")
	}
}
