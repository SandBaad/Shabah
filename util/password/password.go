// Package password keeps the panel's login as a hash.
package password

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
)

// Argon2id with the smallest settings OWASP recommends: panels run on small servers.
const (
	memory  = 19 * 1024 // KiB
	passes  = 2
	lanes   = 1
	saltLen = 16
	keyLen  = 32
)

// every check takes 19 MB for a moment; many at once must not take them all
var turn = make(chan struct{}, 2)

func derive(plain string, salt []byte, m, t uint32, p uint8, n uint32) []byte {
	turn <- struct{}{}
	defer func() { <-turn }()
	return argon2.IDKey([]byte(plain), salt, t, m, p, n)
}

// Hash is what is stored for a password.
func Hash(plain string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	b := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, memory, passes, lanes,
		b.EncodeToString(salt), b.EncodeToString(derive(plain, salt, memory, passes, lanes, keyLen))), nil
}

type parts struct {
	m, t      uint32
	p         uint8
	salt, key []byte
}

func parse(stored string) (h parts, ok bool) {
	f := strings.Split(stored, "$")
	if len(f) != 6 || f[0] != "" || f[1] != "argon2id" || f[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return h, false
	}
	if n, err := fmt.Sscanf(f[3], "m=%d,t=%d,p=%d", &h.m, &h.t, &h.p); err != nil || n != 3 {
		return h, false
	}
	var err1, err2 error
	h.salt, err1 = base64.RawStdEncoding.DecodeString(f[4])
	h.key, err2 = base64.RawStdEncoding.DecodeString(f[5])
	// a database from somewhere else must not ask for all the memory there is
	return h, err1 == nil && err2 == nil && len(h.salt) >= 8 && len(h.key) >= 16 && len(h.key) <= 64 &&
		h.m >= 8 && h.m <= 256*1024 && h.t >= 1 && h.t <= 10 && h.p >= 1 && h.p <= 8
}

func isBcrypt(stored string) bool { return strings.HasPrefix(stored, "$2") && len(stored) == 60 }

// Hashed reports whether stored is a hash; if not, it is a password from
// before 1.26.1, which was kept as it is.
func Hashed(stored string) bool {
	_, ok := parse(stored)
	return ok || isBcrypt(stored)
}

// Current reports whether stored is a hash as Hash makes it. One that came
// over from 3x-ui is not.
func Current(stored string) bool { _, ok := parse(stored); return ok }

// Same compares a password with the stored hash.
func Same(stored, plain string) bool {
	if h, ok := parse(stored); ok {
		return subtle.ConstantTimeCompare(derive(plain, h.salt, h.m, h.t, h.p, uint32(len(h.key))), h.key) == 1
	}
	if isBcrypt(stored) {
		return bcrypt.CompareHashAndPassword([]byte(stored), []byte(plain)) == nil
	}
	return stored != "" && subtle.ConstantTimeCompare([]byte(stored), []byte(plain)) == 1
}
