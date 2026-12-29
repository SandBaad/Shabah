package service

// Passkey (WebAuthn) login for the panel administrator.
//
// Browsers only allow passkeys on a secure context with a domain name: an
// HTTPS domain, or localhost (for example through an SSH tunnel). A bare IP
// address can never be a relying party, so on such requests the feature is
// simply reported as unavailable and the login page hides the option.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/web/session"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"gorm.io/gorm"
)

const (
	keyPasskeys        = "passkeys"
	keyPasskeyHandle   = "passkeyUserHandle"
	keyLoginStyle      = "loginStyle"
	passkeyCeremonyTTL = 5 * time.Minute
	maxPasskeys        = 20
)

var (
	ErrPasskeyContext  = errors.New("passkeys need HTTPS with a domain name, or localhost")
	ErrPasskeyCeremony = errors.New("the passkey request expired, try again")
	ErrPasskeyUnknown  = errors.New("this passkey is not registered on this panel")
)

// StoredPasskey is one registered authenticator.
type StoredPasskey struct {
	ID         string              `json:"id"`
	Name       string              `json:"name"`
	RPID       string              `json:"rpId"`
	CreatedAt  int64               `json:"createdAt"`
	LastUsedAt int64               `json:"lastUsedAt"`
	Credential webauthn.Credential `json:"credential"`
}

// PasskeyInfo is what the settings page sees (no key material).
type PasskeyInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	RPID       string `json:"rpId"`
	CreatedAt  int64  `json:"createdAt"`
	LastUsedAt int64  `json:"lastUsedAt"`
}

// PasskeyContext is the relying party derived from one request.
type PasskeyContext struct {
	RPID   string
	Origin string
}

type passkeyCeremony struct {
	session webauthn.SessionData
	rpID    string
	name    string
	expires time.Time
}

var (
	pkMu         sync.Mutex
	pkCeremonies = map[string]*passkeyCeremony{}
)

type PasskeyService struct {
	settingService SettingService
	userService    UserService
}

// ContextFromRequest decides whether this request can use passkeys.
// Forwarded headers are honoured only from a local reverse proxy.
func (s *PasskeyService) ContextFromRequest(r *http.Request) (*PasskeyContext, error) {
	hostport := r.Host
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if fromLocalProxy(r) {
		if p := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))); p == "https" || p == "http" {
			scheme = p
		}
		if fh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); fh != "" {
			hostport = strings.Split(fh, ",")[0]
		}
	}
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if host == "" || net.ParseIP(host) != nil {
		return nil, ErrPasskeyContext
	}
	if host != "localhost" && scheme != "https" {
		return nil, ErrPasskeyContext
	}
	return &PasskeyContext{RPID: host, Origin: scheme + "://" + strings.ToLower(hostport)}, nil
}

func fromLocalProxy(r *http.Request) bool {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (s *PasskeyService) relyingParty(ctx *PasskeyContext) (*webauthn.WebAuthn, error) {
	return webauthn.New(&webauthn.Config{
		RPID:          ctx.RPID,
		RPDisplayName: "Shabah",
		RPOrigins:     []string{ctx.Origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementRequired,
			UserVerification: protocol.VerificationRequired,
		},
	})
}

// ---- storage ---------------------------------------------------------------

func (s *PasskeyService) load() ([]StoredPasskey, error) {
	raw, err := s.settingService.getString(keyPasskeys)
	if err != nil || strings.TrimSpace(raw) == "" {
		return []StoredPasskey{}, nil
	}
	var list []StoredPasskey
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return []StoredPasskey{}, err
	}
	return list, nil
}

func (s *PasskeyService) save(list []StoredPasskey) error {
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return s.settingService.setString(keyPasskeys, string(b))
}

