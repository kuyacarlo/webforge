// Package secretbox seals small secrets (OAuth tokens, user secret values)
// with AES-256-GCM before they reach the database. The key comes from
// WEBFORGE_SECRET_KEY as 32 base64-encoded bytes.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
)

const (
	EnvKey  = "WEBFORGE_SECRET_KEY"
	KeySize = 32
	version = 1 // first byte of every sealed value, leaves room for key rotation
)

var ErrOpen = errors.New("secretbox: cannot open sealed value")

// Box seals and opens values. It never exposes its key, even when printed.
type Box struct {
	aead cipher.AEAD
}

// New builds a Box from a raw 32-byte key.
func New(key []byte) (*Box, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("secretbox: key must be %d bytes, got %d", KeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secretbox: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secretbox: %w", err)
	}
	return &Box{aead: aead}, nil
}

// FromEnv reads and validates WEBFORGE_SECRET_KEY. Errors never echo the value.
func FromEnv(getenv func(string) string) (*Box, error) {
	raw := strings.TrimSpace(getenv(EnvKey))
	if raw == "" {
		return nil, fmt.Errorf("secretbox: %s is not set (generate one with: openssl rand -base64 32)", EnvKey)
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		if key, err = base64.RawStdEncoding.DecodeString(raw); err != nil {
			return nil, fmt.Errorf("secretbox: %s is not valid base64", EnvKey)
		}
	}
	if len(key) != KeySize {
		return nil, fmt.Errorf("secretbox: %s must decode to %d bytes, got %d", EnvKey, KeySize, len(key))
	}
	return New(key)
}

// Seal encrypts plaintext as version || nonce || ciphertext+tag.
func (b *Box) Seal(plaintext []byte) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize(), 1+b.aead.NonceSize()+len(plaintext)+b.aead.Overhead())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("secretbox: nonce: %w", err)
	}
	out := append([]byte{version}, nonce...)
	return b.aead.Seal(out, nonce, plaintext, nil), nil
}

// Open decrypts a value produced by Seal.
func (b *Box) Open(sealed []byte) ([]byte, error) {
	ns := b.aead.NonceSize()
	if len(sealed) < 1+ns+b.aead.Overhead() || sealed[0] != version {
		return nil, ErrOpen
	}
	pt, err := b.aead.Open(nil, sealed[1:1+ns], sealed[1+ns:], nil)
	if err != nil {
		return nil, ErrOpen
	}
	return pt, nil
}

// SealString and OpenString are string conveniences for token columns.
func (b *Box) SealString(s string) ([]byte, error) { return b.Seal([]byte(s)) }

func (b *Box) OpenString(sealed []byte) (string, error) {
	pt, err := b.Open(sealed)
	return string(pt), err
}

// Format, String and LogValue keep the key out of logs and error messages.
func (Box) Format(f fmt.State, _ rune) { io.WriteString(f, "secretbox.Box{REDACTED}") }
func (Box) String() string             { return "secretbox.Box{REDACTED}" }
func (Box) LogValue() slog.Value       { return slog.StringValue("secretbox.Box{REDACTED}") }
