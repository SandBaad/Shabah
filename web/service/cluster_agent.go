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
	mrand "math/rand"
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
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(nodeDir(), name)); err != nil {
		return err
	}
	if d, err := os.Open(nodeDir()); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

func loadOrCreateNodeKey() (ed25519.PrivateKey, error) {
	p := filepath.Join(nodeDir(), "key.pem")
	b, err := os.ReadFile(p)
	if err == nil {
		return parseEd25519Key(string(b))
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err // never replace a key we merely failed to read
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
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("reading the reply: %w", err)
	}
	if len(data) > limit {
		return resp.StatusCode, errors.New("the reply is too large")
	}
	if out != nil && len(data) > 0 {
		// a broken reply must not leave half-filled fields behind
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, fmt.Errorf("unreadable reply: %w", err)
		}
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
		return errors.New("this server already belongs to a network; leave it first (shabah node leave)")
	}
	var joined *bool
	// filtered networks: build the GRE link first and reach the main panel through it
	if jc.Link != nil {
		if jc.Link.Local == "" {
			jc.Link.Local = localPublicIPv4()
			if jc.Link.Local == "" {
				return errors.New("could not find this server's public IPv4; ask for a code with the IP filled in")
			}
		}
		if err := validSpec(*jc.Link); err != nil {
			return errors.New("the code carries an invalid link")
		}
		if !hasLocalIPv4(jc.Link.Local) {
			return fmt.Errorf("the code expects this server's IP to be %s, but it is not configured here; create a new code with the right IP", jc.Link.Local)
		}
		applyNodeCtl(jc.Link)
		if st := ctlLinks.Status(); len(st) == 0 || !st[0].Up {
			msg := "unknown error"
			if len(st) > 0 && st[0].Error != "" {
				msg = st[0].Error
			}
			applyNodeCtl(nil)
			return fmt.Errorf("cannot build the link to the main panel: %s", msg)
		}
		fmt.Fprintf(out, "Link to the main panel is up (%s)\n", jc.Link.Name)
		ok := false
		defer func() {
			if !ok {
				applyNodeCtl(nil) // a failed join leaves nothing behind
			}
		}()
		joined = &ok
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
	var raw json.RawMessage
	code2, err := postJSON(ctx, client, base+"/v1/join", joinRequest{Code: code, PublicKey: base64.StdEncoding.EncodeToString(pub)}, &raw)
	if err == nil {
		if code2 == http.StatusOK {
			_ = json.Unmarshal(raw, &jr)
		} else {
			_ = json.Unmarshal(raw, &errBody)
		}
	}
	if err != nil {
		return fmt.Errorf("cannot reach the main panel at %s: %w", jc.Addr, err)
	}
	if code2 != http.StatusOK {
		if errBody["error"] != "" {
			return fmt.Errorf("the main panel refused the code: %s", errBody["error"])
		}
		return fmt.Errorf("the main panel did not accept the code (HTTP %d), try again", code2)
	}
	ch, _ := base64.StdEncoding.DecodeString(jr.Challenge)
	sig := ed25519.Sign(key, append([]byte(proofDomain), ch...))

	fmt.Fprintf(out, "\nServer name : %s (%s)\n", jc.Node, jc.Role)
	fmt.Fprintf(out, "Fingerprint : %s\n\n", Fingerprint(pub))
	setJoinFingerprint(Fingerprint(pub))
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
			if err := saveNodeCtl(jc.Link); err != nil {
				return err
			}
			id := NodeIdentity{Cluster: jc.Cluster, Name: jc.Node, Role: jc.Role, Addr: jc.Addr, Pin: jc.Pin, NodeID: jr.NodeID}
			b, _ := json.MarshalIndent(id, "", "  ")
			if err := writeSecret("identity.json", b); err != nil {
				return err
			}
			if joined != nil {
				*joined = true
			}
			fmt.Fprintln(out, "Approved. This server is now part of the network.")
			return nil
		case st == http.StatusForbidden:
			return fmt.Errorf("the main panel refused this server: %s", pr.Error)
		default:
			// 202 pending, 429 busy, 503 temporary trouble: keep waiting
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(4 * time.Second):
		}
	}
	return errors.New("no approval within 30 minutes; create a new code and try again")
}

