package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/argon2"
)

// Passwords are hashed with argon2id, with the parameters RFC 9106 recommends for a memory-constrained setting, in the usual
// encoded form ($argon2id$v=19$m=...,t=...,p=...$salt$hash) so stronger parameters can be chosen later without breaking old hashes.
const (
	argonKeyLen  = 32
	argonSaltLen = 16
)

// argonParams are what a new hash costs.
type argonParams struct {
	memory  uint32 // KiB
	time    uint32
	threads uint8
}

// params are the parameters of new hashes. Only tests change them, with UseCheapHashesInTests.
var params = argonParams{memory: 64 * 1024, time: 3, threads: 4}

// UseCheapHashesInTests makes new password hashes take 64 KiB and one pass instead of 64 MiB and three, for test binaries
// that hash many passwords: call it from TestMain, before any test runs. The hub never calls it. Hashes made before or after
// still check either way, because CheckPassword reads the parameters from the hash. Outside a test binary it panics, so the hub's
// cost cannot be lowered by mistake.
func UseCheapHashesInTests() {
	if !testing.Testing() {
		panic("auth: UseCheapHashesInTests outside a test binary")
	}
	params = argonParams{memory: 64, time: 1, threads: 1}
}

var b64 = base64.RawStdEncoding

// hashing bounds the hashes computed at once, each of which takes params.memory: password sign-ins need no session, so without a
// bound a burst of them would take as much memory as it likes. The others wait their turn.
var hashing = make(chan struct{}, 2)

func idKey(password, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte {
	hashing <- struct{}{}
	defer func() { <-hashing }()
	return argon2.IDKey(password, salt, time, memory, threads, keyLen)
}

// HashPassword returns the encoded argon2id hash of a password.
func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	p := params
	key := idKey([]byte(password), salt, p.time, p.memory, p.threads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, p.memory, p.time, p.threads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// CheckPassword reports whether password matches an encoded hash, with the parameters the hash names.
func CheckPassword(encoded, password string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errors.New("not an argon2id hash")
	}
	var version int
	var memory, time uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, errors.New("unknown argon2 version")
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &time, &threads); err != nil {
		return false, errors.New("bad argon2 parameters")
	}
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return false, err
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil {
		return false, err
	}
	got := idKey([]byte(password), salt, time, memory, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// dummyHash is checked against when there is no user or no password, so a failed sign-in costs the same time in every case. It
// is made the first time it is needed, not when the program starts.
var dummyHash = sync.OnceValue(func() string {
	hash, _ := HashPassword("not a password anyone has")
	return hash
})

// CheckNoPassword spends the time of a password check and fails.
func CheckNoPassword(password string) {
	_, _ = CheckPassword(dummyHash(), password)
}

// NewPassword makes a random password: 26 characters of base32, 130 bits.
func NewPassword() string { return rand.Text() }
