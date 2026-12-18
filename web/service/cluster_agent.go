package service

// Node side of the server network: joining with a code and sending
// heartbeats to the main panel over mutual TLS.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/logger"
)

// NodeIdentity is what a joined server stores about its network.
type NodeIdentity struct {
	Cluster string `json:"cluster"`
	Name    string `json:"name"`
	Role    string `json:"role"`
	Addr    string `json:"addr"`
	Pin     string `json:"pin"`
	NodeID  int    `json:"nodeId"`
}

func nodeDir() string { return filepath.Join(config.GetDBFolderPath(), "node") }

func writeSecret(name string, data []byte) error {
	if err := os.MkdirAll(nodeDir(), 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(nodeDir(), name+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(nodeDir(), name))
}

func loadOrCreateNodeKey() (ed25519.PrivateKey, error) {
	p := filepath.Join(nodeDir(), "key.pem")
	if b, err := os.ReadFile(p); err == nil {
		return parseEd25519Key(string(b))
	}
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	if err := writeSecret("key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil {
		return nil, err
	}
	return k, nil
}

// LoadNodeIdentity returns the stored identity, or nil if this server never joined.
func LoadNodeIdentity() *NodeIdentity {
	b, err := os.ReadFile(filepath.Join(nodeDir(), "identity.json"))
	if err != nil {
		return nil
	}
	var id NodeIdentity
	if json.Unmarshal(b, &id) != nil {
		return nil
	}
	if _, err := os.Stat(filepath.Join(nodeDir(), "cert.pem")); err != nil {
		return nil
	}
	return &id
}

// pinnedTLS trusts exactly the controller key in the join code; once the
// node has the cluster CA, the chain is verified as well.
func pinnedTLS(pin string, ca *x509.CertPool, cert *tls.Certificate) *tls.Config {
	want, _ := base64.RawURLEncoding.DecodeString(pin)
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		ServerName:         controllerName,
		InsecureSkipVerify: true, // replaced by VerifyConnection below
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("no controller certificate")
			}
			leaf := cs.PeerCertificates[0]
			got := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
			if !bytes.Equal(got[:], want) {
				return errors.New("controller key does not match the join code")
			}
			if ca != nil {
				inter := x509.NewCertPool()
				for _, c := range cs.PeerCertificates[1:] {
					inter.AddCert(c)
				}
				if _, err := leaf.Verify(x509.VerifyOptions{Roots: ca, Intermediates: inter, DNSName: controllerName}); err != nil {
					return err
				}
			}
			return nil
		},
	}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}
	return cfg
}

