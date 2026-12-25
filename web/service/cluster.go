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

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"

	"gorm.io/gorm"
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
	joinPendingTTL = 35 * time.Minute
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
	ErrNodeRevoked    = errors.New("this server was removed from the network")
	ErrProof          = errors.New("proof of key ownership failed")
	ErrRoleChange     = errors.New("the role is part of the server's certificate: remove the server and add it again with the new role")
	ErrNameTaken      = errors.New("a server with this name already exists")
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
	// set when direct connections are filtered: the new server builds this
	// GRE link first and reaches the main panel through it
	Link *TunnelSpec `json:"link,omitempty"`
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
	self := localPublicIPv4()
	if h != "" && !foreignIP(h, self) {
		return h
	}
	if self != "" {
		return self
	}
	return detectPublicIP()
}

// foreignIP reports whether h is a public address that certainly belongs to
// another server: this one has its own public address, and h is not on it.
// Domains, private and tunnel addresses may well lead here, so they pass.
func foreignIP(h, self string) bool {
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.To4() != nil && isPublicIPv4(ip) && self != "" && ip.String() != self && !hasLocalIPv4(ip.String())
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
func newControllerCert(caCert *x509.Certificate, caKey ed25519.PrivateKey) (certPEM, keyPEM string, err error) {
	srvPub, srvKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	now := time.Now()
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
		return "", "", err
	}
	srvKeyDER, err := x509.MarshalPKCS8PrivateKey(srvKey)
	if err != nil {
		return "", "", err
	}
	return pemEncode("CERTIFICATE", srvDER), pemEncode("PRIVATE KEY", srvKeyDER), nil
}

func saveSettingTx(tx *gorm.DB, key, value string) error {
	var st model.Setting
	err := tx.Where("key = ?", key).First(&st).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return tx.Create(&model.Setting{Key: key, Value: value}).Error
	}
	if err != nil {
		return err
	}
	st.Value = value
	return tx.Save(&st).Error
}

// clusterPortFree reports whether p is unused by inbounds and by any listener.
func clusterPortFree(p int) bool {
	var inbounds []*model.Inbound
	if err := database.GetDB().Find(&inbounds).Error; err == nil {
		for _, in := range inbounds {
			ranges, err := inboundPorts(in)
			if err != nil {
				continue
			}
			for _, r := range ranges {
				if p >= r[0] && p <= r[1] {
					return false
				}
			}
		}
	}
	l, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(p)))
	if err != nil {
		return false
	}
	l.Close()
	return true
}

