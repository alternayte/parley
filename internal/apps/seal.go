package apps

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
)

// KeySize is the size of every AES-256 key (D-13).
const KeySize = 32

// ErrDecrypt hides the reason a ciphertext failed to open.
var ErrDecrypt = errors.New("decrypt failed")

// Seal encrypts plaintext with AES-256-GCM and a random nonce.
func Seal(key, plaintext, aad []byte) (ciphertext, nonce []byte, err error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, fmt.Errorf("nonce: %w", err)
	}
	return gcm.Seal(nil, nonce, plaintext, aad), nonce, nil
}

// Open decrypts a ciphertext made by Seal.
func Open(key, ciphertext, nonce, aad []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, ErrDecrypt
	}
	out, err := gcm.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return out, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("key must be %d bytes", KeySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("aes: %w", err)
	}
	return cipher.NewGCM(block)
}

// NewKey returns a random 32-byte key.
func NewKey() ([]byte, error) {
	k := make([]byte, KeySize)
	if _, err := rand.Read(k); err != nil {
		return nil, fmt.Errorf("key: %w", err)
	}
	return k, nil
}

// LoadMasterKey reads the master key from PARLEY_MASTER_KEY or PARLEY_MASTER_KEY_FILE (base64, 32 bytes).
func LoadMasterKey(value, file string) ([]byte, error) {
	if value == "" && file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read master key file: %w", err)
		}
		value = string(b)
	}
	return ParseKey(value)
}

// ParseKey decodes a base64 32-byte key.
func ParseKey(value string) ([]byte, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, errors.New("master key is not set: set PARLEY_MASTER_KEY to 32 random bytes in base64")
	}
	k, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, errors.New("master key is not valid base64")
	}
	if len(k) != KeySize {
		return nil, fmt.Errorf("master key has %d bytes: it must have %d", len(k), KeySize)
	}
	return k, nil
}
