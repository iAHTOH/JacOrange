package p2p

import (
	"crypto/ed25519"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadOrCreateKeyIsStable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.key")
	k1, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatalf("first load: %v", err)
	}
	k2, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatalf("second load: %v", err)
	}
	if k1.PublicHex() != k2.PublicHex() {
		t.Fatal("the key changed across loads: subscribers would lose the node")
	}
	if len(k1.PublicHex()) != 64 {
		t.Fatalf("PublicHex has %d chars, want 64", len(k1.PublicHex()))
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Errorf("key file mode = %o, want 600", perm)
	}
}

func TestLoadOrCreateKeyRejectsGarbage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.key")
	if err := os.WriteFile(path, []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(path); err == nil {
		t.Fatal("a malformed key file must be an error, not a silent regeneration")
	}
}

// The whole federation rests on this: the descriptor is signed with the key
// whose public half is the BEP 44 target.
func TestNodeKeySigns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.key")
	k, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("descriptor")
	sig := ed25519.Sign(k.Private, msg)
	if !ed25519.Verify(k.Public, msg, sig) {
		t.Fatal("signature does not verify against the public key")
	}
	if !strings.HasPrefix(k.PublicHex(), strings.ToLower(k.PublicHex())) {
		t.Fatal("PublicHex must be lower-case hex")
	}
}
