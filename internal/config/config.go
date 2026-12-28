// Package config loads and validates Stash runtime settings from environment variables.
package config

import (
	"errors"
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

// LoadFromEnv reads and validates Stash configuration from OS environment variables.
func LoadFromEnv() (Config, error) {
	secret := os.Getenv("STASH_SECRET")
	if len(secret) < 16 || IsPlaceholder(secret) {
		return Config{}, errors.New("STASH_SECRET must be set to a non-placeholder secret (>=16 chars); e.g. openssl rand -hex 32")
	}

	pwHash := os.Getenv("STASH_PASSWORD_HASH")
	if pwHash == "" {
		pw := os.Getenv("STASH_PASSWORD")
		if pw == "" || IsPlaceholder(pw) {
			return Config{}, errors.New("set a non-placeholder STASH_PASSWORD or STASH_PASSWORD_HASH")
		}
		var err error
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