// ensureCA creates the network identity once. Everything is written in one
// transaction, so an interruption leaves either nothing or a complete set.
// An existing CA is never replaced: nodes trust it.
func (s *ClusterService) ensureCA() error {
	clusterMu.Lock()
	defer clusterMu.Unlock()
	keys := []string{keyClusterID, keyClusterCAKey, keyClusterCACert, keyClusterTLSKey, keyClusterTLSCrt}
	cur := map[string]string{}
	for _, k := range keys {
		v, err := s.settingService.getString(k)
		if err != nil {
			return err
		}
		cur[k] = v
	}
	port, err := s.settingService.getInt(keyClusterPort)
	if err != nil {
		return err
	}

	write := map[string]string{}
	var caCert *x509.Certificate
	var caKey ed25519.PrivateKey
	switch {
	case cur[keyClusterCACert] != "" && cur[keyClusterCAKey] != "":
		if caCert, err = parseCert(cur[keyClusterCACert]); err != nil {
			return fmt.Errorf("stored network CA is damaged: %w", err)
		}
		if caKey, err = parseEd25519Key(cur[keyClusterCAKey]); err != nil {
			return fmt.Errorf("stored network CA key is damaged: %w", err)
		}
	case cur[keyClusterCACert] != "" || cur[keyClusterCAKey] != "":
		return errors.New("the network CA is incomplete; restore a backup instead of creating a new one")
	default:
		idb := make([]byte, 6)
		_, _ = rand.Read(idb)
		write[keyClusterID] = "shabah-" + hex.EncodeToString(idb)
		caPub, k, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		now := time.Now()
		caTpl := &x509.Certificate{
			SerialNumber:          randomSerial(),
			Subject:               pkix.Name{CommonName: write[keyClusterID] + " CA"},
			NotBefore:             now.Add(-time.Hour),
			NotAfter:              now.AddDate(20, 0, 0),
			IsCA:                  true,
			BasicConstraintsValid: true,
			KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		}
		caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, caPub, k)
		if err != nil {
			return err
		}
		keyDER, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			return err
		}
		caCert, _ = x509.ParseCertificate(caDER)
		caKey = k
		write[keyClusterCACert] = pemEncode("CERTIFICATE", caDER)
		write[keyClusterCAKey] = pemEncode("PRIVATE KEY", keyDER)
	}
	if cur[keyClusterID] == "" && write[keyClusterID] == "" {
		idb := make([]byte, 6)
		_, _ = rand.Read(idb)
		write[keyClusterID] = "shabah-" + hex.EncodeToString(idb)
	}
	if _, err := tls.X509KeyPair([]byte(cur[keyClusterTLSCrt]), []byte(cur[keyClusterTLSKey])); err != nil || len(write) > 0 && write[keyClusterCACert] != "" {
		c, k, err := newControllerCert(caCert, caKey)
		if err != nil {
			return err
		}
		write[keyClusterTLSCrt], write[keyClusterTLSKey] = c, k
	}
	if port == 0 {
		port = 20000 + mrand.Intn(40000)
		for i := 0; i < 50 && !clusterPortFree(port); i++ {
			port = 20000 + mrand.Intn(40000)
		}
		write[keyClusterPort] = strconv.Itoa(port)
	}
	if len(write) == 0 {
		return nil
	}
	return database.GetDB().Transaction(func(tx *gorm.DB) error {
		for k, v := range write {
			if err := saveSettingTx(tx, k, v); err != nil {
				return err
			}
		}
		return nil
	})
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
	Command   string `json:"command"`     // fresh server: installs this exact version, then asks for the code
	JoinCmd   string `json:"joinCommand"` // server that already runs Shabah
	ExpiresAt int64  `json:"expiresAt"`
	// a ufw that Shabah may not change keeps the network port closed: the port
	Blocked int `json:"blocked,omitempty"`
}

// installCommand pins the installer and the release to this panel's version,
// and leaves the code out so it never lands in shell history.
func installCommand() string {
	v := config.GetVersion()
	return fmt.Sprintf("bash <(curl -Ls https://raw.githubusercontent.com/SandBaad/Shabah/%s/install.sh) %s --join", v, v)
}

// Invite enables the network if needed and returns a single-use join code.
func (s *ClusterService) Invite(name, role, host, peerIP string) (*Invitation, error) {
	return s.invite(name, role, host, peerIP, 0)
}

// Reinvite creates a code for a server that left or cannot report any more;
// it joins again under the same entry, so its routes stay.
func (s *ClusterService) Reinvite(id int, host, peerIP string) (*Invitation, error) {
	var node model.Node
	if err := database.GetDB().First(&node, id).Error; err != nil || node.Status == "revoked" || node.Status == "pending" {
		return nil, ErrNodeUnknown
	}
	return s.invite(node.Name, node.Role, host, peerIP, node.Id)
}

