// Package crypto implements Stash's authenticated encryption and password hashing
// using only the Go standard library:
//   - HKDF-SHA256 for deriving independent AES encryption and HMAC signing keys
//   - AES-256-GCM with per-item/per-blob Associated Authenticated Data (AAD)
//   - 64 KiB chunked seekable/random-access AES-256-GCM file streams (see stream.go)
//   - PBKDF2-SHA256 (600,000 iterations) with constant-time password verification
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

const pbkdf2Iter = 600000

// DeriveKeys derives independent 32-byte AES encryption and HMAC signing keys
// from the master secret using HKDF-SHA256.
func DeriveKeys(secret string) (encKey, macKey []byte) {
	encKey, err := hkdf.Key(sha256.New, []byte(secret), nil, "stash-enc-v1", 32)
	if err != nil {
		panic("hkdf enc: " + err.Error())
	}
	macKey, err = hkdf.Key(sha256.New, []byte(secret), nil, "stash-mac-v1", 32)
	if err != nil {
		panic("hkdf mac: " + err.Error())
	}
	return encKey, macKey
}

// DeriveLegacyEncKey derives the pre-HKDF AES key (HMAC-SHA256) used to migrate
// legacy items and blobs on startup.
func DeriveLegacyEncKey(secret string) []byte {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("stash-enc-v1"))
	return m.Sum(nil)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// Seal encrypts plaintext with AES-256-GCM without AAD; output = nonce || ciphertext.
func Seal(key, plaintext []byte) ([]byte, error) {
	return SealWithAAD(key, plaintext, nil)
}

// SealWithAAD encrypts plaintext with AES-256-GCM bound to aad; output = nonce || ciphertext.
func SealWithAAD(key, plaintext, aad []byte) ([]byte, error) {
	g, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return g.Seal(nonce, nonce, plaintext, aad), nil
}

// Open decrypts ciphertext produced by Seal.
func Open(key, data []byte) ([]byte, error) {
	return OpenWithAAD(key, data, nil)
}

// OpenWithAAD decrypts ciphertext produced by SealWithAAD and verifies aad.
func OpenWithAAD(key, data, aad []byte) ([]byte, error) {
	g, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(data) < g.NonceSize() {
		return nil, errors.New("ciphertext too short")
	}
	return g.Open(nil, data[:g.NonceSize()], data[g.NonceSize():], aad)
}

// DeriveSubkey derives an independent 32-byte key for one purpose from an existing 32-byte key.
func DeriveSubkey(key []byte, purpose string) []byte {
	k, err := hkdf.Expand(sha256.New, key, purpose, 32)
	if err != nil {
		panic("hkdf " + purpose + ": " + err.Error())
	}
	return k
}

// HashPassword hashes pw with randomly salted PBKDF2-SHA256 and returns "pbkdf2$iter$salt$hash" (base64).
func HashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	return hashPasswordSalted(pw, salt)
}

// HashConfiguredPassword hashes a password supplied in configuration. The salt is derived from the
// master secret rather than random, so the result is unique to this install but stable across
// restarts and only changes when the password (or secret) does.
func HashConfiguredPassword(pw, secret string) (string, error) {
	salt, err := hkdf.Key(sha256.New, []byte(secret), nil, "stash-password-salt-v1", 16)
	if err != nil {
		return "", err
	}
	return hashPasswordSalted(pw, salt)
}

func hashPasswordSalted(pw string, salt []byte) (string, error) {
	dk, err := pbkdf2.Key(sha256.New, pw, salt, pbkdf2Iter, 32)
	if err != nil {
		return "", err
	}
	e := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2$%d$%s$%s", pbkdf2Iter, e.EncodeToString(salt), e.EncodeToString(dk)), nil
}

// VerifyPassword verifies pw against an encoded PBKDF2-SHA256 hash in constant time.
func VerifyPassword(pw, encoded string) bool {
	p := strings.Split(encoded, "$")
	if len(p) != 4 || p[0] != "pbkdf2" {
		return false
	}
	var iter int
	if _, err := fmt.Sscanf(p[1], "%d", &iter); err != nil || iter < 1 {
		return false
	}
	e := base64.RawStdEncoding
	salt, err1 := e.DecodeString(p[2])
	want, err2 := e.DecodeString(p[3])
	if err1 != nil || err2 != nil {
		return false
	}
	dk, err := pbkdf2.Key(sha256.New, pw, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(dk, want) == 1
}
