package service

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

// renewLab is a main panel on a real TLS port and the files of one server that
// joined it, with a certificate that ends after ttl.
type renewLab struct {
	cs   *ClusterService
	srv  *httptest.Server
	node *model.Node
	id   *NodeIdentity
	pair *nodePair
	bare *http.Client
	with *http.Client
}

func newRenewLab(t *testing.T, ttl time.Duration) *renewLab {
	t.Helper()
	cs := newClusterForTest(t)
	old := nodeCertTTL
	nodeCertTTL = ttl
	node, key, cert := enroll(t, cs, "tehran", "entry")
	nodeCertTTL = old
	server, _, err := cs.ControllerTLS()
	must(t, err)
	pool, err := cs.CAPool()
	must(t, err)
	h := &clusterHandler{cs: cs}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/heartbeat", h.heartbeat)
	mux.HandleFunc("/v1/renew", h.renew)
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{server}, ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: pool}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	kb, _ := x509.MarshalPKCS8PrivateKey(key)
	must(t, writeSecret("key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})))
	must(t, writeSecret("cert.pem", []byte(cert)))
	cid, _ := cs.settingService.getString(keyClusterID)
	leaf, _ := x509.ParseCertificate(server.Certificate[0])
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	id := &NodeIdentity{Cluster: cid, NodeID: node.Id, Addr: strings.TrimPrefix(srv.URL, "https://"), Pin: base64.RawURLEncoding.EncodeToString(sum[:])}
	l := &renewLab{cs: cs, srv: srv, node: node, id: id}
	l.pair, err = loadNodePair(pool)
	must(t, err)
	cfg := pinnedTLS(id.Pin, pool, nil)
	cfg.GetClientCertificate = l.pair.get
	l.with, l.bare = clusterClient(cfg), clusterClient(pinnedTLS(id.Pin, pool, nil))
	globalBudget, pollBudget = newBudget(1e6, time.Minute), newBudget(1e6, time.Minute)
	return l
}

func (l *renewLab) beat() (heartbeatResponse, int, error) {
	var out heartbeatResponse
	st, err := postJSON(context.Background(), l.with, l.srv.URL+"/v1/heartbeat", heartbeatRequest{Info: json.RawMessage(`{}`)}, &out)
	l.with.CloseIdleConnections()
	return out, st, err
}

func TestCertificateIsRenewedEarly(t *testing.T) {
	l := newRenewLab(t, 30*24*time.Hour)
	first, _, err := l.beat()
	must(t, err)
	again, _, err := l.beat() // the first answer got lost
	must(t, err)
	if first.Cert == "" || first.Cert != again.Cert {
		t.Fatal("no new certificate, or a different one each time")
	}
	if ok, err := l.pair.take(first.Cert); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if out, st, err := l.beat(); err != nil || st != 200 || out.Cert != "" {
		t.Error("with the new one:", st, err, out.Cert != "")
	}
	p, err := loadNodePair(l.pair.ca)
	must(t, err)
	if time.Until(p.end) < 300*24*time.Hour {
		t.Error("the file has the old one")
	}
	// neither of them is good for a server that was removed
	must(t, l.cs.Remove(l.node.Id))
	if _, st, err := l.beat(); err != nil || st != http.StatusForbidden {
		t.Error("removed, new certificate:", st, err)
	}
	if err := l.pair.comeBack(context.Background(), l.bare, l.id); err == nil {
		t.Error("removed, and got a certificate")
	}
}

func TestCertificateOfAnEarlierDatabase(t *testing.T) {
	l := newRenewLab(t, 30*24*time.Hour)
	var before model.Node
	database.GetDB().First(&before, l.node.Id)
	out, _, err := l.beat()
	must(t, err)
	_, err = l.pair.take(out.Cert)
	must(t, err)
	database.GetDB().Model(&before).Updates(map[string]any{"serial": before.Serial, "cert_pem": before.CertPEM})
	if _, st, err := l.beat(); err != nil || st != 200 {
		t.Error("the panel was restored from before the renewal and sends the server away:", st, err)
	}
}

func TestCertificateThatHasEnded(t *testing.T) {
	l := newRenewLab(t, -time.Minute)
	if _, _, err := l.beat(); err == nil || !strings.Contains(err.Error(), "expired certificate") {
		t.Fatal("expected to be refused:", err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() { errs[i] = l.pair.comeBack(context.Background(), l.bare, l.id) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if _, st, err := l.beat(); err != nil || st != 200 {
		t.Error(st, err)
	}
}

func TestCertificateEndedLongAgo(t *testing.T) {
	l := newRenewLab(t, -certLateUntil-time.Hour)
	if err := l.pair.comeBack(context.Background(), l.bare, l.id); err == nil || !strings.Contains(err.Error(), "join again") {
		t.Error(err)
	}
}

func TestCertificateForSomebodyElse(t *testing.T) {
	l := newRenewLab(t, -time.Minute)
	ask := func(sig string) (renewResponse, int) {
		var out renewResponse
		st, err := postJSON(context.Background(), l.bare, l.srv.URL+"/v1/renew", renewRequest{NodeID: l.node.Id, Signature: sig}, &out)
		must(t, err)
		return out, st
	}
	_, other, _ := ed25519.GenerateKey(nil)
	q, _ := ask("")
	if _, st := ask(base64.StdEncoding.EncodeToString(ed25519.Sign(other, renewText(l.id.Cluster, l.node.Id, q.Challenge)))); st != 403 {
		t.Error("another key got a certificate")
	}
	own := l.pair.pair.PrivateKey.(ed25519.PrivateKey)
	good := base64.StdEncoding.EncodeToString(ed25519.Sign(own, renewText(l.id.Cluster, l.node.Id, q.Challenge)))
	if out, st := ask(good); st != 200 || out.Cert == "" {
		t.Error("the right key was refused", st)
	}
	if _, st := ask(good); st != 403 {
		t.Error("one answer was good twice")
	}
	// a certificate for another key, or from another network, is not put in place
	_, _, foreign := enroll(t, l.cs, "other", "entry")
	was, _ := os.ReadFile(nodeDir() + "/cert.pem")
	if ok, err := l.pair.take(foreign); ok || err == nil {
		t.Error("took the certificate of another server")
	}
	if now, _ := os.ReadFile(nodeDir() + "/cert.pem"); string(now) != string(was) {
		t.Error("the file changed")
	}
}