func (s *ClusterService) invite(name, role, host, peerIP string, replace int) (*Invitation, error) {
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
	db.Model(&model.Node{}).Where("name = ? AND status <> ? AND id <> ?", name, "revoked", replace).Count(&n)
	if n > 0 {
		return nil, ErrNameTaken
	}
	self, err := (&TunnelService{}).endpointOf(0)
	if err != nil {
		return nil, err
	}
	if peerIP != "" && (peerIP == self || hasLocalIPv4(peerIP)) {
		return nil, ErrPeerIsSelf
	}
	if host = strings.TrimSpace(host); host != "" {
		if foreignIP(host, self) {
			return nil, fmt.Errorf("%s is not this server's address (it is %s). Enter the other server's IP as the new server's IP", host, self)
		}
		peerIP = "" // the admin says how this server is reached; no link needed
	} else if self == "" {
		return nil, errors.New("this server's public address is not known; enter it under Advanced")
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
	var link *model.CtlLink
	var linkSpec *TunnelSpec
	if peerIP != "" {
		ts := &TunnelService{}
		if link, err = ts.NewCtlLink(db, peerIP, ""); err != nil {
			return nil, err
		}
		sp, err := ctlSpec(link, self, false)
		if err != nil {
			db.Delete(link)
			return nil, err
		}
		// sp.Local is empty when the address is to be learned: the new
		// server fills in its own
		linkSpec, h = &sp, sp.Peer // the new server reaches us at our end of the link
	}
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
		Link:  linkSpec,
	}
	raw, _ := json.Marshal(jc)
	code := joinCodePrefix + base64.RawURLEncoding.EncodeToString(raw)
	inv := &model.NodeInvite{Name: name, Role: role, CodeHash: codeHash(code), ExpiresAt: exp, CreatedAt: time.Now().Unix(), ReplaceId: replace}
	if err := db.Create(inv).Error; err != nil {
		if link != nil {
			db.Delete(link)
		}
		return nil, err
	}
	if link != nil {
		db.Model(link).Update("code_hash", inv.CodeHash)
		(&TunnelService{}).ApplyCtlLinks()
	}
	(&FirewallService{}).SyncAsync()
	cmd := installCommand()
	return &Invitation{Blocked: (&FirewallService{}).blocks(s.Port()), Code: code, Command: cmd, JoinCmd: "shabah node join", ExpiresAt: exp}, nil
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
	h := strings.ToUpper(hex.EncodeToString(sum[:16]))
	parts := make([]string, 0, 8)
	for i := 0; i < len(h); i += 4 {
		parts = append(parts, h[i:i+4])
	}
	return strings.Join(parts, "-")
}

// Redeem is called by a new server presenting a join code and its public key.
// Everything happens in one transaction; a retry with the same key gets the
// same pending record and challenge back.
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
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	clusterMu.Lock()
	defer clusterMu.Unlock()
	var out model.Node
	err = database.GetDB().Transaction(func(tx *gorm.DB) error {
		var inv model.NodeInvite
		if err := tx.Where("code_hash = ?", codeHash(code)).First(&inv).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrBadCode
			}
			return err
		}
		now := time.Now().Unix()
		if inv.UsedBy != "" && inv.UsedBy != pubB64 {
			return ErrCodeUsed
		}
		if inv.UsedBy == "" && (now > inv.ExpiresAt || now > jc.Exp) {
			return ErrCodeExpired
		}
		var node model.Node
		err := tx.Where("name = ? AND status <> ?", inv.Name, "revoked").First(&node).Error
		switch {
		case err == nil:
			if node.PublicKey != pubB64 {
				if inv.ReplaceId != node.Id || inv.UsedBy != "" {
					return ErrCodeUsed
				}
				// the same server (or its replacement) joins again: new key,
				// approval needed again, routes kept
				if err := tx.Where("node_id = ?", node.Id).Delete(&model.CtlLink{}).Error; err != nil {
					return err
				}
				node.PublicKey, node.Fingerprint, node.Status = pubB64, Fingerprint(pub), "pending"
				node.CertPEM, node.Serial, node.Challenge, node.CreatedAt = "", "", "", now
			}
		case errors.Is(err, gorm.ErrRecordNotFound):
			if inv.UsedBy != "" {
				// the attempt was rejected or expired in the meantime
				return ErrCodeExpired
			}
			node = model.Node{Name: inv.Name, Role: inv.Role, Status: "pending", CreatedAt: now,
				PublicKey: pubB64, Fingerprint: Fingerprint(pub)}
		default:
			return err
		}
		if node.Challenge == "" && node.CertPEM == "" {
			ch := make([]byte, 32)
			_, _ = rand.Read(ch)
			node.Challenge = base64.StdEncoding.EncodeToString(ch)
		}
		if err := tx.Save(&node).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.CtlLink{}).Where("code_hash = ? AND node_id = 0", inv.CodeHash).Update("node_id", node.Id).Error; err != nil {
			return err
		}
		if inv.UsedBy == "" {
			res := tx.Model(&model.NodeInvite{}).Where("id = ? AND used_by = ?", inv.Id, "").Update("used_by", pubB64)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return ErrCodeUsed
			}
		}
		out = node
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// IsRefusal tells final answers ("no") apart from temporary trouble.
func IsRefusal(err error) bool {
	for _, e := range []error{ErrClusterOff, ErrBadCode, ErrCodeExpired, ErrCodeUsed, ErrNodeUnknown, ErrNodeRevoked, ErrProof} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// Collect returns the node certificate once the owner has approved it.
// ok=false with nil error means "still waiting for approval". The issued
// certificate is stored, so a reply lost on the way is simply sent again.
func (s *ClusterService) Collect(nodeID int, pub ed25519.PublicKey, sig []byte) (certPEM, caPEM string, ok bool, err error) {
	db := database.GetDB()
	var node model.Node
	if err := db.First(&node, nodeID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", "", false, ErrNodeUnknown
		}
		return "", "", false, err
	}
	if node.PublicKey != base64.StdEncoding.EncodeToString(pub) {
		return "", "", false, ErrNodeUnknown
	}
	if node.Status == "revoked" {
		return "", "", false, ErrNodeRevoked
	}
	ch, _ := base64.StdEncoding.DecodeString(node.Challenge)
	if len(ch) == 0 || !ed25519.Verify(pub, append([]byte(proofDomain), ch...), sig) {
		return "", "", false, ErrProof
	}
	if node.Status == "pending" {
		return "", "", false, nil
	}
	ca, caKey, err := s.caPair()
	if err != nil {
		return "", "", false, err
	}
	caPEM = pemEncode("CERTIFICATE", ca.Raw)
	if node.CertPEM != "" {
		return node.CertPEM, caPEM, true, nil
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
	certPEM = pemEncode("CERTIFICATE", der)
	// one live certificate per node: only the first issuance wins
	res := db.Model(&model.Node{}).Where("id = ? AND status = ? AND cert_pem = ?", node.Id, "active", "").
		Updates(map[string]any{"serial": serial.String(), "cert_pem": certPEM})
	if res.Error != nil {
		return "", "", false, res.Error
	}
	if res.RowsAffected != 1 {
		if err := db.First(&node, nodeID).Error; err != nil {
			return "", "", false, err
		}
		if node.Status != "active" || node.CertPEM == "" {
			return "", "", false, ErrNodeRevoked
		}
		return node.CertPEM, caPEM, true, nil
	}
	return certPEM, caPEM, true, nil
}

func (s *ClusterService) Approve(id int) error {
	res := database.GetDB().Model(&model.Node{}).Where("id = ? AND status = ?", id, "pending").Update("status", "active")
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrNodeNotPending
	}
	return nil
}

