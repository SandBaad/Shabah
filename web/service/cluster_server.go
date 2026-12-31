package service

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
)

var (
	clusterSrvMu   sync.Mutex
	clusterSrv     *http.Server
	clusterCleanup context.CancelFunc
)

// ---------- request budgets (separate from the admin login guard) ----------

type budget struct {
	mu     sync.Mutex
	hits   map[string]*window
	limit  int
	period time.Duration
}

type window struct {
	start time.Time
	n     int
}

func newBudget(limit int, period time.Duration) *budget {
	return &budget{hits: map[string]*window{}, limit: limit, period: period}
}

// take records one use for key and reports whether it is still within budget.
func (b *budget) take(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if len(b.hits) > 10000 { // never grow without bound
		b.hits = map[string]*window{}
	}
	w := b.hits[key]
	if w == nil || now.Sub(w.start) > b.period {
		w = &window{start: now}
		b.hits[key] = w
	}
	w.n++
	return w.n <= b.limit
}

func (b *budget) exceeded(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.hits[key]
	return w != nil && time.Since(w.start) <= b.period && w.n >= b.limit
}

var (
	joinBudget     = newBudget(20, time.Minute)   // join requests per IP
	joinFailBudget = newBudget(5, 15*time.Minute) // wrong codes per IP
	pollBudget     = newBudget(40, time.Minute)   // polls per IP (one every 4 s is 15)
	globalBudget   = newBudget(600, time.Minute)  // all unauthenticated requests
)

func tooMany(w http.ResponseWriter, seconds int) {
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeJSON(w, http.StatusTooManyRequests, map[string]string{"status": "busy"})
}

func unavailable(w http.ResponseWriter, err error) {
	logger.Warning("server network: temporary error: ", err)
	w.Header().Set("Retry-After", "30")
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
}

// StartClusterServer opens the cluster port if the network is enabled.
// It is safe to call more than once.
func StartClusterServer() error {
	clusterSrvMu.Lock()
	defer clusterSrvMu.Unlock()
	cs := &ClusterService{}
	if clusterSrv != nil && clusterCleanup == nil && cs.Enabled() { // showed the way until now
		_ = clusterSrv.Close()
		clusterSrv = nil
	}
	if clusterSrv != nil {
		return nil
	}
	if !cs.Enabled() {
		srv, err := movedServer()
		if srv == nil || err != nil {
			return err
		}
		ln, err := net.Listen("tcp", ":"+strconv.Itoa(cs.Port()))
		if err != nil {
			return err
		}
		clusterSrv = srv
		go func() { _ = srv.ServeTLS(ln, "", "") }()
		return nil
	}
	pair, _, err := cs.ControllerTLS()
	if err != nil {
		return err
	}
	pool, err := cs.CAPool()
	if err != nil {
		return err
	}
	h := &clusterHandler{cs: cs}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/join", h.join)
	mux.HandleFunc("/v1/join/poll", h.poll)
	mux.HandleFunc("/v1/heartbeat", h.heartbeat)
	mux.HandleFunc("/v1/renew", h.renew)
	mux.HandleFunc("/v1/leave", h.leave)
	mux.HandleFunc("/v1/mirror", h.mirror)
	mux.HandleFunc("/v1/file/", h.serveFile)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	srv := &http.Server{
		Addr:    ":" + strconv.Itoa(cs.Port()),
		Handler: mux,
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{pair},
			ClientAuth:   tls.VerifyClientCertIfGiven,
			ClientCAs:    pool,
		},
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       20 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          nil,
	}
	// listen addresses: empty = all; otherwise e.g. "172.17.2.2,172.17.1.2" so
	// the network port is reachable only through existing private links
	var lns []net.Listener
	for _, a := range cs.ListenAddrs() {
		ln, err := net.Listen("tcp", net.JoinHostPort(a, strconv.Itoa(cs.Port())))
		if err != nil {
			for _, l := range lns {
				l.Close()
			}
			return err
		}
		lns = append(lns, ln)
	}
	clusterSrv = srv
	ctx, cancel := context.WithCancel(context.Background())
	clusterCleanup = cancel
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		n := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				n++
				if n%5 == 0 {
					cs.Cleanup()
					cleanUpdateDir(14 * 24 * time.Hour)
				}
				// keep this server's own tunnels and routes reconciled
				(&RelayService{}).ApplySelf()
				(&TunnelService{}).ApplyCtlLinks()
				SyncShareAddresses()
				ensureMirrorPairs()
				(&RolloutService{}).Tick()
			}
		}
	}()
	for _, ln := range lns {
		go func(ln net.Listener) {
			if err := srv.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Warning("server network listener stopped: ", err)
			}
		}(ln)
	}
	logger.Infof("server network listening on port %d", cs.Port())
	clusterStart.Go(func() { (&TunnelService{}).ApplyCtlLinks() })
	return nil
}

