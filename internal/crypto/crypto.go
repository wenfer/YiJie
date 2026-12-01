package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// StableGUID returns a deterministic 32-character lowercase hex GUID (FR-13)
// derived from a namespace and key.
func StableGUID(namespace, key string) string {
	sum := md5.Sum([]byte(namespace + ":" + key))
	return hex.EncodeToString(sum[:])
}

// RandomGUID returns a random 32-character lowercase hex GUID.
func RandomGUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// RandomToken returns a URL-safe random token string.
func RandomToken(numBytes int) (string, error) {
	if numBytes <= 0 {
		numBytes = 32
	}
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// HashPassword hashes a plaintext password using bcrypt (DefaultCost).
func HashPassword(password string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// VerifyPassword compares a plaintext password against a bcrypt hash.
func VerifyPassword(hash, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// HashToken returns SHA-256 hex digest of an auth token for storage.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// EncryptAESGCM encrypts plaintext using AES-256-GCM with the provided 32-byte key.
func EncryptAESGCM(key, plaintext []byte) (string, error) {
	if len(key) != 32 {
		return "", errors.New("master key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ct := gcm.Seal(nonce, nonce, plaintext, nil)
	return "enc:v1:" + base64.StdEncoding.EncodeToString(ct), nil
}

// DecryptAESGCM decrypts an enc:v1: payload produced by EncryptAESGCM.
func DecryptAESGCM(key []byte, encoded string) ([]byte, error) {
	if len(key) != 32 {
		return nil, errors.New("master key must be 32 bytes")
	}
	if !strings.HasPrefix(encoded, "enc:v1:") {
		return nil, errors.New("unsupported ciphertext format")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, "enc:v1:"))
	if err != nil {
		return nil, fmt.Errorf("decode ciphertext: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(raw) < gcm.NonceSize() {
		return nil, errors.New("ciphertext too short")
	}
	nonce, ct := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	return gcm.Open(nil, nonce, ct, nil)
}