func (s *ClusterService) Remove(id int) error {
	db := database.GetDB()
	var node model.Node
	if err := db.First(&node, id).Error; err != nil {
		return ErrNodeUnknown
	}
	if node.Status == "pending" {
		var routes int64
		db.Model(&model.Relay{}).Where("entry_node = ? OR exit_node = ?", node.Id, node.Id).Count(&routes)
		if routes == 0 {
			return db.Delete(&node).Error
		}
		// a rejected re-join of a server with routes: back to "left"
		return db.Model(&node).Updates(map[string]any{"status": "left", "public_key": "", "challenge": ""}).Error
	}
	if err := db.Model(&node).Updates(map[string]any{"status": "revoked", "serial": "", "cert_pem": "", "challenge": ""}).Error; err != nil {
		return err
	}
	// its control link is closed after the revocation reply had a chance to go out
	go func() {
		// its routes lead nowhere now
		var routes []int
		db.Model(&model.Relay{}).Where("entry_node = ? OR exit_node = ?", node.Id, node.Id).Pluck("id", &routes)
		for _, r := range routes {
			if err := (&RelayService{}).Delete(r); err != nil {
				logger.Warning("server network: a route of a removed server stays: ", err)
			}
		}
		time.Sleep(2 * time.Minute)
		cleanupCtlLinks(database.GetDB())
		(&TunnelService{}).ApplyCtlLinks()
	}()
	return nil
}

// Rename changes the display name. The role is baked into the node's
// certificate, so it can only change by removing and adding the server again.
func (s *ClusterService) Rename(id int, name, role string) error {
	name, err := cleanName(name)
	if err != nil {
		return err
	}
	db := database.GetDB()
	var node model.Node
	if err := db.First(&node, id).Error; err != nil {
		return ErrNodeUnknown
	}
	if role != "" && role != node.Role {
		return ErrRoleChange
	}
	if name == node.Name {
		return nil
	}
	var n int64
	db.Model(&model.Node{}).Where("name = ? AND status <> ? AND id <> ?", name, "revoked", id).Count(&n)
	if n > 0 || name == s.SelfName() {
		return ErrNameTaken
	}
	return db.Model(&model.Node{}).Where("id = ?", id).Update("name", name).Error
}

