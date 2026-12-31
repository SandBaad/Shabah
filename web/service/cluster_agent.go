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
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// how long joining waits for the main panel's address, and then for the link
var (
	directTry = 7 * time.Second
	linkTry   = 45 * time.Second
)

// JoinError is a failure the page explains in the admin's own language.
type JoinError struct{ Key, Detail string }

func (e *JoinError) Error() string {
	m := map[string]string{
		"joinErrSelf":    "this code was made on this same server; paste it on the other server",
		"joinErrReach":   "cannot reach the main panel",
		"joinErrBoth":    "cannot reach the main panel, neither directly nor through GRE",
		"joinErrWrongIP": "the code was made for a server with another IP",
	}[e.Key]
	if e.Detail != "" {
		m += ": " + e.Detail
	}
	return m
}

// refusedError is the main panel's own answer: trying another way is no use.
type refusedError struct{ msg string }

func (e *refusedError) Error() string { return e.msg }

func redeem(ctx context.Context, client *http.Client, addr, code string, pub ed25519.PublicKey, wait time.Duration) (jr joinResponse, err error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var raw json.RawMessage
	st, err := postJSON(ctx, client, "https://"+addr+"/v1/join", joinRequest{Code: code, PublicKey: base64.StdEncoding.EncodeToString(pub)}, &raw)
	if err != nil {
		return jr, err
	}
	if st == http.StatusOK {
		return jr, json.Unmarshal(raw, &jr)
	}
	var body map[string]string
	_ = json.Unmarshal(raw, &body)
	if body["error"] != "" {
		return jr, &refusedError{"the main panel refused the code: " + body["error"]}
	}
	return jr, &refusedError{fmt.Sprintf("the main panel did not accept the code (HTTP %d), try again", st)}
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
	stopGoodbye() // a network left a moment ago
	key, err := loadOrCreateNodeKey()
	if err != nil {
		return err
	}
	pub := key.Public().(ed25519.PublicKey)
	client := clusterClient(pinnedTLS(jc.Pin, nil, nil))
	addr := jc.Addr
	if jc.Link != nil {
		// the code names a link; without it the panel is at the same port of
		// its public address
		_, port, _ := net.SplitHostPort(jc.Addr)
		addr = net.JoinHostPort(jc.Link.Remote, port)
	}
	if h, _, _ := net.SplitHostPort(addr); hasLocalIPv4(h) {
		return &JoinError{Key: "joinErrSelf"}
	}
	jr, err := redeem(ctx, client, addr, code, pub, directTry)
	var joined *bool
	switch {
	case err == nil:
		jc.Addr, jc.Link = addr, nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, new(*refusedError)):
		return err
	case jc.Link == nil:
		return &JoinError{Key: "joinErrReach", Detail: err.Error()}
	default:
		// filtered on the way: build the GRE link and reach the main panel through it
		fmt.Fprintf(out, "Direct connection did not work (%v); building a link\n", err)
		direct := err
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
			return &JoinError{Key: "joinErrWrongIP", Detail: jc.Link.Local}
		}
		applyNodeCtl(jc.Link)
		ok := false
		defer func() {
			if !ok {
				applyNodeCtl(nil) // a failed join leaves nothing behind
			}
		}()
		if st := ctlLinks.Status(); len(st) == 0 || !st[0].Up {
			msg := "unknown error"
			if len(st) > 0 && st[0].Error != "" {
				msg = st[0].Error
			}
			return fmt.Errorf("cannot build the link to the main panel: %s", msg)
		}
		(&FirewallService{}).Sync()
		fmt.Fprintf(out, "Link to the main panel is up (%s)\n", jc.Link.Name)
		joined = &ok
		// the first packets open the way in both directions, so a few tries
		for end := time.Now().Add(linkTry); ; {
			if jr, err = redeem(ctx, client, jc.Addr, code, pub, directTry); err == nil {
				break
			}
			if errors.As(err, new(*refusedError)) {
				return err
			}
			if time.Now().After(end) {
				return &JoinError{Key: "joinErrBoth", Detail: "direct: " + direct.Error() + "; GRE: " + err.Error()}
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
	}
	base := "https://" + jc.Addr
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

// Leaving happens here at once; telling the main panel must never hold it up,
// because an unreachable main panel is a common reason to leave. The goodbye
// goes on in the background and keeps the link to the main panel until then.
var (
	leaveMu     sync.Mutex
	byeMu       sync.Mutex
	byeCancel   context.CancelFunc
	byeDone     chan struct{}
	byeRetry    = 2 * time.Second
	byeTryLimit = 10 * time.Second
)

// stopGoodbye ends a goodbye that is still going on and waits for its cleanup.
func stopGoodbye() {
	byeMu.Lock()
	cancel, done := byeCancel, byeDone
	byeMu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// LeaveCluster takes this server out of its network: its identity, routes and
// tunnels are gone when it returns. The main panel is told for up to total,
// and the answer is awaited for up to wait; confirmed=false means there was
// none yet, so the server may still have to be removed there by hand.
func LeaveCluster(wait, total time.Duration) (confirmed bool, err error) {
	leaveMu.Lock()
	defer leaveMu.Unlock()
	id := LoadNodeIdentity()
	if id == nil {
		return true, nil // already out (a second click)
	}
	StopNodeAgent()
	// everything the goodbye needs is read before the files go
	var client *http.Client
	if pair, e := tls.LoadX509KeyPair(filepath.Join(nodeDir(), "cert.pem"), filepath.Join(nodeDir(), "key.pem")); e == nil {
		pool := x509.NewCertPool()
		if caPEM, e := os.ReadFile(filepath.Join(nodeDir(), "ca.pem")); e == nil {
			pool.AppendCertsFromPEM(caPEM)
		}
		client = clusterClient(pinnedTLS(id.Pin, pool, &pair))
	}
	if err := endMirror(true); err != nil {
		return false, err // its own configs come back first
	}
	relays.Apply(nil)
	carries.Apply(nil)
	tunnels.Apply(nil)
	if client == nil {
		applyNodeCtl(nil)
		return false, os.RemoveAll(nodeDir())
	}
	if err := os.RemoveAll(nodeDir()); err != nil {
		return false, err
	}
	ctlLinks.keepManifest() // so the link is still cleaned up after a crash

	ctx, cancel := context.WithTimeout(context.Background(), total)
	done, told := make(chan struct{}), make(chan struct{})
	byeMu.Lock()
	byeCancel, byeDone = cancel, done
	byeMu.Unlock()
	go func() {
		defer close(done)
		defer cancel()
		if sayGoodbye(ctx, client, "https://"+id.Addr+"/v1/leave") {
			close(told)
		}
		dropNodeCtl()
	}()
	select {
	case <-told:
		return true, nil
	case <-done:
		// both may be ready at once
		select {
		case <-told:
			return true, nil
		default:
			return false, nil
		}
	case <-time.After(wait):
		return false, nil
	}
}

func sayGoodbye(ctx context.Context, client *http.Client, url string) bool {
	for try := 1; ; try++ {
		rctx, cancel := context.WithTimeout(ctx, byeTryLimit)
		st, err := postJSON(rctx, client, url, struct{}{}, nil)
		cancel()
		if err == nil && (st == http.StatusOK || st == http.StatusForbidden) {
			logger.Info("server network: left; the main panel knows")
			return true
		}
		if try == 1 {
			logger.Warningf("server network: left, but the main panel did not answer yet (status %d): %v", st, err)
		}
		select {
		case <-ctx.Done():
			logger.Warning("server network: the main panel was not told that this server left; remove it there by hand")
			return false
		case <-time.After(byeRetry):
		}
	}
}

// dropNodeCtl removes the link to the former main panel and its record.
func dropNodeCtl() {
	applyNodeCtl(nil)
	if LoadNodeIdentity() == nil {
		_ = os.Remove(filepath.Join(nodeDir(), ctlLinks.manifest()))
		_ = os.Remove(nodeDir()) // only when empty
	}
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
		cleanupLeftCtl()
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
	caPEM, err := os.ReadFile(filepath.Join(nodeDir(), "ca.pem"))
	if err != nil {
		logger.Warning("server network: cannot load CA: ", err)
		return
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	pair, err := loadNodePair(pool)
	if err != nil {
		logger.Warning("server network: cannot load node certificate: ", err)
		return
	}
	cfg := pinnedTLS(id.Pin, pool, nil)
	cfg.GetClientCertificate = pair.get
	client, bare := clusterClient(cfg), clusterClient(pinnedTLS(id.Pin, pool, nil))
	// while the main panel cannot be reached at its address, every other try
	// goes over a tunnel that leads to it
	var through atomic.Bool
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if through.Load() {
			if c, err := carries.dialMain(ctx); err == nil {
				return c, nil
			}
		}
		return (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, network, addr)
	}
	client.Transport.(*http.Transport).DialContext, bare.Transport.(*http.Transport).DialContext = dial, dial
	url := "https://" + id.Addr + "/v1/heartbeat"
	// the plan from last time starts right away, even if the main panel is
	// unreachable, but only until its saved deadline (a restart never extends it)
	ctl := loadNodeCtl() // the link to the main panel comes first
	applyNodeCtl(ctl)
	plan := loadPlan(id)
	running := []RelaySpec{}
	carry := func() { // what may run now, by whoever's word
		now := time.Now()
		if plan.keepTunnels(now, MirrorOn()) {
			tunnels.Apply(plan.Tunnels) // tunnels first, then the routes that use them
			carries.Apply(plan.Carries)
		} else {
			carries.Apply(nil)
			tunnels.Apply(nil)
		}
		if act := plan.active(now); !relaysEqual(act, running) {
			for _, r := range running {
				if now.After(plan.until[r.ID]) && slices.ContainsFunc(plan.Relays, func(x RelaySpec) bool { return x.ID == r.ID }) {
					logger.Warningf("server network: route %d stopped: neither the main panel nor the backup stands by it any more", r.ID)
				}
			}
			relays.Apply(act)
			running = act
		}
	}
	carry()
	lastSaved := time.Time{}
	saveDue := false
	mirrorAgent.start(client, "https://"+id.Addr)
	defer mirrorAgent.stop()
	start := time.Now()
	fail := 0
	logger.Infof("server network: reporting to the main panel as %q", id.Name)
	for {
		if ctl != nil {
			applyNodeCtl(ctl) // rebuilt if it disappeared (reboot, someone removed it)
		}
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		slim := Slim()
		var lists *ListsReport
		if !slim {
			lists = listsReport()
		}
		info, _ := json.Marshal(map[string]any{
			"uptime":   int64(time.Since(start).Seconds()),
			"goMem":    ms.Sys,
			"xray":     (&XrayService{}).IsXrayRunning(),
			"publicIp": localPublicIPv4(),
			"relays":   firstRelays(relays.Status(), 100),
			"tunnels":  tunnels.Status(),
			"update":   updater.report(),
			"ports":    ownPorts(),
			"slim":     slim,
			"lists":    lists,
			"cover":    coverReport(id, plan.Tunnels),
			"mirror":   mirrorAgent.report(),
			"net":      ownMeter(),
			"serve":    ownLook.get(),
			"moves":    true,
		})
		rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		var resp heartbeatResponse
		seen := reach.report()
		st, err := postJSON(rctx, client, url, heartbeatRequest{Version: config.GetVersion(), Info: info, Reach: seen}, &resp)
		cancel()
		if err == nil && st == http.StatusOK && resp.Moved != nil && followMove(ctx, id, resp.Moved, plan, cfg) {
			go StartNodeAgent() // it waits for this one to end
			return
		}
		switch {
		case ctx.Err() != nil:
			return
		case err == nil && st == http.StatusOK && resp.Status == "ok":
			setAgentStat(true, "")
			if host, _, err := net.SplitHostPort(id.Addr); err == nil && !through.Load() {
				ctlHeard.note(host)
			}
			if fail >= 3 {
				logger.Info("server network: main panel reachable again")
			}
			fail = 0
			confirmPanel()
			if resp.Cert != "" {
				if ok, err := pair.take(resp.Cert); err != nil {
					logger.Warning("server network: the new certificate is not usable: ", err)
				} else if ok {
					logger.Info("server network: this server has a new certificate")
					client.CloseIdleConnections()
				}
			}
			reach.delivered(seen, resp.Reach, resp.Watch)
			updater.obey(resp.Update, client, "https://"+id.Addr)
			followOwn(resp.Own)
			ownLook.obey(resp.Serve)
			mirrorAgent.follow(resp.Mirror, client, "https://"+id.Addr)
			if !Slim() {
				takeLinks(resp.Links)
				followLists(resp.Lists)
			}
			// only a complete plan (routes and tunnels) counts; anything else changes nothing
			if resp.Relays != nil && resp.Tunnels != nil {
				if !relaysEqual(*resp.Relays, plan.Relays) || !tunnelsEqual(*resp.Tunnels, plan.Tunnels) || !carriesEqual(resp.Carries, plan.Carries) {
					saveDue = true
					logger.Infof("server network: %d route(s), %d tunnel(s) from the main panel", len(*resp.Relays), len(*resp.Tunnels))
				}
				plan.set(*resp.Relays, *resp.Tunnels, resp.Carries, time.Now())
				carry() // also rebuilds anything that disappeared
				// save changes at once, and renew the offline allowance now and then
				if saveDue || plan.unsaved || time.Since(lastSaved) > 10*time.Minute {
					if err := plan.save(id); err != nil {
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
			carries.Apply(nil)
			tunnels.Apply(nil)
			applyNodeCtl(nil)
			_ = saveNodeCtl(nil)
			mirrorAgent.stop()
			if err := endMirror(true); err != nil {
				logger.Warning("backup: ", err)
			}
			forgetOwn()
			if err := (&nodePlan{}).save(id); err != nil {
				logger.Warning("server network: cannot clear saved routes: ", err)
			}
			return
		default:
			fail++
			if err != nil {
				through.Store(!through.Load())
				client.CloseIdleConnections()
			}
			msg := fmt.Sprintf("HTTP %d", st)
			if err != nil {
				msg = err.Error()
				if pair.over() || strings.Contains(msg, "expired certificate") {
					rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
					again := pair.comeBack(rctx, bare, id)
					cancel()
					if again == nil {
						logger.Info("server network: the certificate had ended, this server has a new one")
						client.CloseIdleConnections()
						continue
					}
					msg = "the certificate of this server has ended: " + again.Error()
				}
			}
			setAgentStat(false, msg)
			if fail == 3 {
				logger.Warningf("server network: cannot reach the main panel (status %d): %v", st, err)
			}
		}
		if fail > 0 {
			if len(plan.Relays) > 0 {
				plan.ask(ctx)
			}
			carry()
			// a no is saved at once: after a restart nobody may be there to repeat it
			if plan.unsaved || time.Since(lastSaved) > 10*time.Minute {
				if err := plan.save(id); err != nil {
					logger.Warning("server network: cannot save routes, will retry: ", err)
				} else {
					lastSaved = time.Now()
				}
			}
			setAgentEnd(plan.end())
			setAgentMax(plan.limit())
		}
		wait := 20 * time.Second
		if fail > 0 {
			wait = time.Duration(min(fail*10, 40)) * time.Second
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
	End    int64  `json:"end,omitempty"` // the main panel is silent: its routes go on until then
	Max    int64  `json:"max,omitempty"` // and at most until then, as long as the backup stands by them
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

func setAgentEnd(t time.Time) {
	agentStatMu.Lock()
	defer agentStatMu.Unlock()
	agentStat.End = max(unixOr0(t), 0)
}

func setAgentMax(t time.Time) {
	agentStatMu.Lock()
	defer agentStatMu.Unlock()
	agentStat.Max = max(unixOr0(t), 0)
}

func GetAgentStat() AgentStat {
	agentStatMu.Lock()
	defer agentStatMu.Unlock()
	return agentStat
}
