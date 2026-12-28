// Package config loads and validates Stash runtime settings from environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"stash/internal/crypto"
)

// Config holds validated runtime settings for the Stash server.
type Config struct {
	Addr           string
	DataDir        string
	User           string
	Secret         string
	PasswordHash   string
	MaxUploadBytes int64
	TrustedProxy   string
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// IsPlaceholder reports whether v looks like an unedited template placeholder such as "<your-password>".
func IsPlaceholder(v string) bool {
	s := strings.TrimSpace(v)
	return len(s) >= 2 && strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">")
}

// minStrongSecret is the shortest secret accepted for new data. The secret is the only thing
// protecting a copied vault or backup and is used without key stretching, so it has to be random and
// long rather than memorable.
const minStrongSecret = 32

// WeakSecret reports whether secret is shorter than what new vaults require.
func WeakSecret(secret string) bool { return len(secret) < minStrongSecret }

// ErrWeakSecret is returned when a secret that will protect new data is too short.
var ErrWeakSecret = fmt.Errorf("the secret must be a random value of at least %d characters; generate one with: openssl rand -hex 32", minStrongSecret)

func loadSecret(key string) (string, error) {
	secret := os.Getenv(key)
	if len(secret) < 16 || IsPlaceholder(secret) {
		return "", errors.New(key + " must be set to a random, non-placeholder secret; e.g. openssl rand -hex 32")
	}
	return secret, nil
}

// Rotation holds the settings for changing the master secret of an existing vault.
type Rotation struct {
	DataDir   string
	Secret    string
	NewSecret string
}

// LoadRotationFromEnv reads the current secret from STASH_SECRET and its replacement from STASH_NEW_SECRET.
func LoadRotationFromEnv() (Rotation, error) {
	secret, err := loadSecret("STASH_SECRET")
	if err != nil {
		return Rotation{}, err
	}
	next, err := loadSecret("STASH_NEW_SECRET")
	if err != nil {
		return Rotation{}, err
	}
	if WeakSecret(next) {
		return Rotation{}, fmt.Errorf("STASH_NEW_SECRET: %w", ErrWeakSecret)
	}
	if next == secret {
		return Rotation{}, errors.New("STASH_NEW_SECRET is the same as STASH_SECRET")
	}
	return Rotation{DataDir: env("STASH_DATA", "data"), Secret: secret, NewSecret: next}, nil
}

// LoadFromEnv reads and validates Stash configuration from OS environment variables.
func LoadFromEnv() (Config, error) {
	secret, err := loadSecret("STASH_SECRET")
	if err != nil {
		return Config{}, err
	}

	pwHash := os.Getenv("STASH_PASSWORD_HASH")
	if pwHash == "" {
		pw := os.Getenv("STASH_PASSWORD")
		if pw == "" || IsPlaceholder(pw) {
			return Config{}, errors.New("set a non-placeholder STASH_PASSWORD or STASH_PASSWORD_HASH")
		}
		pwHash, err = crypto.HashConfiguredPassword(pw, secret)
		if err != nil {
			return Config{}, err
		}
	}

	maxMB, err := strconv.ParseInt(env("STASH_MAX_UPLOAD_MB", "100"), 10, 64)
	if err != nil || maxMB <= 0 {
		return Config{}, errors.New("STASH_MAX_UPLOAD_MB must be a positive integer")
	}

	return Config{
		Addr:           env("STASH_ADDR", "127.0.0.1:8080"),
		DataDir:        env("STASH_DATA", "data"),
		User:           env("STASH_USER", "admin"),
		Secret:         secret,
		PasswordHash:   pwHash,
		MaxUploadBytes: maxMB << 20,
		TrustedProxy:   env("STASH_TRUSTED_PROXY", "127.0.0.1,::1"),
	}, nil
}