// NodeFromCert maps a verified client certificate to an active node.
// ErrNodeRevoked means "definitely removed"; any other error is temporary.
func (s *ClusterService) NodeFromCert(cert *x509.Certificate) (*model.Node, error) {
	var node model.Node
	err := database.GetDB().Where("serial = ? AND status = ?", cert.SerialNumber.String(), "active").First(&node).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNodeRevoked
	}
	if err != nil {
		return nil, err
	}
	return &node, nil
}

func (s *ClusterService) RecordHeartbeat(node *model.Node, addr string, version string, info []byte) error {
	if len(info) > 64<<10 || !json.Valid(info) {
		info = []byte("{}") // never store half a JSON document
	}
	up := map[string]any{"last_seen": time.Now().Unix(), "address": addr, "version": version, "info": string(info)}
	var rep struct {
		PublicIP string `json:"publicIp"`
	}
	if json.Unmarshal(info, &rep) == nil {
		if ip := net.ParseIP(rep.PublicIP); ip != nil && ip.To4() != nil && !ip.IsPrivate() && !ip.IsLoopback() {
			up["public_ip"] = ip.String()
		}
	}
	if node.Challenge != "" {
		up["challenge"] = "" // the certificate arrived: enrollment is finished
	}
	return database.GetDB().Model(node).Updates(up).Error
}

// Leave is called by a node that is leaving the network on its own.
// Leave records that a server disconnected itself. It stays on the page as
// "left" with its routes, so it can be invited again or removed.
func (s *ClusterService) Leave(node *model.Node) error {
	db := database.GetDB()
	if err := db.Model(node).Updates(map[string]any{"status": "left", "serial": "", "cert_pem": "", "challenge": ""}).Error; err != nil {
		return err
	}
	go func() {
		time.Sleep(time.Minute) // its own side is already gone; ours after the reply went out
		db.Where("node_id = ?", node.Id).Delete(&model.CtlLink{})
		(&TunnelService{}).ApplyCtlLinks()
	}()
	return nil
}

// Cleanup drops abandoned join attempts and old unused codes.
func (s *ClusterService) Cleanup() {
	db := database.GetDB()
	now := time.Now()
	// an abandoned attempt of a server that has routes goes back to "left"
	db.Exec(`UPDATE nodes SET status = 'left', public_key = '', challenge = '' WHERE status = 'pending' AND created_at < ?
		AND id IN (SELECT entry_node FROM relays UNION SELECT exit_node FROM relays)`, now.Add(-joinPendingTTL).Unix())
	db.Where("status = ? AND created_at < ?", "pending", now.Add(-joinPendingTTL).Unix()).Delete(&model.Node{})
	db.Where("expires_at < ?", now.Add(-time.Hour).Unix()).Delete(&model.NodeInvite{})
	cleanupCtlLinks(db)
}

// ClusterView is what the servers page shows.
type ClusterView struct {
	Enabled bool           `json:"enabled"`
	Port    int            `json:"port"`
	Host    string         `json:"host"`
	Self    map[string]any `json:"self"`
	Nodes   []model.Node   `json:"nodes"`
	Relays  []model.Relay  `json:"relays"`
	// status of routes this server runs itself (routes on other servers come in their node info)
	SelfRelays  []RelayStatus   `json:"selfRelays"`
	SelfTunnels []TunnelStatus  `json:"selfTunnels"`
	Tunnels     []TunnelView    `json:"tunnels"`
	CtlLinks    []model.CtlLink `json:"ctlLinks"`
	// set when this panel is itself a server of another main panel
	Member *NodeMember `json:"member,omitempty"`
	Join   JoinState   `json:"join"`
	Now    int64       `json:"now"`
	Smart  bool        `json:"smart"`
	// set when this panel is the backup of its main panel
	Mirror *MirrorReport `json:"mirror,omitempty"`
}

type NodeMember struct {
	Name string `json:"name"`
	Role string `json:"role"`
	Main string `json:"main"`
	Link bool   `json:"link"` // reaches the main panel through a GRE link
	// shown in the connection details
	Cluster     string `json:"cluster"`
	Fingerprint string `json:"fingerprint"`
	LinkName    string `json:"linkName,omitempty"`
	LinkAddr    string `json:"linkAddr,omitempty"`
	LinkPeer    string `json:"linkPeer,omitempty"`
}

