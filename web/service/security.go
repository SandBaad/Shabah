package service

// Two-step login verification (TOTP, RFC 6238) and brute-force protection.
// Uses only the Go standard library; secrets never leave the panel's database.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/web/session"

	"gorm.io/gorm"
)

const (
	keyTwoFactorEnable    = "twoFactorEnable"
	keyTwoFactorSecret    = "twoFactorSecret"
	keyTwoFactorBackup    = "twoFactorBackup"
	keyTwoFactorEnabledAt = "twoFactorEnabledAt"
	keyTwoFactorLastStep  = "twoFactorLastStep" // a code is accepted only once
	keyLoginGuardEnable   = "loginGuardEnable"
	keyLoginGuardMax      = "loginGuardMaxAttempts"
	keyLoginGuardLock     = "loginGuardLockMinutes"

	totpPeriod      = 30
	totpDigits      = 6
	backupCodeCount = 10
	pendingTTL      = 10 * time.Minute
)

var (
	ErrTwoFactorNotPending = errors.New("no pending two-step setup, start again")
	ErrTwoFactorBadCode    = errors.New("the code is not valid")
	ErrTwoFactorDisabled   = errors.New("two-step verification is not enabled")
	ErrTwoFactorOn         = errors.New("two-step verification is on; turn it off with a code first")
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// ---------------------------------------------------------------------------
// TOTP primitives
// ---------------------------------------------------------------------------

// NewTOTPSecret returns a random 160-bit secret encoded as unpadded base32.
func NewTOTPSecret() (string, error) {
	buf := make([]byte, 20)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return b32.EncodeToString(buf), nil
}

func normalizeSecret(secret string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(secret), " ", ""))
}

func totpCode(secret string, step int64) (string, error) {
	key, err := b32.DecodeString(normalizeSecret(secret))
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", totpDigits, bin%1000000), nil
}

// TOTPCodeAt is exported for tests.
func TOTPCodeAt(secret string, t time.Time) (string, error) {
	return totpCode(secret, t.Unix()/totpPeriod)
}

// verifyTOTP checks code against the current step ±1 and returns the matched step.
func verifyTOTP(secret, code string, now time.Time) (int64, bool) {
	code = onlyDigits(code)
	if len(code) != totpDigits {
		return 0, false
	}
	cur := now.Unix() / totpPeriod
	for d := int64(-1); d <= 1; d++ {
		want, err := totpCode(secret, cur+d)
		if err != nil {
			return 0, false
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return cur + d, true
		}
	}
	return 0, false
}

func onlyDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Service
// ---------------------------------------------------------------------------

type SecurityService struct {
	settingService SettingService
}

type pendingSetup struct {
	secret  string
	expires time.Time
}

var (
	tfMu        sync.Mutex
	tfPending   *pendingSetup
	guardMu     sync.Mutex
	guardTable  = map[string]*guardEntry{}
	guardRecent []BlockedIP
)

type guardEntry struct {
	fails       int
	lastFail    time.Time
	lockedUntil time.Time
}

// BlockedIP is shown in the settings page.
type BlockedIP struct {
	IP          string `json:"ip"`
	Attempts    int    `json:"attempts"`
	LockedUntil int64  `json:"lockedUntil"`
	At          int64  `json:"at"`
}

type SecurityStatus struct {
	TwoFactorEnabled   bool        `json:"twoFactorEnabled"`
	TwoFactorEnabledAt int64       `json:"twoFactorEnabledAt"`
	BackupCodesLeft    int         `json:"backupCodesLeft"`
	GuardEnabled       bool        `json:"guardEnabled"`
	GuardMaxAttempts   int         `json:"guardMaxAttempts"`
	GuardLockMinutes   int         `json:"guardLockMinutes"`
	Blocked            []BlockedIP `json:"blocked"`
}

type TwoFactorSetup struct {
	Secret string `json:"secret"`
	URI    string `json:"uri"`
}

func (s *SecurityService) TwoFactorEnabled() bool {
	on, err := s.settingService.getBool(keyTwoFactorEnable)
	if err != nil || !on {
		return false
	}
	secret, _ := s.settingService.getString(keyTwoFactorSecret)
	return secret != ""
}

func (s *SecurityService) Status() (*SecurityStatus, error) {
	st := &SecurityStatus{}
	st.TwoFactorEnabled = s.TwoFactorEnabled()
	st.TwoFactorEnabledAt, _ = s.settingService.getInt64(keyTwoFactorEnabledAt)
	codes, _ := s.loadBackup()
	st.BackupCodesLeft = len(codes)
	en, max, lock := s.guardConfig()
	st.GuardEnabled, st.GuardMaxAttempts, st.GuardLockMinutes = en, max, lock
	st.Blocked = s.blockedList()
	return st, nil
}

