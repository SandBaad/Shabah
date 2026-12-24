package service

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

func newClusterForTest(t *testing.T) *ClusterService {
	t.Helper()
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatalf("init database: %v", err)
	}
	t.Cleanup(func() { StopClusterServer(); clusterStart.Wait() })
	return &ClusterService{}
}

func sign(t *testing.T, key ed25519.PrivateKey, node *model.Node) []byte {
	t.Helper()
	ch, err := base64.StdEncoding.DecodeString(node.Challenge)
	if err != nil || len(ch) == 0 {
		t.Fatalf("no challenge: %q", node.Challenge)
	}
	return ed25519.Sign(key, append([]byte(proofDomain), ch...))
}

func certSerial(t *testing.T, p string) *x509.Certificate {
	t.Helper()
	b, _ := pem.Decode([]byte(p))
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// enroll runs invite -> redeem -> approve -> collect for one server.
func enroll(t *testing.T, cs *ClusterService, name, role string) (*model.Node, ed25519.PrivateKey, string) {
	t.Helper()
	inv, err := cs.Invite(name, role, "127.0.0.1", "")
	if err != nil {
		t.Fatalf("invite: %v", err)
	}
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	node, err := cs.Redeem(inv.Code, pub)
	if err != nil {
		t.Fatalf("redeem: %v", err)
	}
	if err := cs.Approve(node.Id); err != nil {
		t.Fatalf("approve: %v", err)
	}
	cert, _, ok, err := cs.Collect(node.Id, pub, sign(t, key, node))
	if err != nil || !ok {
		t.Fatalf("collect: ok=%v err=%v", ok, err)
	}
	return node, key, cert
}

func TestJoinRetriesAreSafe(t *testing.T) {
	cs := newClusterForTest(t)
	inv, err := cs.Invite("Shelter", "entry", "127.0.0.1", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(inv.Command, inv.Code) {
		t.Fatal("install command must not contain the join code")
	}
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	n1, err := cs.Redeem(inv.Code, pub)
	if err != nil {
		t.Fatal(err)
	}
	// same server asking again (lost reply) gets the same record and challenge
	n2, err := cs.Redeem(inv.Code, pub)
	if err != nil || n2.Id != n1.Id || n2.Challenge != n1.Challenge {
		t.Fatalf("retry changed the attempt: %v %+v", err, n2)
	}
	// another key is refused
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := cs.Redeem(inv.Code, other); !errors.Is(err, ErrCodeUsed) {
		t.Fatalf("second key: want ErrCodeUsed, got %v", err)
	}
	// pending until approved
	if _, _, ok, err := cs.Collect(n1.Id, pub, sign(t, key, n1)); ok || err != nil {
		t.Fatalf("pending: ok=%v err=%v", ok, err)
	}
	if err := cs.Approve(n1.Id); err != nil {
		t.Fatal(err)
	}
	if err := cs.Approve(n1.Id); !errors.Is(err, ErrNodeNotPending) {
		t.Fatalf("double approve: %v", err)
	}
	c1, _, ok, err := cs.Collect(n1.Id, pub, sign(t, key, n1))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	// the certificate reply got lost: asking again returns the very same certificate
	c2, _, ok, err := cs.Collect(n1.Id, pub, sign(t, key, n1))
	if err != nil || !ok || c1 != c2 {
		t.Fatalf("re-collect issued a different certificate")
	}
	// a wrong signature is refused
	if _, _, _, err := cs.Collect(n1.Id, pub, make([]byte, 64)); !errors.Is(err, ErrProof) {
		t.Fatalf("bad proof: %v", err)
	}
}

func TestRemovedNameCanJoinAgain(t *testing.T) {
	cs := newClusterForTest(t)
	n1, _, cert := enroll(t, cs, "Arvan", "entry")
	got, err := cs.NodeFromCert(certSerial(t, cert))
	if err != nil || got.Id != n1.Id {
		t.Fatalf("active node not found: %v", err)
	}
	if err := cs.RecordHeartbeat(got, "198.51.100.7", "1.3.1", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := cs.Remove(n1.Id); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.NodeFromCert(certSerial(t, cert)); !errors.Is(err, ErrNodeRevoked) {
		t.Fatalf("removed node: want ErrNodeRevoked, got %v", err)
	}
	n2, _, _ := enroll(t, cs, "Arvan", "entry")
	if n2.Id == n1.Id {
		t.Fatal("a rejoin must get a new id")
	}
	// but two live servers with one name are not allowed
	if _, err := cs.Invite("Arvan", "entry", "127.0.0.1", ""); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate live name: %v", err)
	}
}

func TestRoleIsFixedButNameIsNot(t *testing.T) {
	cs := newClusterForTest(t)
	n, _, _ := enroll(t, cs, "Nuremberg", "exit")
	if err := cs.Rename(n.Id, "Nuremberg", "backup"); !errors.Is(err, ErrRoleChange) {
		t.Fatalf("role change: %v", err)
	}
	if err := cs.Rename(n.Id, "Nuremberg 1", "exit"); err != nil {
		t.Fatalf("rename: %v", err)
	}
}

func TestStorageErrorIsNotRemoval(t *testing.T) {
	cs := newClusterForTest(t)
	_, _, cert := enroll(t, cs, "Falkenstein", "backup")
	sqlDB, _ := database.GetDB().DB()
	sqlDB.Close() // simulate the database being unavailable
	_, err := cs.NodeFromCert(certSerial(t, cert))
	if err == nil || errors.Is(err, ErrNodeRevoked) || IsRefusal(err) {
		t.Fatalf("a storage error must be temporary, got %v", err)
	}
}

func TestCAIsKeptAndRepaired(t *testing.T) {
	cs := newClusterForTest(t)
	if err := cs.ensureCA(); err != nil {
		t.Fatal(err)
	}
	ca1, _ := cs.settingService.getString(keyClusterCACert)
	_, pin1, err := cs.ControllerTLS()
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.ensureCA(); err != nil {
		t.Fatal(err)
	}
	_, pin2, _ := cs.ControllerTLS()
	if pin1 != pin2 {
		t.Fatal("a second ensureCA changed the controller key")
	}
	// TLS pair lost: repaired under the same CA
	_ = cs.settingService.setString(keyClusterTLSKey, "")
	if err := cs.ensureCA(); err != nil {
		t.Fatal(err)
	}
	ca2, _ := cs.settingService.getString(keyClusterCACert)
	if ca1 != ca2 {
		t.Fatal("repair replaced the CA")
	}
	if _, _, err := cs.ControllerTLS(); err != nil {
		t.Fatalf("repaired TLS unusable: %v", err)
	}
	// CA key lost: refuse to silently create a new network
	_ = cs.settingService.setString(keyClusterCAKey, "")
	if err := cs.ensureCA(); err == nil {
		t.Fatal("an incomplete CA must not be replaced")
	}
}

func TestPendingAttemptsExpire(t *testing.T) {
	cs := newClusterForTest(t)
	inv, _ := cs.Invite("Old", "exit", "127.0.0.1", "")
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	n, err := cs.Redeem(inv.Code, pub)
	if err != nil {
		t.Fatal(err)
	}
	database.GetDB().Model(&model.Node{}).Where("id = ?", n.Id).Update("created_at", time.Now().Add(-time.Hour).Unix())
	cs.Cleanup()
	var c int64
	database.GetDB().Model(&model.Node{}).Where("id = ?", n.Id).Count(&c)
	if c != 0 {
		t.Fatal("abandoned attempt was not removed")
	}
	if _, err := cs.Redeem(inv.Code, pub); !errors.Is(err, ErrCodeExpired) {
		t.Fatalf("redeem after expiry: %v", err)
	}
}

func TestFingerprintFormat(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	fp := Fingerprint(pub)
	if parts := strings.Split(fp, "-"); len(parts) != 8 || len(fp) != 39 {
		t.Fatalf("fingerprint %q", fp)
	}
}

func TestBudget(t *testing.T) {
	b := newBudget(3, time.Minute)
	for i := 0; i < 3; i++ {
		if !b.take("ip") {
			t.Fatal("within budget refused")
		}
	}
	if b.take("ip") || !b.take("other") {
		t.Fatal("budget not per key")
	}
}

func TestLeaveAndRejoinKeepsRoutes(t *testing.T) {
	cs := newClusterForTest(t)
	node, key, _ := enroll(t, cs, "Sheelter", "entry")
	if err := database.GetDB().Create(&model.Relay{EntryNode: node.Id, ListenPort: 2087, ExitNode: 0, TargetPort: 2087, Mode: "direct", TargetHost: "203.0.113.9"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := cs.Leave(node); err != nil {
		t.Fatal(err)
	}
	var n model.Node
	database.GetDB().First(&n, node.Id)
	if n.Status != "left" {
		t.Fatalf("status after leave: %s", n.Status)
	}
	inv, err := cs.Reinvite(node.Id, "127.0.0.1", "")
	if err != nil {
		t.Fatal(err)
	}
	_ = key
	pub2, _, _ := ed25519.GenerateKey(rand.Reader)
	got, err := cs.Redeem(inv.Code, pub2)
	if err != nil {
		t.Fatal(err)
	}
	if got.Id != node.Id || got.Status != "pending" {
		t.Fatalf("rejoin must reuse the same server: %+v", got)
	}
	var routes int64
	database.GetDB().Model(&model.Relay{}).Where("entry_node = ?", node.Id).Count(&routes)
	if routes != 1 {
		t.Fatal("routes lost on rejoin")
	}
	// rejecting the re-join keeps the server (and its routes) as left
	if err := cs.Remove(node.Id); err != nil {
		t.Fatal(err)
	}
	database.GetDB().First(&n, node.Id)
	if n.Status != "left" {
		t.Fatalf("rejected rejoin: %s", n.Status)
	}
}