// TunnelView is one private link as the panel shows it.
type TunnelView struct {
	Id        int    `json:"id"`
	EntryNode int    `json:"entryNode"`
	ExitNode  int    `json:"exitNode"`
	EntryIP   string `json:"entryIp"`
	ExitIP    string `json:"exitIp"`
	Fixed     string `json:"fixed"` // the way picked by hand, empty: GRE
}

func (s *ClusterService) View() (*ClusterView, error) {
	s.Cleanup()
	var nodes []model.Node
	if err := database.GetDB().Where("status <> ?", "revoked").Order("id").Find(&nodes).Error; err != nil {
		return nil, err
	}
	rl, err := (&RelayService{}).List()
	if err != nil {
		return nil, err
	}
	var backup *MirrorReport
	if MirrorOn() {
		backup = mirrorAgent.report()
	}
	return &ClusterView{
		Smart:       SmartTunnels(),
		Mirror:      backup,
		Enabled:     s.Enabled(),
		Port:        s.Port(),
		Host:        s.Host(),
		Self:        map[string]any{"name": s.SelfName(), "role": s.SelfRole()},
		Nodes:       nodes,
		Relays:      rl,
		SelfRelays:  relays.Status(),
		SelfTunnels: tunnels.Status(),
		Tunnels:     tunnelViews(),
		Member:      nodeMember(),
		CtlLinks:    ctlLinkViews(),
		Join:        JoinStatus(),
		Now:         time.Now().Unix(),
	}, nil
}

// ListenAddrs returns the addresses the network port listens on ("" = all).
func (s *ClusterService) ListenAddrs() []string {
	v, _ := s.settingService.getString("clusterListen")
	var out []string
	for _, a := range strings.Split(v, ",") {
		a = strings.TrimSpace(a)
		if ip := net.ParseIP(a); ip != nil {
			out = append(out, ip.String())
		}
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

// ListensPublicly reports whether the network port is open on all addresses.
func (s *ClusterService) ListensPublicly() bool {
	for _, a := range s.ListenAddrs() {
		if a == "" {
			return true
		}
		if ip := net.ParseIP(a); ip != nil && !ip.IsPrivate() && !ip.IsLoopback() {
			return true
		}
	}
	return false
}

func tunnelViews() []TunnelView {
	var ps []model.TunnelPair
	out := []TunnelView{}
	if database.GetDB().Order("id").Find(&ps).Error != nil {
		return out
	}
	for _, p := range ps {
		e, x, err := pairAddrs(p.Net)
		if err != nil {
			continue
		}
		out = append(out, TunnelView{Id: p.Id, EntryNode: p.EntryNode, ExitNode: p.ExitNode, EntryIP: e, ExitIP: x, Fixed: p.Fixed})
	}
	return out
}

// HasNodes reports whether this panel already has servers of its own.
func (s *ClusterService) HasNodes() bool {
	var n int64
	database.GetDB().Model(&model.Node{}).Where("status <> ?", "revoked").Count(&n)
	return n > 0
}

func nodeMember() *NodeMember {
	id := LoadNodeIdentity()
	if id == nil {
		return nil
	}
	m := &NodeMember{Name: id.Name, Role: id.Role, Main: id.Addr, Cluster: id.Cluster}
	if t := loadNodeCtl(); t != nil {
		m.Link, m.LinkName, m.LinkAddr, m.LinkPeer = true, t.Name, t.Addr, t.Remote
	}
	if key, err := loadOrCreateNodeKey(); err == nil {
		m.Fingerprint = Fingerprint(key.Public().(ed25519.PublicKey))
	}
	return m
}

func ctlLinkViews() []model.CtlLink {
	out := []model.CtlLink{}
	database.GetDB().Order("id").Find(&out)
	return out
}

// SetEndpoint sets (or with "" clears) a server's public IPv4 by hand. It wins
// over the address the server reports, for tunnels and for user addresses.
func (s *ClusterService) SetEndpoint(id int, ip string) error {
	if ip != "" {
		p := net.ParseIP(ip)
		if p == nil || !isPublicIPv4(p) {
			return ErrPeerIP
		}
		ip = p.String()
	}
	return database.GetDB().Model(&model.Node{}).Where("id = ? AND status <> ?", id, "revoked").Update("endpoint", ip).Error
}
