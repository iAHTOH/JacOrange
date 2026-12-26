package p2p

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jacorange/app"
)

func TestDecodeBundleEnforcesRecordLimit(t *testing.T) {
	var recs []Record
	for i := 1; i <= 4; i++ {
		recs = append(recs, Record{Btih: hashOf(byte(100 + i)), Title: "Title", Name: "Name"})
	}
	data, err := encodeBundle(recs)
	if err != nil {
		t.Fatalf("encodeBundle: %v", err)
	}
	if got, err := decodeBundleLimited(data, 4, maxBundleDecodedBytes); err != nil || len(got) != 4 {
		t.Fatalf("exact limit: got %d records, err=%v", len(got), err)
	}
	if _, err := decodeBundleLimited(data, 3, maxBundleDecodedBytes); err == nil || !strings.Contains(err.Error(), "more than 3 records") {
		t.Fatalf("err = %v, want record-count limit", err)
	}
}

func TestDecodeBundleEnforcesDecodedByteLimit(t *testing.T) {
	data, err := encodeBundle([]Record{{Btih: hashOf(201), Title: "Title", Name: "Name"}})
	if err != nil {
		t.Fatalf("encodeBundle: %v", err)
	}
	if _, err := decodeBundleLimited(data, maxBundleRecords, 16); err == nil || !strings.Contains(err.Error(), "decoded bundle exceeds") {
		t.Fatalf("err = %v, want decoded-size limit", err)
	}
	if got, err := decodeBundleLimited(data, maxBundleRecords, 1<<20); err != nil || len(got) != 1 {
		t.Fatalf("generous limit: got %d records, err=%v", len(got), err)
	}
}

func TestValidateBundleMetaLimits(t *testing.T) {
	if err := validateBundleMeta(maxBundleBytes+1, []int64{10}); err == nil {
		t.Fatal("oversized total bundle accepted")
	}
	if err := validateBundleMeta(10, nil); err == nil {
		t.Fatal("bundle with no files accepted")
	}
	if err := validateBundleMeta(10, []int64{5, 5}); err == nil {
		t.Fatal("multi-file bundle accepted")
	}
	if err := validateBundleMeta(maxBundleBytes, []int64{maxBundleBytes + 1}); err == nil {
		t.Fatal("oversized bundle file accepted")
	}
	if err := validateBundleMeta(10, []int64{10}); err != nil {
		t.Fatalf("valid bundle rejected: %v", err)
	}
}

func TestReadBundleFileRejectsOversizedSparseFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bundle.jsonl.zst")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxBundleBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := readBundleFile(path); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("err = %v, want size limit error", err)
	}
}

func TestFederationCursorWriteIsAtomic(t *testing.T) {
	store := newFakeStore()
	n := testNode(t, store, app.P2PSettings{Federation: app.P2PFederationSettings{Enable: true}})
	f := newFederation(n)
	f.saveCursor(federationCursor{LastSeq: 7})
	entries, err := os.ReadDir(n.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}
