package pgdb

import (
	"context"
	"time"

	"jacorange/internal/p2p"
)

// p2p.Store: the persistence the DHT spider and the BEP 44 federation need.
// They only exist on the btih-keyed schema — a torrent nobody indexed on a
// tracker has no bucket to live in, so the record model of internal/p2p *is*
// the row of this package.

var _ p2p.Store = (*DB)(nil)

// KnownInfoHashes answers which of the given info-hashes the store already
// holds. It is the spider's admission filter: querying the DHT for metadata of
// a torrent that is already indexed is wasted work.
func (db *DB) KnownInfoHashes(hashes [][20]byte) ([]bool, error) {
	out := make([]bool, len(hashes))
	if len(hashes) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT btih FROM jacorange_torrents WHERE btih = ANY($1)`, hashBytes(hashes))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	known := make(map[[20]byte]struct{}, len(hashes))
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if len(raw) != 20 {
			continue
		}
		var h [20]byte
		copy(h[:], raw)
		known[h] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, h := range hashes {
		_, out[i] = known[h]
	}
	return out, nil
}

// InfoHashes streams every info-hash in the store to fn. It is called once at
// start by the P2P engine, which keeps the set in RAM so that DHT traffic never
// causes a query per hash.
func (db *DB) InfoHashes(fn func(hash [20]byte, private bool) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	rows, err := db.pool.Query(ctx, `SELECT btih, is_private FROM jacorange_torrents`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			raw     []byte
			private bool
		)
		if err := rows.Scan(&raw, &private); err != nil {
			return err
		}
		if len(raw) != 20 {
			continue
		}
		var h [20]byte
		copy(h[:], raw)
		if err := fn(h, private); err != nil {
			return err
		}
	}
	return rows.Err()
}

// FreshInfoHashes returns the public info-hashes that changed most recently.
func (db *DB) FreshInfoHashes(limit int) ([][20]byte, error) {
	if limit <= 0 {
		limit = 25
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rows, err := db.pool.Query(ctx, `
		SELECT btih FROM jacorange_torrents
		 WHERE NOT is_private
		 ORDER BY updated_at DESC
		 LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][20]byte
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if len(raw) != 20 {
			continue
		}
		var h [20]byte
		copy(h[:], raw)
		out = append(out, h)
	}
	return out, rows.Err()
}

// InfoHashCount is the size of the index, reported by /stats.
func (db *DB) InfoHashCount() (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var n int64
	err := db.pool.QueryRow(ctx, `SELECT count(*) FROM jacorange_torrents`).Scan(&n)
	return n, err
}

// Delta returns the records whose publication cursor moved past afterSeq,
// ordered by seq_id. It is the federation's outbound queue: seq_id only moves
// when a record's content actually changed, so a re-parse that produced the
// same data never re-publishes it.
func (db *DB) Delta(afterSeq int64, limit int) ([]p2p.Record, error) {
	if limit <= 0 || limit > 5000 {
		limit = 500
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT `+torrentColumns+` FROM jacorange_torrents
		  WHERE seq_id > $1 ORDER BY seq_id LIMIT $2`, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []p2p.Record
	for rows.Next() {
		rec, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// Peers lists the federation members whose signed record has not expired yet.
func (db *DB) Peers(limit int) ([]p2p.Peer, error) {
	if limit <= 0 {
		limit = 200
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rows, err := db.pool.Query(ctx, `
		SELECT public_key, addr, name, seq, last_seen, valid_until, active, trust_level
		  FROM jacorange_p2p_peers
		 ORDER BY last_seen DESC
		 LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []p2p.Peer
	for rows.Next() {
		var (
			peer p2p.Peer
			key  []byte
		)
		if err := rows.Scan(&key, &peer.Addr, &peer.Name, &peer.Seq,
			&peer.LastSeen, &peer.ValidUntil, &peer.Active, &peer.TrustLevel); err != nil {
			return nil, err
		}
		if len(key) != 32 {
			continue
		}
		copy(peer.PublicKey[:], key)
		out = append(out, peer)
	}
	return out, rows.Err()
}

// UpsertPeer stores a peer record. It only ever grows: a record signed with an
// older sequence number must not roll back what the node has already seen.
func (db *DB) UpsertPeer(peer p2p.Peer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := db.pool.Exec(ctx, `
		INSERT INTO jacorange_p2p_peers (public_key, addr, name, seq, last_seen, valid_until, active, trust_level)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (public_key) DO UPDATE SET
			addr        = CASE WHEN EXCLUDED.seq >= jacorange_p2p_peers.seq THEN EXCLUDED.addr ELSE jacorange_p2p_peers.addr END,
			name        = CASE WHEN EXCLUDED.seq >= jacorange_p2p_peers.seq THEN EXCLUDED.name ELSE jacorange_p2p_peers.name END,
			seq         = GREATEST(jacorange_p2p_peers.seq, EXCLUDED.seq),
			last_seen   = EXCLUDED.last_seen,
			valid_until = CASE WHEN EXCLUDED.seq >= jacorange_p2p_peers.seq
			                   THEN EXCLUDED.valid_until ELSE jacorange_p2p_peers.valid_until END,
			active      = EXCLUDED.active,
			trust_level = EXCLUDED.trust_level`,
		peer.PublicKey[:], peer.Addr, peer.Name, peer.Seq, peer.LastSeen, peer.ValidUntil, peer.Active, trustLevel(peer.TrustLevel))
	return err
}

// trustLevel clamps a peer's trust to the two levels the consumer implements.
func trustLevel(n int) int {
	if n >= 2 {
		return 2
	}
	return 1
}

// DeletePeer drops a peer whose record expired or was revoked.
func (db *DB) DeletePeer(publicKey []byte) error {
	if len(publicKey) != 32 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := db.pool.Exec(ctx, `DELETE FROM jacorange_p2p_peers WHERE public_key = $1`, publicKey)
	return err
}