// clusterStart is the work started along with the server that may outlast it.
var clusterStart sync.WaitGroup

func StopClusterServer() {
	clusterSrvMu.Lock()
	defer clusterSrvMu.Unlock()
	if clusterCleanup != nil {
		clusterCleanup()
		clusterCleanup = nil
	}
	if clusterSrv != nil {
		_ = clusterSrv.Close()
		clusterSrv = nil
	}
}

type clusterHandler struct {
	cs   *ClusterService
	asks renewAsks
}

func remoteIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	body := http.MaxBytesReader(w, r.Body, 128<<10)
	dec := json.NewDecoder(body) // unknown fields are ignored so newer nodes can talk to older panels
	if err := dec.Decode(v); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return false
	}
	_, _ = io.Copy(io.Discard, body)
	return true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type joinRequest struct {
	Code      string `json:"code"`
	PublicKey string `json:"publicKey"`
}

type joinResponse struct {
	NodeID      int    `json:"nodeId"`
	Challenge   string `json:"challenge"`
	Fingerprint string `json:"fingerprint"`
}

func (h *clusterHandler) join(w http.ResponseWriter, r *http.Request) {
	ip := remoteIP(r)
	if !globalBudget.take("all") || !joinBudget.take(ip) || joinFailBudget.exceeded(ip) {
		tooMany(w, 60)
		return
	}
	var req joinRequest
	if !readJSON(w, r, &req) {
		return
	}
	pub, err := base64.StdEncoding.DecodeString(req.PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		http.Error(w, "bad key", http.StatusBadRequest)
		return
	}
	node, err := h.cs.Redeem(req.Code, ed25519.PublicKey(pub))
	if err != nil {
		if !IsRefusal(err) {
			unavailable(w, err)
			return
		}
		joinFailBudget.take(ip)
		logger.Infof("server network: join refused from %s: %v", ip, err)
		writeJSON(w, http.StatusForbidden, map[string]string{"status": "refused", "error": err.Error()})
		return
	}
	logger.Infof("server network: %q (%s) is waiting for approval, fingerprint %s", node.Name, ip, node.Fingerprint)
	writeJSON(w, http.StatusOK, joinResponse{NodeID: node.Id, Challenge: node.Challenge, Fingerprint: node.Fingerprint})
}

type pollRequest struct {
	NodeID    int    `json:"nodeId"`
	PublicKey string `json:"publicKey"`
	Signature string `json:"signature"`
}

type pollResponse struct {
	Status string `json:"status"`
	Cert   string `json:"cert,omitempty"`
	CA     string `json:"ca,omitempty"`
	Error  string `json:"error,omitempty"`
}