// LeaveCluster tells the main panel (best effort) and deletes this server's
// network identity. confirmed=false means the panel could not be reached:
// the server must then also be removed there by hand.
func LeaveCluster() (confirmed bool, err error) {
	StopNodeAgent()
	if id := LoadNodeIdentity(); id != nil {
		if pair, e := tls.LoadX509KeyPair(filepath.Join(nodeDir(), "cert.pem"), filepath.Join(nodeDir(), "key.pem")); e == nil {
			pool := x509.NewCertPool()
			if caPEM, e := os.ReadFile(filepath.Join(nodeDir(), "ca.pem")); e == nil {
				pool.AppendCertsFromPEM(caPEM)
			}
			client := clusterClient(pinnedTLS(id.Pin, pool, &pair))
			for try := 0; try < 3 && !confirmed; try++ {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				st, e := postJSON(ctx, client, "https://"+id.Addr+"/v1/leave", struct{}{}, nil)
				cancel()
				confirmed = e == nil && (st == http.StatusOK || st == http.StatusForbidden)
				if !confirmed {
					logger.Warningf("server network: telling the main panel failed (try %d): status %d %v", try+1, st, e)
					time.Sleep(2 * time.Second)
				}
			}
		}
	}
	// take down what this server built (its manifests live in the node
	// folder, so this must happen before the folder is removed)
	relays.Apply(nil)
	tunnels.Apply(nil)
	applyNodeCtl(nil)
	return confirmed, os.RemoveAll(nodeDir())
}

// ---------- heartbeat ----------

var (
	agentMu     sync.Mutex
	agentCancel context.CancelFunc
	agentDone   chan struct{}
)

// stopAgentLocked cancels the heartbeat loop and waits until it has exited.
func stopAgentLocked() {
	if agentCancel != nil {
		agentCancel()
		agentCancel = nil
	}
	if agentDone != nil {
		select {
		case <-agentDone:
		case <-time.After(20 * time.Second):
		}
		agentDone = nil
	}
}

// StartNodeAgent sends heartbeats if this server joined a network.
// Calling it again (panel reload) restarts the loop with fresh files.
func StartNodeAgent() {
	id := LoadNodeIdentity()
	agentMu.Lock()
	defer agentMu.Unlock()
	stopAgentLocked()
	if id == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	agentCancel, agentDone = cancel, done
	go func() { defer close(done); runAgent(ctx, id) }()
}

// StopNodeAgent stops the heartbeat loop.
func StopNodeAgent() {
	agentMu.Lock()
	defer agentMu.Unlock()
	stopAgentLocked()
}

