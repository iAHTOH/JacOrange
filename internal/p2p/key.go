package p2p

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// NodeKey is the identity of this node in the BEP 44 federation: the public
// half is the DHT target other nodes subscribe to, the private half signs every
// published bundle descriptor. It is created once and kept in the state
// directory with 0600 — losing it makes the node a stranger to its subscribers.
type NodeKey struct {
	Private ed25519.PrivateKey
	Public  ed25519.PublicKey
}

// LoadOrCreateKey reads the key from path, generating and storing a new one on
// first start. The file holds the 32-byte seed as hex, so it is readable by a
// human and by any ed25519 implementation.
func LoadOrCreateKey(path string) (*NodeKey, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		seed, decErr := hex.DecodeString(strings.TrimSpace(string(data)))
		if decErr == nil && len(seed) == ed25519.SeedSize {
			priv := ed25519.NewKeyFromSeed(seed)
			return &NodeKey{Private: priv, Public: priv.Public().(ed25519.PublicKey)}, nil
		}
		return nil, fmt.Errorf("node key %s is not a 32-byte hex seed", path)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.WriteString(hex.EncodeToString(seed) + "\n"); err != nil {
		f.Close()
		os.Remove(path)
		return nil, err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return nil, err
	}
	priv := ed25519.NewKeyFromSeed(seed)
	return &NodeKey{Private: priv, Public: priv.Public().(ed25519.PublicKey)}, nil
}

// PublicHex is what the operator pastes into another node's peer list.
func (k *NodeKey) PublicHex() string {
	if k == nil || len(k.Public) == 0 {
		return ""
	}
	return hex.EncodeToString(k.Public)
}
