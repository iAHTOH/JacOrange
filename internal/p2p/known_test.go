package p2p

import "testing"

func hashOf(b byte) [20]byte {
	var h [20]byte
	for i := range h {
		h[i] = b
	}
	return h
}

func TestKnownSetAddReportsNew(t *testing.T) {
	k := newKnownSet()
	h := hashOf(1)
	if !k.Add(h, false) {
		t.Fatal("first Add must report the hash as new")
	}
	if k.Add(h, false) {
		t.Fatal("second Add must report the hash as already known")
	}
	if k.Len() != 1 {
		t.Fatalf("Len = %d, want 1", k.Len())
	}
	if !k.Has(h) || k.Private(h) {
		t.Fatalf("Has/Private = %v/%v, want true/false", k.Has(h), k.Private(h))
	}
}

// A record that turns out to be private keeps the flag: the spider must not
// resolve it again and get_peers must stop naming it.
func TestKnownSetPrivateSticky(t *testing.T) {
	k := newKnownSet()
	h := hashOf(2)
	k.Add(h, false)
	if k.Add(h, true) {
		t.Fatal("adding privacy to a known hash is not a new hash")
	}
	if !k.Private(h) {
		t.Fatal("private flag was not raised")
	}
	if _, ok := k.m[h]; !ok || !k.m[h] {
		t.Fatalf("map entry = %v, want private", k.m[h])
	}
	if k.Len() != 1 {
		t.Fatalf("Len = %d, want 1", k.Len())
	}
}

func TestKnownSetPrivateOnly(t *testing.T) {
	k := newKnownSet()
	h := hashOf(3)
	if !k.Add(h, true) {
		t.Fatal("first Add of a private hash must report new")
	}
	if !k.Has(h) || !k.Private(h) {
		t.Fatal("private hash must be both known and private")
	}
}

func TestKnownSetUnknownIsNotPrivate(t *testing.T) {
	k := newKnownSet()
	if k.Has(hashOf(9)) || k.Private(hashOf(9)) {
		t.Fatal("unknown hash must be neither known nor private")
	}
}