// BeginSetup creates a fresh secret that only becomes active after ConfirmSetup.
// While it is on, another app can only take over after it was turned off with a code.
func (s *SecurityService) BeginSetup(account, host string) (*TwoFactorSetup, error) {
	if s.TwoFactorEnabled() {
		return nil, ErrTwoFactorOn
	}
	secret, err := NewTOTPSecret()
	if err != nil {
		return nil, err
	}
	tfMu.Lock()
	tfPending = &pendingSetup{secret: secret, expires: time.Now().Add(pendingTTL)}
	tfMu.Unlock()

	label := "Shabah"
	if host != "" {
		label = "Shabah (" + host + ")"
	}
	if account != "" {
		label += ":" + account
	}
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", "Shabah")
	q.Set("algorithm", "SHA1")
	q.Set("digits", strconv.Itoa(totpDigits))
	q.Set("period", strconv.Itoa(totpPeriod))
	uri := "otpauth://totp/" + url.PathEscape(label) + "?" + q.Encode()
	return &TwoFactorSetup{Secret: secret, URI: uri}, nil
}

// ConfirmSetup activates the pending secret and returns one-time backup codes.
// It ends every session.
func (s *SecurityService) ConfirmSetup(code string) ([]string, error) {
	if s.TwoFactorEnabled() {
		return nil, ErrTwoFactorOn
	}
	tfMu.Lock()
	p := tfPending
	tfMu.Unlock()
	if p == nil || time.Now().After(p.expires) {
		return nil, ErrTwoFactorNotPending
	}
	step, ok := verifyTOTP(p.secret, code, time.Now())
	if !ok {
		return nil, ErrTwoFactorBadCode
	}
	codes, hashes, err := s.makeBackupCodes()
	if err != nil {
		return nil, err
	}
	if err := s.saveTwoFactor(true, p.secret, hashes, time.Now().Unix(), step); err != nil {
		return nil, err
	}
	tfMu.Lock()
	tfPending = nil
	tfMu.Unlock()
	return codes, nil
}

// VerifyLoginCode accepts a current TOTP code or an unused backup code.
func (s *SecurityService) VerifyLoginCode(code string) bool {
	if !s.TwoFactorEnabled() {
		return false
	}
	secret, err := s.settingService.getString(keyTwoFactorSecret)
	if err != nil || secret == "" {
		return false
	}
	if step, ok := verifyTOTP(secret, code, time.Now()); ok {
		tfMu.Lock()
		defer tfMu.Unlock()
		// kept in the database: a restart must not make it good once more
		last, err := s.settingService.getInt64(keyTwoFactorLastStep)
		if err != nil || step <= last {
			return false // already used
		}
		return s.settingService.setInt64(keyTwoFactorLastStep, step) == nil
	}
	return s.consumeBackupCode(code)
}

func (s *SecurityService) Disable(code string) error {
	if !s.TwoFactorEnabled() {
		return ErrTwoFactorDisabled
	}
	if !s.VerifyLoginCode(code) {
		return ErrTwoFactorBadCode
	}
	return s.ResetTwoFactor()
}

// ResetTwoFactor turns the feature off without a code (CLI recovery only).
func (s *SecurityService) ResetTwoFactor() error {
	return s.saveTwoFactor(false, "", []string{}, 0, 0)
}

// saveTwoFactor changes all of it or nothing, and ends every session.
func (s *SecurityService) saveTwoFactor(on bool, secret string, backup []string, at, lastStep int64) error {
	b, err := json.Marshal(backup)
	if err != nil {
		return err
	}
	return writeTx(func(tx *gorm.DB) error {
		for k, v := range map[string]string{keyTwoFactorEnable: strconv.FormatBool(on), keyTwoFactorSecret: secret, keyTwoFactorBackup: string(b),
			keyTwoFactorEnabledAt: strconv.FormatInt(at, 10), keyTwoFactorLastStep: strconv.FormatInt(lastStep, 10)} {
			if err := saveSettingTx(tx, k, v); err != nil {
				return err
			}
		}
		return session.EndAll(tx)
	})
}

func (s *SecurityService) RegenerateBackupCodes(code string) ([]string, error) {
	if !s.TwoFactorEnabled() {
		return nil, ErrTwoFactorDisabled
	}
	if !s.VerifyLoginCode(code) {
		return nil, ErrTwoFactorBadCode
	}
	return s.newBackupCodes()
}

// ---------------------------------------------------------------------------
// Backup codes (stored only as salted SHA-256 hashes)
// ---------------------------------------------------------------------------

func (s *SecurityService) hashCode(code string) string {
	salt, _ := s.settingService.GetSecret()
	h := sha256.New()
	h.Write(salt)
	h.Write([]byte(onlyDigits(code)))
	return hex.EncodeToString(h.Sum(nil))
}

func (s *SecurityService) loadBackup() ([]string, error) {
	raw, err := s.settingService.getString(keyTwoFactorBackup)
	if err != nil || raw == "" {
		return []string{}, err
	}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return []string{}, err
	}
	return list, nil
}

func (s *SecurityService) saveBackup(list []string) error {
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return s.settingService.setString(keyTwoFactorBackup, string(b))
}