func (h *clusterHandler) poll(w http.ResponseWriter, r *http.Request) {
	if !globalBudget.take("all") || !pollBudget.take(remoteIP(r)) {
		tooMany(w, 20)
		return
	}
	var req pollRequest
	if !readJSON(w, r, &req) {
		return
	}
	pub, err1 := base64.StdEncoding.DecodeString(req.PublicKey)
	sig, err2 := base64.StdEncoding.DecodeString(req.Signature)
	if err1 != nil || err2 != nil || len(pub) != ed25519.PublicKeySize {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	cert, ca, ok, err := h.cs.Collect(req.NodeID, ed25519.PublicKey(pub), sig)
	switch {
	case err != nil && IsRefusal(err):
		writeJSON(w, http.StatusForbidden, pollResponse{Status: "refused", Error: err.Error()})
	case err != nil:
		unavailable(w, err)
	case !ok:
		writeJSON(w, http.StatusAccepted, pollResponse{Status: "pending"})
	default:
		dropUnusedLink(req.NodeID, remoteIP(r)) // it came without the link
		writeJSON(w, http.StatusOK, pollResponse{Status: "approved", Cert: cert, CA: ca})
	}
}

type heartbeatRequest struct {
	Version string          `json:"version"`
	Info    json.RawMessage `json:"info"`
	Reach   *ReachReport    `json:"reach,omitempty"`
}

type heartbeatResponse struct {
	Status  string `json:"status"` // ok | revoked | moved
	Name    string `json:"name,omitempty"`
	Role    string `json:"role,omitempty"`
	Version string `json:"version,omitempty"`
	// routes this server must run; nil from older main panels means "no change"
	Relays  *[]RelaySpec  `json:"relays,omitempty"`
	Tunnels *[]TunnelSpec `json:"tunnels,omitempty"`
	Carries []CarrySpec   `json:"carries,omitempty"`
	// what this server must install now, if anything
	Update *UpdateFile `json:"update,omitempty"`
	// this server stands in a country with filtering: test the way out from it
	Watch bool `json:"watch,omitempty"`
	// the connections it saw are of interest here
	Reach bool `json:"reach,omitempty"`
	// may this entry server have configs of its own; nil from older main panels
	Own *bool `json:"own,omitempty"`
	// when the main panel last updated every list
	Lists int64 `json:"lists,omitempty"`
	// where it gets them, if not from where they are by default
	Links *string `json:"links,omitempty"`
	// whether this server is the main server's backup, "" if not; nil from
	// older main panels
	Mirror *string `json:"mirror,omitempty"`
	// a new certificate for the same key, when the one in use ends soon
	Cert string `json:"cert,omitempty"`
	// the subscription moves: look from there where its name leads
	Serve *serveOrder `json:"serve,omitempty"`
	// the main panel is somewhere else now, or about to be
	Moved *movedTo `json:"moved,omitempty"`
}

// verifiedNode returns the node behind the client certificate, or writes
// the answer itself: 401 without a certificate, 403 only when the server was
// really removed, 503 when the panel cannot tell right now.
func (h *clusterHandler) verifiedNode(w http.ResponseWriter, r *http.Request) *nodeRef {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
		http.Error(w, "client certificate required", http.StatusUnauthorized)
		return nil
	}
	node, err := h.cs.NodeFromCert(r.TLS.VerifiedChains[0][0])
	if errors.Is(err, ErrNodeRevoked) {
		writeJSON(w, http.StatusForbidden, heartbeatResponse{Status: "revoked"})
		return nil
	}
	if err != nil {
		unavailable(w, err)
		return nil
	}
	return &nodeRef{node}
}

func (h *clusterHandler) heartbeat(w http.ResponseWriter, r *http.Request) {
	ref := h.verifiedNode(w, r)
	if ref == nil {
		return
	}
	var req heartbeatRequest
	if !readJSON(w, r, &req) {
		return
	}
	if err := h.cs.RecordHeartbeat(ref.Node, remoteIP(r), req.Version, req.Info); err != nil {
		unavailable(w, err)
		return
	}
	ctlHeard.note(remoteIP(r))
	reach.fromNode(ref.Id, req.Reach)
	pairReports.take(req.Info)
	if err := takeMeter(ref.Node, req.Info, time.Now()); err != nil {
		logger.Debug("server network: traffic of ", ref.Name, ": ", err) // the next one brings it along
	}
	specs, err := (&RelayService{}).SpecsFor(ref.Id)
	if err != nil {
		unavailable(w, err) // the node keeps its last routes
		return
	}
	tun, err := (&TunnelService{}).SpecsFor(ref.Id)
	if err != nil {
		unavailable(w, err)
		return
	}
	car, err := (&TunnelService{}).CarriesFor(ref.Id)
	if err != nil {
		unavailable(w, err)
		return
	}
	ros := &RolloutService{}
	var own *bool
	if ref.Role == "entry" {
		own = &ref.Own
	}
	writeJSON(w, http.StatusOK, heartbeatResponse{Status: "ok", Name: ref.Name, Role: ref.Role, Version: config.GetVersion(), Relays: &specs, Tunnels: &tun, Carries: car,
		Update: ros.OrderFor(ref.Id), Watch: ReachOn() && reach.insideOf(ref.Node), Reach: ReachOn(), Own: own, Lists: listsAsked(), Links: listLinksNow(), Mirror: &ref.Mirror,
		Cert: h.cs.renewalFor(ref.Id, r.TLS.VerifiedChains[0][0]), Serve: eyes.orderFor(ref.Node), Moved: handRun.way(ref.Id)})
	go ros.Tick()
}

func (h *clusterHandler) leave(w http.ResponseWriter, r *http.Request) {
	ref := h.verifiedNode(w, r)
	if ref == nil {
		return
	}
	var req struct{}
	if !readJSON(w, r, &req) {
		return
	}
	if err := h.cs.Leave(ref.Node); err != nil {
		unavailable(w, err)
		return
	}
	logger.Infof("server network: %q left the network", ref.Name)
	writeJSON(w, http.StatusOK, map[string]string{"status": "left"})
}

type nodeRef struct{ *model.Node }
