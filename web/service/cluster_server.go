package service

import (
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
	"github.com/alireza0/x-ui/logger"
)

var (
	clusterSrvMu sync.Mutex
	clusterSrv   *http.Server
)

// StartClusterServer opens the cluster port if the network is enabled.
// It is safe to call more than once.
func StartClusterServer() error {
	clusterSrvMu.Lock()
	defer clusterSrvMu.Unlock()
	if clusterSrv != nil {
		return nil
	}
	cs := &ClusterService{}
	if !cs.Enabled() {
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
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	clusterSrv = srv
	go func() {
		if err := srv.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warning("server network listener stopped: ", err)
		}
	}()
	logger.Infof("server network listening on port %d", cs.Port())
	return nil
}

func StopClusterServer() {
	clusterSrvMu.Lock()
	defer clusterSrvMu.Unlock()
	if clusterSrv != nil {
		_ = clusterSrv.Close()
		clusterSrv = nil
	}
}

type clusterHandler struct {
	cs *ClusterService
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
	body := http.MaxBytesReader(w, r.Body, 16<<10)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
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
	sec := &SecurityService{}
	ip := remoteIP(r)
	if locked, _ := sec.GuardCheck(ip); locked {
		http.Error(w, "too many attempts", http.StatusTooManyRequests)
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
		sec.GuardFail(ip)
		logger.Infof("server network: join refused from %s: %v", ip, err)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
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
	case err != nil:
		writeJSON(w, http.StatusForbidden, pollResponse{Status: "refused", Error: err.Error()})
	case !ok:
		writeJSON(w, http.StatusAccepted, pollResponse{Status: "pending"})
	default:
		writeJSON(w, http.StatusOK, pollResponse{Status: "approved", Cert: cert, CA: ca})
	}
}

type heartbeatRequest struct {
	Version string          `json:"version"`
	Info    json.RawMessage `json:"info"`
}

func (h *clusterHandler) heartbeat(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
		http.Error(w, "client certificate required", http.StatusUnauthorized)
		return
	}
	node, err := h.cs.NodeFromCert(r.TLS.VerifiedChains[0][0])
	if err != nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"status": "revoked"})
		return
	}
	var req heartbeatRequest
	if !readJSON(w, r, &req) {
		return
	}
	if err := h.cs.RecordHeartbeat(node, remoteIP(r), req.Version, req.Info); err != nil {
		http.Error(w, "storage error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "name": node.Name, "role": node.Role, "version": config.GetVersion()})
}
