package service

// Multi-server network ("cluster"): the main panel acts as the controller.
// It owns a private certificate authority, hands out single-use join codes,
// and accepts heartbeats from approved nodes over mutual TLS.
//
// Joining is two-sided: the new server redeems the code and shows a
// fingerprint of its own key; the owner compares it in the panel and
// approves. Only then does the node receive a certificate.

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	mrand "math/rand"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

const (
	keyClusterEnable = "clusterEnable"
	keyClusterPort   = "clusterPort"
	keyClusterHost   = "clusterHost"
	keyClusterID     = "clusterId"
	keyClusterCAKey  = "clusterCAKey"
	keyClusterCACert = "clusterCACert"
	keyClusterTLSKey = "clusterTLSKey"
	keyClusterTLSCrt = "clusterTLSCert"
	keySelfName      = "nodeSelfName"
	keySelfRole      = "nodeSelfRole"

	inviteTTL      = 15 * time.Minute
	nodeCertTTL    = 365 * 24 * time.Hour
	controllerName = "shabah-controller"
	joinCodePrefix = "SHJ1."
	maxNameRunes   = 40
	proofDomain    = "SHJ1-proof"
)

var (
	ErrClusterOff     = errors.New("the server network is not enabled on this panel")
	ErrBadCode        = errors.New("the join code is not valid")
	ErrCodeExpired    = errors.New("the join code has expired")
	ErrCodeUsed       = errors.New("the join code was already used by another server")
	ErrNodeUnknown    = errors.New("unknown server")
	ErrNodeNotPending = errors.New("this server is not waiting for approval")
	validRoles        = map[string]bool{"entry": true, "exit": true, "backup": true}
	clusterMu         sync.Mutex
)

// JoinCode is the decoded content of a join code.
type JoinCode struct {
	V       int    `json:"v"`
	Cluster string `json:"cluster"`
	Node    string `json:"node"`
	Role    string `json:"role"`
	Addr    string `json:"addr"`
	Pin     string `json:"pin"`
	Exp     int64  `json:"exp"`
	Nonce   string `json:"nonce"`
}

type ClusterService struct {
	settingService SettingService
}

// ---------- settings helpers ----------

func (s *ClusterService) Enabled() bool {
	v, _ := s.settingService.getBool(keyClusterEnable)
	return v
}

func (s *ClusterService) Port() int {
	p, _ := s.settingService.getInt(keyClusterPort)
	return p
}

func (s *ClusterService) SelfName() string {
	n, _ := s.settingService.getString(keySelfName)
	if n == "" {
		if h, err := os.Hostname(); err == nil {
			n = h
		} else {
			n = "main"
		}
	}
	return n
}

func (s *ClusterService) SelfRole() string {
	r, _ := s.settingService.getString(keySelfRole)
	if !validRoles[r] {
		r = "exit"
	}
	return r
}

func (s *ClusterService) SetSelf(name, role string) error {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > maxNameRunes {
		return errors.New("name must be 1 to 40 characters")
	}
	if !validRoles[role] {
		return errors.New("unknown role")
	}
	if err := s.settingService.setString(keySelfName, name); err != nil {
		return err
	}
	return s.settingService.setString(keySelfRole, role)
}

// Host is the address nodes use to reach this panel's cluster port.
func (s *ClusterService) Host() string {
	h, _ := s.settingService.getString(keyClusterHost)
	if h != "" {
		return h
	}
	return detectPublicIP()
}

func (s *ClusterService) SetHost(h string) error {
	h = strings.TrimSpace(h)
	if h != "" && net.ParseIP(h) == nil {
		if _, err := url.Parse("https://" + h); err != nil || strings.ContainsAny(h, "/:@ ") {
			return errors.New("enter an IP address or a domain name")
		}
	}
	return s.settingService.setString(keyClusterHost, h)
}

func detectPublicIP() string {
	c, err := net.DialTimeout("udp", "1.1.1.1:53", 2*time.Second)
	if err != nil {
		return ""
	}
	defer c.Close()
	if a, ok := c.LocalAddr().(*net.UDPAddr); ok {
		return a.IP.String()
	}
	return ""
}

// ---------- certificate authority ----------

func randomSerial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	return n
}

func pemEncode(typ string, der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}))
}

func parseEd25519Key(p string) (ed25519.PrivateKey, error) {
	b, _ := pem.Decode([]byte(p))
	if b == nil {
		return nil, errors.New("bad key")
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, err
	}
	ek, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("not an ed25519 key")
	}
	return ek, nil
}

