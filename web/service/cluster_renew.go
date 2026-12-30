package service

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"

	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// The certificate of a joined server ends after a year. In its last weeks the
// main panel sends a new one for the same key along with a heartbeat. A server
// that was off at that time proves with its key who it is and gets one too, but
// only for a while: after that it has to join again with a code, which keeps
// its routes.
// ---------------------------------------------------------------------------

var nodeCertTTL = 365 * 24 * time.Hour

const (
	certRenewIn   = 60 * 24 * time.Hour // so long before the end
	certLateUntil = 90 * 24 * time.Hour // so long after it
	renewDomain   = "shabah-renew-v1\x00"
	renewTTL      = time.Minute
)

func (s *ClusterService) nodeCert(node *model.Node, pub ed25519.PublicKey, ca *x509.Certificate, caKey any) (serial, certPEM string, err error) {
	cid, _ := s.settingService.getString(keyClusterID)
	u, _ := url.Parse(fmt.Sprintf("spiffe://%s/%s/%d", cid, node.Role, node.Id))
	n := randomSerial()
	tpl := &x509.Certificate{
		SerialNumber: n,
		Subject:      pkix.Name{CommonName: fmt.Sprintf("node-%d", node.Id)},
		URIs:         []*url.URL{u},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(nodeCertTTL),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, pub, caKey)
	if err != nil {
		return "", "", err
	}
	return n.String(), pemEncode("CERTIFICATE", der), nil
}

func certFrom(text string) *x509.Certificate {
	c, _ := parseCert(text)
	return c
}

// renewed gives the certificate that follows the one ending at end. Asked again
// it gives the same one: the answer may have been lost.
func (s *ClusterService) renewed(id int, pub ed25519.PublicKey, end time.Time) (string, error) {
	ca, caKey, err := s.caPair()
	if err != nil {
		return "", err
	}
	text := ""
	err = writeTx(func(tx *gorm.DB) error {
		var node model.Node
		if err := tx.Where("id = ? AND status = ? AND public_key = ?", id, "active", base64.StdEncoding.EncodeToString(pub)).First(&node).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNodeRevoked
			}
			return err
		}
		if c := certFrom(node.CertPEM); c != nil && c.NotAfter.After(end) && time.Until(c.NotAfter) > certRenewIn {
			text = node.CertPEM
			return nil
		}
		var serial string
		if serial, text, err = s.nodeCert(&node, pub, ca, caKey); err != nil {
			return err
		}
		logger.Infof("server network: a new certificate for %q", node.Name)
		return tx.Model(&node).Updates(map[string]any{"serial": serial, "cert_pem": text}).Error
	})
	return text, err
}

// renewalFor is what a heartbeat brings along when the certificate it came with
// ends soon.
func (s *ClusterService) renewalFor(id int, cert *x509.Certificate) string {
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok || time.Until(cert.NotAfter) > certRenewIn {
		return ""
	}
	text, err := s.renewed(id, pub, cert.NotAfter)
	if err != nil {
		logger.Warning("server network: no new certificate: ", err) // the next heartbeat asks again
	}
	return text
}

// ---------- after the end ----------

// renewAsks are the questions put to servers whose certificate has ended. Each
// is good for one answer. There are a few per server: a stranger who asks in
// between must not take the turn away.
type renewAsks struct {
	mu  sync.Mutex
	now map[int][]renewAsk
}

type renewAsk struct {
	text []byte
	till time.Time
}

func (a *renewAsks) make(node int) []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.now == nil {
		a.now = map[int][]renewAsk{}
	}
	l := append(a.now[node], renewAsk{b, time.Now().Add(renewTTL)})
	a.now[node] = l[max(0, len(l)-200):]
	return b
}

// answered reports whether one of the questions to this server was answered,
// and takes that one away.
func (a *renewAsks) answered(node int, right func(challenge []byte) bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, x := range a.now[node] {
		if time.Now().Before(x.till) && right(x.text) {
			a.now[node] = slices.Delete(a.now[node], i, i+1)
			return true
		}
	}
	return false
}

type renewRequest struct {
	NodeID    int    `json:"nodeId"`
	Signature string `json:"signature,omitempty"` // none: asks for the question
}

type renewResponse struct {
	Status    string `json:"status"` // ask | ok | refused | late
	Challenge []byte `json:"challenge,omitempty"`
	Cert      string `json:"cert,omitempty"`
}

func renewText(cluster string, node int, challenge []byte) []byte {
	return append([]byte(fmt.Sprintf("%s%s\x00%d\x00", renewDomain, cluster, node)), challenge...)
}