func runAgent(ctx context.Context, id *NodeIdentity) {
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
	// the plan from last time starts right away, even if the main panel is
	// unreachable, but only until its saved deadline (a restart never extends it)
	ctl := loadNodeCtl() // the link to the main panel comes first
	applyNodeCtl(ctl)
	lastRelays, lastTunnels, deadline := loadNodeRelays(id)
	tunnels.Apply(lastTunnels)
	relays.Apply(lastRelays)
	lastSaved := time.Time{}
	saveDue := false
	start := time.Now()
	fail := 0
	logger.Infof("server network: reporting to the main panel as %q", id.Name)
	for {
		if ctl != nil {
			applyNodeCtl(ctl) // rebuilt if it disappeared (reboot, someone removed it)
		}
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		info, _ := json.Marshal(map[string]any{
			"uptime":   int64(time.Since(start).Seconds()),
			"goMem":    ms.Sys,
			"xray":     (&XrayService{}).IsXrayRunning(),
			"publicIp": localPublicIPv4(),
			"relays":   firstRelays(relays.Status(), 100),
			"tunnels":  tunnels.Status(),
			"update":   updater.report(),
		})
		rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		var resp heartbeatResponse
		st, err := postJSON(rctx, client, url, heartbeatRequest{Version: config.GetVersion(), Info: info}, &resp)
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err == nil && st == http.StatusOK && resp.Status == "ok":
			setAgentStat(true, "")
			if fail >= 3 {
				logger.Info("server network: main panel reachable again")
			}
			fail = 0
			confirmPanel()
			updater.obey(resp.Update, client, "https://"+id.Addr)
			// only a complete plan (routes and tunnels) counts; anything else changes nothing
			if resp.Relays != nil && resp.Tunnels != nil {
				if !relaysEqual(*resp.Relays, lastRelays) || !tunnelsEqual(*resp.Tunnels, lastTunnels) {
					lastRelays, lastTunnels = *resp.Relays, *resp.Tunnels
					tunnels.Apply(lastTunnels) // tunnels first, then the routes that use them
					relays.Apply(lastRelays)
					saveDue = true
					logger.Infof("server network: %d route(s), %d tunnel(s) from the main panel", len(lastRelays), len(lastTunnels))
				} else {
					tunnels.Apply(lastTunnels) // rebuild anything that disappeared
				}
				deadline = time.Now().Add(relayCacheTTL)
				// save changes at once, and renew the offline allowance now and then
				if saveDue || time.Since(lastSaved) > 10*time.Minute {
					if err := saveNodeRelays(id, lastRelays, lastTunnels); err != nil {
						logger.Warning("server network: cannot save routes, will retry: ", err)
						saveDue = true
					} else {
						saveDue, lastSaved = false, time.Now()
					}
				}
			}
		case err == nil && st == http.StatusForbidden && resp.Status == "revoked":
			logger.Warning("server network: the main panel removed this server; heartbeats stopped")
			relays.Apply(nil)
			tunnels.Apply(nil)
			applyNodeCtl(nil)
			_ = saveNodeCtl(nil)
			if err := saveNodeRelays(id, nil, nil); err != nil {
				logger.Warning("server network: cannot clear saved routes: ", err)
			}
			return
		default:
			fail++
			msg := fmt.Sprintf("HTTP %d", st)
			if err != nil {
				msg = err.Error()
			}
			setAgentStat(false, msg)
			if fail == 3 {
				logger.Warningf("server network: cannot reach the main panel (status %d): %v", st, err)
			}
		}
		if (len(lastRelays) > 0 || len(lastTunnels) > 0) && time.Now().After(deadline) {
			logger.Warning("server network: no plan from the main panel for too long; routes and tunnels stopped until it answers")
			lastRelays, lastTunnels = nil, nil
			relays.Apply(nil)
			tunnels.Apply(nil)
		}
		wait := 20 * time.Second
		if fail > 0 {
			wait = time.Duration(min(fail*10, 120)) * time.Second
		}
		wait += time.Duration(mrand.Int63n(int64(5 * time.Second))) // jitter
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func firstRelays(st []RelayStatus, n int) []RelayStatus {
	if len(st) > n {
		return st[:n]
	}
	return st
}

func tunnelsEqual(a, b []TunnelSpec) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// AgentStat is how this server's link to its main panel is doing.
type AgentStat struct {
	LastOK int64  `json:"lastOk"`
	Fails  int    `json:"fails"`
	Error  string `json:"error,omitempty"`
}

var (
	agentStatMu sync.Mutex
	agentStat   AgentStat
)

func setAgentStat(ok bool, msg string) {
	agentStatMu.Lock()
	defer agentStatMu.Unlock()
	if ok {
		agentStat = AgentStat{LastOK: time.Now().Unix()}
		return
	}
	agentStat.Fails++
	agentStat.Error = msg
}

func GetAgentStat() AgentStat {
	agentStatMu.Lock()
	defer agentStatMu.Unlock()
	return agentStat
}
