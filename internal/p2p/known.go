package p2p

import "sync"

// knownSet is the RAM image of `torrents.btih`. DHT traffic is thousands of
// events a minute and every one of them asks "do we have this?" — doing that
// with a SELECT would drown the database, so the whole set lives in memory and
// the database is written in batches instead.
//
// It grows as records are stored, so a hash is asked about once: after the
// spider resolved it (or a bundle delivered it) the hash is in the set and
// further DHT noise about it is filtered without any work.
type knownSet struct {
	mu sync.RWMutex
	// The value is `is_private`: a private torrent is known to the index but
	// must never be resolved by the spider or answered to a get_peers, so the
	// two questions ("do we have it?" and "may we touch it?") are one lookup.
	m map[[20]byte]bool
}

func newKnownSet() *knownSet {
	return &knownSet{m: make(map[[20]byte]bool, 1<<16)}
}

func (k *knownSet) Has(h [20]byte) bool {
	k.mu.RLock()
	_, ok := k.m[h]
	k.mu.RUnlock()
	return ok
}

// Private reports whether the hash is known and marked private. An unknown
// hash is not private: it is simply not indexed yet.
func (k *knownSet) Private(h [20]byte) bool {
	k.mu.RLock()
	priv := k.m[h]
	k.mu.RUnlock()
	return priv
}

// Add reports whether the hash was new. The caller uses that to decide if a
// changed record has to be taken into account.
func (k *knownSet) Add(h [20]byte, private bool) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	wasPrivate, ok := k.m[h]
	if ok && (!private || wasPrivate) {
		return false
	}
	// A record that gained privacy keeps the flag even though it is not new.
	k.m[h] = private || wasPrivate
	return !ok
}

func (k *knownSet) Len() int {
	k.mu.RLock()
	n := len(k.m)
	k.mu.RUnlock()
	return n
}