func (s *SecurityService) newBackupCodes() ([]string, error) {
	plain, hashes, err := s.makeBackupCodes()
	if err != nil {
		return nil, err
	}
	return plain, s.saveBackup(hashes)
}

func (s *SecurityService) makeBackupCodes() ([]string, []string, error) {
	plain := make([]string, 0, backupCodeCount)
	hashes := make([]string, 0, backupCodeCount)
	for i := 0; i < backupCodeCount; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(100000000))
		if err != nil {
			return nil, nil, err
		}
		d := fmt.Sprintf("%08d", n.Int64())
		plain = append(plain, d[:4]+"-"+d[4:])
		hashes = append(hashes, s.hashCode(d))
	}
	return plain, hashes, nil
}

func (s *SecurityService) consumeBackupCode(code string) bool {
	if len(onlyDigits(code)) != 8 {
		return false
	}
	tfMu.Lock()
	defer tfMu.Unlock()
	list, err := s.loadBackup()
	if err != nil {
		return false
	}
	want := s.hashCode(code)
	for i, h := range list {
		if subtle.ConstantTimeCompare([]byte(h), []byte(want)) == 1 {
			list = append(list[:i], list[i+1:]...)
			return s.saveBackup(list) == nil
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Login guard (in memory; resets when the panel restarts)
// ---------------------------------------------------------------------------

func (s *SecurityService) guardConfig() (bool, int, int) {
	en, err := s.settingService.getBool(keyLoginGuardEnable)
	if err != nil {
		return true, 5, 15 // the database is busy: asking twice more only takes longer
	}
	max, err := s.settingService.getInt(keyLoginGuardMax)
	if err != nil || max < 1 {
		max = 5
	}
	lock, err := s.settingService.getInt(keyLoginGuardLock)
	if err != nil || lock < 1 {
		lock = 15
	}
	return en, max, lock
}

func (s *SecurityService) UpdateGuard(enable bool, maxAttempts, lockMinutes int) error {
	if maxAttempts < 1 || maxAttempts > 100 {
		return errors.New("attempts must be between 1 and 100")
	}
	if lockMinutes < 1 || lockMinutes > 1440 {
		return errors.New("lock time must be between 1 and 1440 minutes")
	}
	if err := s.settingService.setBool(keyLoginGuardEnable, enable); err != nil {
		return err
	}
	if err := s.settingService.setInt(keyLoginGuardMax, maxAttempts); err != nil {
		return err
	}
	return s.settingService.setInt(keyLoginGuardLock, lockMinutes)
}

// GuardCheck reports whether ip is currently locked and for how long.
func (s *SecurityService) GuardCheck(ip string) (bool, time.Duration) {
	en, _, _ := s.guardConfig()
	if !en {
		return false, 0
	}
	guardMu.Lock()
	defer guardMu.Unlock()
	e := guardTable[ip]
	if e == nil {
		return false, 0
	}
	if wait := time.Until(e.lockedUntil); wait > 0 {
		return true, wait
	}
	return false, 0
}

// GuardFail records a failed attempt; returns true if ip just got locked.
func (s *SecurityService) GuardFail(ip string) bool {
	en, max, lock := s.guardConfig()
	if !en {
		return false
	}
	window := time.Duration(lock) * time.Minute
	now := time.Now()
	guardMu.Lock()
	defer guardMu.Unlock()
	e := guardTable[ip]
	if e == nil || now.Sub(e.lastFail) > window {
		e = &guardEntry{}
		guardTable[ip] = e
	}
	e.fails++
	e.lastFail = now
	if e.fails >= max {
		e.lockedUntil = now.Add(window)
		guardRecent = append([]BlockedIP{{IP: ip, Attempts: e.fails, LockedUntil: e.lockedUntil.Unix(), At: now.Unix()}}, guardRecent...)
		if len(guardRecent) > 20 {
			guardRecent = guardRecent[:20]
		}
		e.fails = 0
		return true
	}
	// keep the table small
	if len(guardTable) > 5000 {
		for k, v := range guardTable {
			if now.Sub(v.lastFail) > window && now.After(v.lockedUntil) {
				delete(guardTable, k)
			}
		}
	}
	return false
}

func (s *SecurityService) GuardSuccess(ip string) {
	guardMu.Lock()
	delete(guardTable, ip)
	guardMu.Unlock()
}

func (s *SecurityService) Unblock(ip string) {
	guardMu.Lock()
	defer guardMu.Unlock()
	delete(guardTable, ip)
	kept := guardRecent[:0]
	for _, b := range guardRecent {
		if b.IP != ip {
			kept = append(kept, b)
		}
	}
	guardRecent = kept
}

func (s *SecurityService) blockedList() []BlockedIP {
	guardMu.Lock()
	defer guardMu.Unlock()
	out := make([]BlockedIP, len(guardRecent))
	copy(out, guardRecent)
	sort.SliceStable(out, func(i, j int) bool { return out[i].At > out[j].At })
	return out
}
