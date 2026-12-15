package core

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/crypto/pbkdf2"
)

// Vault encrypts mailbox auth codes at rest with AES-256-GCM.
// Key source, in order:
//  1. YOUSHU_MASTER_PASSWORD env -> PBKDF2-SHA256 derived key (salt in data dir)
//  2. random key file <dataDir>/master.key (0600), generated on first run
type Vault struct {
	gcm cipher.AEAD
}

func OpenVault(dataDir string) (*Vault, error) {
	var key []byte
	if pw := os.Getenv("YOUSHU_MASTER_PASSWORD"); pw != "" {
		saltPath := filepath.Join(dataDir, "master.salt")
		salt, err := os.ReadFile(saltPath)
		if errors.Is(err, os.ErrNotExist) {
			salt = make([]byte, 16)
			if _, err := io.ReadFull(rand.Reader, salt); err != nil {
				return nil, err
			}
			if err := os.WriteFile(saltPath, salt, 0o600); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
		key = pbkdf2.Key([]byte(pw), salt, 210000, 32, sha256.New)
	} else {
		keyPath := filepath.Join(dataDir, "master.key")
		b, err := os.ReadFile(keyPath)
		if errors.Is(err, os.ErrNotExist) {
			b = make([]byte, 32)
			if _, err := io.ReadFull(rand.Reader, b); err != nil {
				return nil, err
			}
			if err := os.WriteFile(keyPath, b, 0o600); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
		if len(b) != 32 {
			return nil, fmt.Errorf("master.key corrupted (len %d)", len(b))
		}
		key = b
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Vault{gcm: gcm}, nil
}

func (v *Vault) Encrypt(plain string) (string, error) {
	nonce := make([]byte, v.gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ct := v.gcm.Seal(nonce, nonce, []byte(plain), nil)
	return base64.StdEncoding.EncodeToString(ct), nil
}

func (v *Vault) Decrypt(enc string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return "", err
	}
	if len(raw) < v.gcm.NonceSize() {
		return "", errors.New("ciphertext too short")
	}
	pt, err := v.gcm.Open(nil, raw[:v.gcm.NonceSize()], raw[v.gcm.NonceSize():], nil)
	if err != nil {
		return "", fmt.Errorf("decrypt auth code (master password changed?): %w", err)
	}
	return string(pt), nil
}
