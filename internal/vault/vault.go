package vault

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/rickdaalhuizen/agentd/internal/store"
)

const keyBytes = 32

type Vault struct {
	aead cipher.AEAD
}

func Load(keyPath string) (*Vault, error) {
	key, err := os.ReadFile(keyPath)
	if errors.Is(err, fs.ErrNotExist) {
		key = make([]byte, keyBytes)
		rand.Read(key)
		err = os.WriteFile(keyPath, key, 0o600)
	}
	if err != nil {
		return nil, err
	}
	if len(key) != keyBytes {
		return nil, fmt.Errorf("vault: %s holds %d bytes, want %d", keyPath, len(key), keyBytes)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Vault{aead}, nil
}

func (v *Vault) Seal(plaintext []byte) (nonce, ciphertext []byte) {
	nonce = make([]byte, v.aead.NonceSize())
	rand.Read(nonce)
	return nonce, v.aead.Seal(nil, nonce, plaintext, nil)
}

func (v *Vault) Open(nonce, ciphertext []byte) ([]byte, error) {
	return v.aead.Open(nil, nonce, ciphertext, nil)
}

// Credential returns the saved secret and the one host it may go to, or sql.ErrNoRows.
func (v *Vault) Credential(ctx context.Context, db *store.DB, name string) (secret, allowedHost string, err error) {
	var nonce, ciphertext []byte
	err = db.Read.QueryRowContext(ctx, `SELECT allowed_host, nonce, ciphertext FROM credentials WHERE name = ?`, name).
		Scan(&allowedHost, &nonce, &ciphertext)
	if err != nil {
		return "", "", err
	}
	plain, err := v.Open(nonce, ciphertext)
	return string(plain), allowedHost, err
}

func (v *Vault) SaveCredential(ctx context.Context, db *store.DB, name, allowedHost, secret string) error {
	nonce, ciphertext := v.Seal([]byte(secret))
	_, err := db.Write.ExecContext(ctx, `INSERT INTO credentials (name, allowed_host, ciphertext, nonce, created_at_unix_ms)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET allowed_host = excluded.allowed_host,
			ciphertext = excluded.ciphertext, nonce = excluded.nonce`,
		name, allowedHost, ciphertext, nonce, time.Now().UnixMilli())
	return err
}