func parseCert(p string) (*x509.Certificate, error) {
	b, _ := pem.Decode([]byte(p))
	if b == nil {
		return nil, errors.New("bad certificate")
	}
	return x509.ParseCertificate(b.Bytes)
}

// ensureCA creates the cluster identity, CA and controller certificate once.
func (s *ClusterService) ensureCA() error {
	clusterMu.Lock()
	defer clusterMu.Unlock()
	if v, _ := s.settingService.getString(keyClusterCACert); v != "" {
		return nil
	}
	idb := make([]byte, 6)
	_, _ = rand.Read(idb)
	clusterID := "shabah-" + hex.EncodeToString(idb)

	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	now := time.Now()
	caTpl := &x509.Certificate{
		SerialNumber:          randomSerial(),
		Subject:               pkix.Name{CommonName: clusterID + " CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(20, 0, 0),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, caPub, caKey)
	if err != nil {
		return err
	}
	caCert, _ := x509.ParseCertificate(caDER)

	srvPub, srvKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	srvTpl := &x509.Certificate{
		SerialNumber: randomSerial(),
		Subject:      pkix.Name{CommonName: controllerName},
		DNSNames:     []string{controllerName},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(20, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTpl, caCert, srvPub, caKey)
	if err != nil {
		return err
	}
	caKeyDER, _ := x509.MarshalPKCS8PrivateKey(caKey)
	srvKeyDER, _ := x509.MarshalPKCS8PrivateKey(srvKey)

	port := 20000 + mrand.Intn(40000)
	for _, kv := range [][2]string{
		{keyClusterID, clusterID},
		{keyClusterCAKey, pemEncode("PRIVATE KEY", caKeyDER)},
		{keyClusterCACert, pemEncode("CERTIFICATE", caDER)},
		{keyClusterTLSKey, pemEncode("PRIVATE KEY", srvKeyDER)},
		{keyClusterTLSCrt, pemEncode("CERTIFICATE", srvDER)},
	} {
		if err := s.settingService.setString(kv[0], kv[1]); err != nil {
			return err
		}
	}
	if p, _ := s.settingService.getInt(keyClusterPort); p == 0 {
		if err := s.settingService.setInt(keyClusterPort, port); err != nil {
			return err
		}
	}
	return nil
}

func (s *ClusterService) caPair() (*x509.Certificate, ed25519.PrivateKey, error) {
	cp, _ := s.settingService.getString(keyClusterCACert)
	kp, _ := s.settingService.getString(keyClusterCAKey)
	c, err := parseCert(cp)
	if err != nil {
		return nil, nil, err
	}
	k, err := parseEd25519Key(kp)
	if err != nil {
		return nil, nil, err
	}
	return c, k, nil
}

// ControllerTLS returns the server certificate and its public-key pin.
func (s *ClusterService) ControllerTLS() (tls.Certificate, string, error) {
	cp, _ := s.settingService.getString(keyClusterTLSCrt)
	kp, _ := s.settingService.getString(keyClusterTLSKey)
	pair, err := tls.X509KeyPair([]byte(cp), []byte(kp))
	if err != nil {
		return pair, "", err
	}
	leaf, err := parseCert(cp)
	if err != nil {
		return pair, "", err
	}
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	return pair, base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

func (s *ClusterService) CAPool() (*x509.CertPool, error) {
	c, _, err := s.caPair()
	if err != nil {
		return nil, err
	}
	p := x509.NewCertPool()
	p.AddCert(c)
	return p, nil
}

// ---------- invitations ----------

func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > maxNameRunes {
		return "", errors.New("name must be 1 to 40 characters")
	}
	return name, nil
}

func codeHash(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

type Invitation struct {
	Code      string `json:"code"`
	Command   string `json:"command"`
	ExpiresAt int64  `json:"expiresAt"`
}

// Invite enables the network if needed and returns a single-use join code.
func (s *ClusterService) Invite(name, role, host string) (*Invitation, error) {
	name, err := cleanName(name)
	if err != nil {
		return nil, err
	}
	if !validRoles[role] {
		return nil, errors.New("unknown role")
	}
	if name == s.SelfName() {
		return nil, errors.New("this name is already used by this server")
	}
	db := database.GetDB()
	var n int64
	db.Model(&model.Node{}).Where("name = ? AND status <> ?", name, "revoked").Count(&n)
	if n > 0 {
		return nil, errors.New("a server with this name already exists")
	}
	if host != "" {
		if err := s.SetHost(host); err != nil {
			return nil, err
		}
	}
	if err := s.ensureCA(); err != nil {
		return nil, err
	}
	if !s.Enabled() {
		if err := s.settingService.setBool(keyClusterEnable, true); err != nil {
			return nil, err
		}
	}
	if err := StartClusterServer(); err != nil {
		return nil, err
	}
	_, pin, err := s.ControllerTLS()
	if err != nil {
		return nil, err
	}
	h := s.Host()
	if h == "" {
		return nil, errors.New("could not detect this server's public address, enter it manually")
	}
	nonce := make([]byte, 32)
	_, _ = rand.Read(nonce)
	cid, _ := s.settingService.getString(keyClusterID)
	exp := time.Now().Add(inviteTTL).Unix()
	jc := JoinCode{
		V: 1, Cluster: cid, Node: name, Role: role,
		Addr:  net.JoinHostPort(h, strconv.Itoa(s.Port())),
		Pin:   pin,
		Exp:   exp,
		Nonce: base64.RawURLEncoding.EncodeToString(nonce),
	}
	raw, _ := json.Marshal(jc)
	code := joinCodePrefix + base64.RawURLEncoding.EncodeToString(raw)
	inv := &model.NodeInvite{Name: name, Role: role, CodeHash: codeHash(code), ExpiresAt: exp, CreatedAt: time.Now().Unix()}
	if err := db.Create(inv).Error; err != nil {
		return nil, err
	}
	(&FirewallService{}).SyncAsync()
	cmd := "bash <(curl -Ls https://raw.githubusercontent.com/SandBaad/Shabah/main/install.sh) --join " + code
	return &Invitation{Code: code, Command: cmd, ExpiresAt: exp}, nil
}

// ParseJoinCode decodes and checks the format of a join code.
func ParseJoinCode(code string) (*JoinCode, error) {
	code = strings.TrimSpace(code)
	if len(code) > 2048 || !strings.HasPrefix(code, joinCodePrefix) {
		return nil, ErrBadCode
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(code, joinCodePrefix))
	if err != nil {
		return nil, ErrBadCode
	}
	var jc JoinCode
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&jc); err != nil || jc.V != 1 || !validRoles[jc.Role] || jc.Addr == "" || jc.Pin == "" {
		return nil, ErrBadCode
	}
	return &jc, nil
}

// ---------- node registry ----------

func Fingerprint(pub []byte) string {
	sum := sha256.Sum256(pub)
	h := strings.ToUpper(hex.EncodeToString(sum[:8]))
	return h[0:4] + "-" + h[4:8] + "-" + h[8:12] + "-" + h[12:16]
}

// Redeem is called by a new server presenting a join code and its public key.
func (s *ClusterService) Redeem(code string, pub ed25519.PublicKey) (*model.Node, error) {
	if !s.Enabled() {
		return nil, ErrClusterOff
	}
	if len(pub) != ed25519.PublicKeySize {
		return nil, ErrBadCode
	}
	jc, err := ParseJoinCode(code)
	if err != nil {
		return nil, err
	}
	clusterMu.Lock()
	defer clusterMu.Unlock()
	db := database.GetDB()
	var inv model.NodeInvite
	if err := db.Where("code_hash = ?", codeHash(code)).First(&inv).Error; err != nil {
		return nil, ErrBadCode
	}
	if time.Now().Unix() > inv.ExpiresAt || time.Now().Unix() > jc.Exp {
		return nil, ErrCodeExpired
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	if inv.UsedBy != "" && inv.UsedBy != pubB64 {
		return nil, ErrCodeUsed
	}
	ch := make([]byte, 32)
	_, _ = rand.Read(ch)
	var node model.Node
	err = db.Where("name = ? AND status <> ?", inv.Name, "revoked").First(&node).Error
	if err == nil && node.PublicKey != pubB64 {
		return nil, ErrCodeUsed
	}
	if err != nil {
		node = model.Node{Name: inv.Name, Role: inv.Role, Status: "pending", CreatedAt: time.Now().Unix()}
	}
	node.PublicKey = pubB64
	node.Fingerprint = Fingerprint(pub)
	node.Challenge = base64.StdEncoding.EncodeToString(ch)
	if err := db.Save(&node).Error; err != nil {
		return nil, err
	}
	if inv.UsedBy == "" {
		if err := db.Model(&inv).Update("used_by", pubB64).Error; err != nil {
			return nil, err
		}
	}
	return &node, nil
}

// Collect returns the node certificate once the owner has approved it.
// ok=false with nil error means "still waiting for approval".
func (s *ClusterService) Collect(nodeID int, pub ed25519.PublicKey, sig []byte) (certPEM, caPEM string, ok bool, err error) {
	db := database.GetDB()
	var node model.Node
	if err := db.First(&node, nodeID).Error; err != nil {
		return "", "", false, ErrNodeUnknown
	}
	if node.PublicKey != base64.StdEncoding.EncodeToString(pub) {
		return "", "", false, ErrNodeUnknown
	}
	ch, _ := base64.StdEncoding.DecodeString(node.Challenge)
	if !ed25519.Verify(pub, append([]byte(proofDomain), ch...), sig) {
		return "", "", false, errors.New("proof of key ownership failed")
	}
	switch node.Status {
	case "pending":
		return "", "", false, nil
	case "revoked":
		return "", "", false, errors.New("this server was removed from the network")
	}
	ca, caKey, err := s.caPair()
	if err != nil {
		return "", "", false, err
	}
	cid, _ := s.settingService.getString(keyClusterID)
	u, _ := url.Parse(fmt.Sprintf("spiffe://%s/%s/%d", cid, node.Role, node.Id))
	serial := randomSerial()
	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: fmt.Sprintf("node-%d", node.Id)},
		URIs:         []*url.URL{u},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(nodeCertTTL),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, pub, caKey)
	if err != nil {
		return "", "", false, err
	}
	// one live certificate per node: a re-collect replaces the serial
	if err := db.Model(&node).Updates(map[string]any{"serial": serial.String(), "challenge": ""}).Error; err != nil {
		return "", "", false, err
	}
	return pemEncode("CERTIFICATE", der), pemEncode("CERTIFICATE", ca.Raw), true, nil
}

func (s *ClusterService) Approve(id int) error {
	db := database.GetDB()
	var node model.Node
	if err := db.First(&node, id).Error; err != nil {
		return ErrNodeUnknown
	}
	if node.Status != "pending" {
		return ErrNodeNotPending
	}
	return db.Model(&node).Update("status", "active").Error
}

func (s *ClusterService) Remove(id int) error {
	db := database.GetDB()
	var node model.Node
	if err := db.First(&node, id).Error; err != nil {
		return ErrNodeUnknown
	}
	if node.Status == "pending" {
		return db.Delete(&node).Error
	}
	return db.Model(&node).Updates(map[string]any{"status": "revoked", "serial": ""}).Error
}

func (s *ClusterService) Rename(id int, name, role string) error {
	name, err := cleanName(name)
	if err != nil {
		return err
	}
	if !validRoles[role] {
		return errors.New("unknown role")
	}
	db := database.GetDB()
	return db.Model(&model.Node{}).Where("id = ?", id).Updates(map[string]any{"name": name, "role": role}).Error
}

// NodeFromCert maps a verified client certificate to an active node.
func (s *ClusterService) NodeFromCert(cert *x509.Certificate) (*model.Node, error) {
	var node model.Node
	if err := database.GetDB().Where("serial = ? AND status = ?", cert.SerialNumber.String(), "active").First(&node).Error; err != nil {
		return nil, ErrNodeUnknown
	}
	return &node, nil
}

func (s *ClusterService) RecordHeartbeat(node *model.Node, addr string, version string, info []byte) error {
	if len(info) > 4096 {
		info = info[:4096]
	}
	return database.GetDB().Model(node).Updates(map[string]any{
		"last_seen": time.Now().Unix(), "address": addr, "version": version, "info": string(info),
	}).Error
}

// ClusterView is what the servers page shows.
type ClusterView struct {
	Enabled bool           `json:"enabled"`
	Port    int            `json:"port"`
	Host    string         `json:"host"`
	Self    map[string]any `json:"self"`
	Nodes   []model.Node   `json:"nodes"`
	Now     int64          `json:"now"`
}

func (s *ClusterService) View() (*ClusterView, error) {
	var nodes []model.Node
	if err := database.GetDB().Where("status <> ?", "revoked").Order("id").Find(&nodes).Error; err != nil {
		return nil, err
	}
	// expired, never-redeemed codes are of no use; drop them quietly
	database.GetDB().Where("expires_at < ? AND used_by = ?", time.Now().Add(-time.Hour).Unix(), "").Delete(&model.NodeInvite{})
	return &ClusterView{
		Enabled: s.Enabled(),
		Port:    s.Port(),
		Host:    s.Host(),
		Self:    map[string]any{"name": s.SelfName(), "role": s.SelfRole()},
		Nodes:   nodes,
		Now:     time.Now().Unix(),
	}, nil
}