func (s *PasskeyService) userHandle() ([]byte, error) {
	raw, _ := s.settingService.getString(keyPasskeyHandle)
	if raw != "" {
		if b, err := base64.RawURLEncoding.DecodeString(raw); err == nil && len(b) > 0 {
			return b, nil
		}
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	if err := s.settingService.setString(keyPasskeyHandle, base64.RawURLEncoding.EncodeToString(b)); err != nil {
		return nil, err
	}
	return b, nil
}

// adminUser adapts the panel administrator to the WebAuthn user interface.
type adminUser struct {
	handle []byte
	name   string
	creds  []webauthn.Credential
}

func (u *adminUser) WebAuthnID() []byte                         { return u.handle }
func (u *adminUser) WebAuthnName() string                       { return u.name }
func (u *adminUser) WebAuthnDisplayName() string                { return u.name }
func (u *adminUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (s *PasskeyService) admin(rpID string) (*adminUser, error) {
	handle, err := s.userHandle()
	if err != nil {
		return nil, err
	}
	name := "admin"
	if u, err := s.userService.GetFirstUser(); err == nil && u != nil {
		name = u.Username
	}
	list, _ := s.load()
	var creds []webauthn.Credential
	for _, p := range list {
		if p.RPID == rpID {
			creds = append(creds, p.Credential)
		}
	}
	return &adminUser{handle: handle, name: name, creds: creds}, nil
}

// ---- ceremonies --------------------------------------------------------------

func newToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func putCeremony(c *passkeyCeremony) string {
	pkMu.Lock()
	defer pkMu.Unlock()
	now := time.Now()
	for k, v := range pkCeremonies {
		if now.After(v.expires) {
			delete(pkCeremonies, k)
		}
	}
	if len(pkCeremonies) > 200 {
		pkCeremonies = map[string]*passkeyCeremony{}
	}
	t := newToken()
	pkCeremonies[t] = c
	return t
}

// takeCeremony returns and removes a ceremony so each challenge is used once.
func takeCeremony(token, rpID string) (*passkeyCeremony, error) {
	pkMu.Lock()
	defer pkMu.Unlock()
	c := pkCeremonies[token]
	delete(pkCeremonies, token)
	if c == nil || time.Now().After(c.expires) || c.rpID != rpID {
		return nil, ErrPasskeyCeremony
	}
	return c, nil
}

// Available reports whether this request may use passkeys and whether any are
// registered for its relying party.
func (s *PasskeyService) Available(r *http.Request) (usable bool, registered bool, style string) {
	style = s.LoginStyle()
	ctx, err := s.ContextFromRequest(r)
	if err != nil {
		return false, false, style
	}
	list, _ := s.load()
	for _, p := range list {
		if p.RPID == ctx.RPID {
			return true, true, style
		}
	}
	return true, false, style
}

func (s *PasskeyService) LoginStyle() string {
	v, _ := s.settingService.getString(keyLoginStyle)
	if v != "side" {
		return "passkey-first"
	}
	return v
}

func (s *PasskeyService) SetLoginStyle(v string) error {
	if v != "side" && v != "passkey-first" {
		return errors.New("unknown login style")
	}
	return s.settingService.setString(keyLoginStyle, v)
}

func (s *PasskeyService) BeginRegistration(r *http.Request, name string) (*protocol.CredentialCreation, string, error) {
	ctx, err := s.ContextFromRequest(r)
	if err != nil {
		return nil, "", err
	}
	list, _ := s.load()
	if len(list) >= maxPasskeys {
		return nil, "", errors.New("too many passkeys, remove one first")
	}
	rp, err := s.relyingParty(ctx)
	if err != nil {
		return nil, "", err
	}
	user, err := s.admin(ctx.RPID)
	if err != nil {
		return nil, "", err
	}
	exclude := make([]protocol.CredentialDescriptor, 0, len(user.creds))
	for _, c := range user.creds {
		exclude = append(exclude, c.Descriptor())
	}
	creation, session, err := rp.BeginRegistration(user, webauthn.WithExclusions(exclude),
		webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired))
	if err != nil {
		return nil, "", err
	}
	name = strings.TrimSpace(name)
	if len([]rune(name)) > 40 {
		name = string([]rune(name)[:40])
	}
	if name == "" {
		name = "Passkey"
	}
	token := putCeremony(&passkeyCeremony{session: *session, rpID: ctx.RPID, name: name, expires: time.Now().Add(passkeyCeremonyTTL)})
	return creation, token, nil
}

func (s *PasskeyService) FinishRegistration(r *http.Request, token string) (*PasskeyInfo, error) {
	ctx, err := s.ContextFromRequest(r)
	if err != nil {
		return nil, err
	}
	cer, err := takeCeremony(token, ctx.RPID)
	if err != nil {
		return nil, err
	}
	rp, err := s.relyingParty(ctx)
	if err != nil {
		return nil, err
	}
	user, err := s.admin(ctx.RPID)
	if err != nil {
		return nil, err
	}
	cred, err := rp.FinishRegistration(user, cer.session, r)
	if err != nil {
		return nil, err
	}
	list, _ := s.load()
	p := StoredPasskey{
		ID:         base64.RawURLEncoding.EncodeToString(cred.ID),
		Name:       cer.name,
		RPID:       ctx.RPID,
		CreatedAt:  time.Now().Unix(),
		Credential: *cred,
	}
	list = append(list, p)
	if err := s.save(list); err != nil {
		return nil, err
	}
	info := toInfo(p)
	return &info, nil
}

func (s *PasskeyService) BeginLogin(r *http.Request) (*protocol.CredentialAssertion, string, error) {
	ctx, err := s.ContextFromRequest(r)
	if err != nil {
		return nil, "", err
	}
	rp, err := s.relyingParty(ctx)
	if err != nil {
		return nil, "", err
	}
	assertion, session, err := rp.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, "", err
	}
	token := putCeremony(&passkeyCeremony{session: *session, rpID: ctx.RPID, expires: time.Now().Add(passkeyCeremonyTTL)})
	return assertion, token, nil
}

