package appregistry

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	tokenKeyBits    = 3072
	tokenKeyMode    = 0o400
	tokenPublicMode = 0o444
)

// EnsureTokenKey makes the key that signs the registry's tokens where an install has no chart to make it
// (a single host, EXC-677): once, at keyPath, for provisioning alone. Every run writes the key's public
// half to publicPath, the file zot verifies tokens with. A key that is there is never replaced: a new one
// would retire every project's pull credential.
func EnsureTokenKey(keyPath, publicPath string) error {
	public, err := tokenKeyPublicPEM(keyPath)
	if err != nil {
		return fmt.Errorf("the registry token key %s: %w", keyPath, err)
	}
	return writeWhole(publicPath, public, tokenPublicMode)
}

// tokenKeyPublicPEM reads the key at keyPath, making it when there is none, and answers its public half.
func tokenKeyPublicPEM(keyPath string) ([]byte, error) {
	raw, err := os.ReadFile(keyPath)
	if errors.Is(err, fs.ErrNotExist) {
		raw, err = newTokenKey(keyPath)
	}
	if err != nil {
		return nil, err
	}
	key, err := parseSigningKey(raw)
	if err != nil {
		return nil, err
	}
	if _, err := methodFor(key); err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

func newTokenKey(keyPath string) ([]byte, error) {
	key, err := rsa.GenerateKey(rand.Reader, tokenKeyBits)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	raw := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	return raw, writeWhole(keyPath, raw, tokenKeyMode)
}

// writeWhole puts body at path through a rename, so a reader never sees half a file and a stopped run leaves the old one.
func writeWhole(path string, body []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err := temp.Write(body); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Chmod(mode); err != nil {
		temp.Close()
		return err
	}
	// Synced before the rename and the directory after it: a power cut leaves the old file or the whole new one.
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(dir string) error {
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer handle.Close()
	return handle.Sync()
}