func clusterClient(cfg *tls.Config) *http.Client {
	return &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:     cfg,
			Proxy:               nil, // never send the join code through a proxy
			TLSHandshakeTimeout: 10 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func postJSON(ctx context.Context, c *http.Client, url string, in, out any) (int, error) {
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if out != nil && len(data) > 0 {
		_ = json.Unmarshal(data, out)
	}
	return resp.StatusCode, nil
}

// JoinCluster redeems a join code and waits for the owner's approval.
func JoinCluster(ctx context.Context, code string, out io.Writer) error {
	jc, err := ParseJoinCode(code)
	if err != nil {
		return err
	}
	if time.Now().Unix() > jc.Exp {
		return ErrCodeExpired
	}
	if LoadNodeIdentity() != nil {
		return errors.New("this server already belongs to a network; run 'x-ui node leave' first")
	}
	key, err := loadOrCreateNodeKey()
	if err != nil {
		return err
	}
	pub := key.Public().(ed25519.PublicKey)
	client := clusterClient(pinnedTLS(jc.Pin, nil, nil))
	base := "https://" + jc.Addr

	var jr joinResponse
	var errBody map[string]string
	code2, err := postJSON(ctx, client, base+"/v1/join", joinRequest{Code: code, PublicKey: base64.StdEncoding.EncodeToString(pub)}, &jr)
	if err != nil {
		return fmt.Errorf("cannot reach the main panel at %s: %w", jc.Addr, err)
	}
	if code2 != http.StatusOK {
		_ = json.Unmarshal(nil, &errBody)
		return fmt.Errorf("the main panel refused the code (HTTP %d)", code2)
	}
	ch, _ := base64.StdEncoding.DecodeString(jr.Challenge)
	sig := ed25519.Sign(key, append([]byte(proofDomain), ch...))

	fmt.Fprintf(out, "\nServer name : %s (%s)\n", jc.Node, jc.Role)
	fmt.Fprintf(out, "Fingerprint : %s\n\n", Fingerprint(pub))
	fmt.Fprintln(out, "Open the main panel > Servers, check that the fingerprint matches, and approve.")
	fmt.Fprintln(out, "Waiting for approval...")

	deadline := time.Now().Add(30 * time.Minute)
	for time.Now().Before(deadline) {
		var pr pollResponse
		st, err := postJSON(ctx, client, base+"/v1/join/poll", pollRequest{
			NodeID: jr.NodeID, PublicKey: base64.StdEncoding.EncodeToString(pub),
			Signature: base64.StdEncoding.EncodeToString(sig),
		}, &pr)
		switch {
		case err != nil:
			// temporary network trouble: keep waiting
		case st == http.StatusOK && pr.Status == "approved":
			if err := writeSecret("cert.pem", []byte(pr.Cert)); err != nil {
				return err
			}
			if err := writeSecret("ca.pem", []byte(pr.CA)); err != nil {
				return err
			}
			id := NodeIdentity{Cluster: jc.Cluster, Name: jc.Node, Role: jc.Role, Addr: jc.Addr, Pin: jc.Pin, NodeID: jr.NodeID}
			b, _ := json.MarshalIndent(id, "", "  ")
			if err := writeSecret("identity.json", b); err != nil {
				return err
			}
			fmt.Fprintln(out, "Approved. This server is now part of the network.")
			return nil
		case st == http.StatusForbidden:
			return fmt.Errorf("the main panel refused this server: %s", pr.Error)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(4 * time.Second):
		}
	}
	return errors.New("no approval within 30 minutes; create a new code and try again")
}

// LeaveCluster deletes this server's network identity.
func LeaveCluster() error {
	return os.RemoveAll(nodeDir())
}

// ---------- heartbeat ----------

var agentOnce sync.Once

// StartNodeAgent sends heartbeats if this server joined a network.
func StartNodeAgent() {
	id := LoadNodeIdentity()
	if id == nil {
		return
	}
	agentOnce.Do(func() { go runAgent(id) })
}

func runAgent(id *NodeIdentity) {
	pair, err := tls.LoadX509KeyPair(filepath.Join(nodeDir(), "cert.pem"), filepath.Join(nodeDir(), "key.pem"))
	if err != nil {
		logger.Warning("server network: cannot load node certificate: ", err)
		return
	}
	caPEM, err := os.ReadFile(filepath.Join(nodeDir(), "ca.pem"))
	if err != nil {
		logger.Warning("server network: cannot load CA: ", err)
		return
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	client := clusterClient(pinnedTLS(id.Pin, pool, &pair))
	url := "https://" + id.Addr + "/v1/heartbeat"
	start := time.Now()
	fail := 0
	logger.Infof("server network: reporting to the main panel as %q", id.Name)
	for {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		info, _ := json.Marshal(map[string]any{
			"uptime": int64(time.Since(start).Seconds()),
			"goMem":  ms.Sys,
			"xray":   (&XrayService{}).IsXrayRunning(),
		})
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		var resp map[string]any
		st, err := postJSON(ctx, client, url, heartbeatRequest{Version: config.GetVersion(), Info: info}, &resp)
		cancel()
		switch {
		case err == nil && st == http.StatusOK:
			fail = 0
		case err == nil && st == http.StatusForbidden:
			logger.Warning("server network: the main panel removed this server; heartbeats stopped")
			return
		default:
			fail++
			if fail == 3 {
				logger.Warning("server network: cannot reach the main panel: ", err)
			}
		}
		wait := 20 * time.Second
		if fail > 0 {
			wait = time.Duration(min(fail*10, 120)) * time.Second
		}
		time.Sleep(wait)
	}
}