// FinishLogin verifies the assertion and returns nil error on success.
func (s *PasskeyService) FinishLogin(r *http.Request, token string) error {
	ctx, err := s.ContextFromRequest(r)
	if err != nil {
		return err
	}
	cer, err := takeCeremony(token, ctx.RPID)
	if err != nil {
		return err
	}
	rp, err := s.relyingParty(ctx)
	if err != nil {
		return err
	}
	admin, err := s.admin(ctx.RPID)
	if err != nil {
		return err
	}
	if len(admin.creds) == 0 {
		return ErrPasskeyUnknown
	}
	handler := func(rawID, userHandle []byte) (webauthn.User, error) {
		if string(userHandle) != string(admin.handle) {
			return nil, ErrPasskeyUnknown
		}
		for _, c := range admin.creds {
			if string(c.ID) == string(rawID) {
				return admin, nil
			}
		}
		return nil, ErrPasskeyUnknown
	}
	_, cred, err := rp.FinishPasskeyLogin(handler, cer.session, r)
	if err != nil {
		return err
	}
	// remember the new signature counter and last use
	list, _ := s.load()
	id := base64.RawURLEncoding.EncodeToString(cred.ID)
	for i := range list {
		if list[i].ID == id && list[i].RPID == ctx.RPID {
			list[i].Credential.Authenticator = cred.Authenticator
			list[i].Credential.Flags = cred.Flags
			list[i].LastUsedAt = time.Now().Unix()
		}
	}
	return s.save(list)
}

func toInfo(p StoredPasskey) PasskeyInfo {
	return PasskeyInfo{ID: p.ID, Name: p.Name, RPID: p.RPID, CreatedAt: p.CreatedAt, LastUsedAt: p.LastUsedAt}
}

func (s *PasskeyService) List() []PasskeyInfo {
	list, _ := s.load()
	out := make([]PasskeyInfo, 0, len(list))
	for _, p := range list {
		out = append(out, toInfo(p))
	}
	return out
}

func (s *PasskeyService) Delete(id string) error {
	list, _ := s.load()
	kept := list[:0]
	found := false
	for _, p := range list {
		if p.ID == id {
			found = true
			continue
		}
		kept = append(kept, p)
	}
	if !found {
		return ErrPasskeyUnknown
	}
	return s.replace(kept)
}

// replace saves the passkeys that are left and ends every session: one may have
// been opened with a passkey that is gone.
func (s *PasskeyService) replace(list []StoredPasskey) error {
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return writeTx(func(tx *gorm.DB) error {
		return errors.Join(saveSettingTx(tx, keyPasskeys, string(b)), session.EndAll(tx))
	})
}

// ResetPasskeys removes every passkey (CLI recovery).
func (s *PasskeyService) ResetPasskeys() error {
	return s.replace([]StoredPasskey{})
}