func (h *clusterHandler) renew(w http.ResponseWriter, r *http.Request) {
	if !globalBudget.take("all") || !pollBudget.take(remoteIP(r)) {
		tooMany(w, 20)
		return
	}
	var req renewRequest
	if !readJSON(w, r, &req) {
		return
	}
	var node model.Node
	if err := database.GetDB().Where("id = ? AND status = ?", req.NodeID, "active").Limit(1).Find(&node).Error; err != nil {
		unavailable(w, err)
		return
	}
	pub, _ := base64.StdEncoding.DecodeString(node.PublicKey)
	cert := certFrom(node.CertPEM)
	if node.Id == 0 || len(pub) != ed25519.PublicKeySize || cert == nil {
		writeJSON(w, http.StatusForbidden, renewResponse{Status: "refused"})
		return
	}
	if req.Signature == "" {
		writeJSON(w, http.StatusOK, renewResponse{Status: "ask", Challenge: h.asks.make(node.Id)})
		return
	}
	sig, _ := base64.StdEncoding.DecodeString(req.Signature)
	cid, _ := h.cs.settingService.getString(keyClusterID)
	if !h.asks.answered(node.Id, func(ask []byte) bool { return ed25519.Verify(pub, renewText(cid, node.Id, ask), sig) }) {
		writeJSON(w, http.StatusForbidden, renewResponse{Status: "refused"})
		return
	}
	// the certificate the server has may be the one before the last known here
	end := cert.NotAfter
	if time.Since(end) > certLateUntil {
		logger.Warningf("server network: %q was away for too long, it has to join again with a code", node.Name)
		writeJSON(w, http.StatusForbidden, renewResponse{Status: "late"})
		return
	}
	if time.Until(end) > certRenewIn {
		end = time.Now() // it never got this one
	}
	text, err := h.cs.renewed(node.Id, pub, end)
	if err != nil {
		if IsRefusal(err) {
			writeJSON(w, http.StatusForbidden, renewResponse{Status: "refused"})
			return
		}
		unavailable(w, err)
		return
	}
	logger.Warningf("server network: %q came back after its certificate had ended and got a new one", node.Name)
	writeJSON(w, http.StatusOK, renewResponse{Status: "ok", Cert: text})
}

// ---------- on the joined server ----------

// nodePair is the certificate in use. It is asked for with every connection, so
// a new one counts from the next.
type nodePair struct {
	mu   sync.Mutex
	pair *tls.Certificate
	end  time.Time
	ca   *x509.CertPool
}

func loadNodePair(ca *x509.CertPool) (*nodePair, error) {
	c, err := tls.LoadX509KeyPair(filepath.Join(nodeDir(), "cert.pem"), filepath.Join(nodeDir(), "key.pem"))
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return nil, err
	}
	return &nodePair{pair: &c, end: leaf.NotAfter, ca: ca}, nil
}

func (p *nodePair) get(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pair, nil
}

func (p *nodePair) over() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Now().After(p.end)
}

// take puts a new certificate in place if it is for this server's key, from
// this network's main panel, and lasts longer than the one there is.
func (p *nodePair) take(text string) (bool, error) {
	key, err := os.ReadFile(filepath.Join(nodeDir(), "key.pem"))
	if err != nil {
		return false, err
	}
	c, err := tls.X509KeyPair([]byte(text), key)
	if err != nil {
		return false, err
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return false, err
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: p.ca, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return false, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !leaf.NotAfter.After(p.end) {
		return false, nil
	}
	if err := writeSecret("cert.pem", []byte(text)); err != nil {
		return false, err // the old one stays, the next heartbeat brings it again
	}
	p.pair, p.end = &c, leaf.NotAfter
	return true, nil
}

// comeBack asks for a new certificate after the old one has ended. client must
// not show the old one.
func (p *nodePair) comeBack(ctx context.Context, client *http.Client, id *NodeIdentity) error {
	url := "https://" + id.Addr + "/v1/renew"
	var ask, got renewResponse
	if st, err := postJSON(ctx, client, url, renewRequest{NodeID: id.NodeID}, &ask); err != nil || st != http.StatusOK {
		return errors.Join(err, fmt.Errorf("the main panel answered %d %s", st, ask.Status))
	}
	p.mu.Lock()
	key, ok := p.pair.PrivateKey.(ed25519.PrivateKey)
	p.mu.Unlock()
	if !ok {
		return errors.New("no key")
	}
	sig := ed25519.Sign(key, renewText(id.Cluster, id.NodeID, ask.Challenge))
	if st, err := postJSON(ctx, client, url, renewRequest{NodeID: id.NodeID, Signature: base64.StdEncoding.EncodeToString(sig)}, &got); err != nil || st != http.StatusOK {
		if got.Status == "late" {
			return errors.New("away for too long: make a new code for this server on the main panel's Servers page and join again")
		}
		return errors.Join(err, fmt.Errorf("the main panel answered %d %s", st, got.Status))
	}
	_, err := p.take(got.Cert)
	return err
}
