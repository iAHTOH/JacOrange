package atomicfile

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestWriteReplacesAtomicallyAndSetsMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("new-content"), 0o600); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new-content" {
		t.Fatalf("contents = %q, want new-content", got)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", st.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Fatalf("leftover temp files: %v", entries)
	}
}

func TestWriteFailurePreservesExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(filepath.Join(dir, "missing", "state.json"), []byte("new"), 0o644); err == nil {
		t.Fatal("Write into missing directory succeeded")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "old" {
		t.Fatalf("existing file changed: %q", got)
	}
}

func TestWriteConcurrentReadersSeeWholeSnapshots(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	bodies := [][]byte{
		bytes.Repeat([]byte("a"), 4096),
		bytes.Repeat([]byte("b"), 4096),
		bytes.Repeat([]byte("c"), 4096),
	}
	if err := Write(path, bodies[0], 0o644); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				body := bodies[(i+j)%len(bodies)]
				if err := Write(path, body, 0o644); err != nil {
					t.Errorf("Write: %v", err)
					return
				}
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				got, err := os.ReadFile(path)
				if err != nil {
					t.Errorf("ReadFile: %v", err)
					return
				}
				if len(got) != 4096 || bytes.Count(got, got[:1]) != len(got) {
					t.Errorf("reader saw mixed snapshot (%d bytes)", len(got))
					return
				}
			}
		}()
	}
	wg.Wait()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "state.json" {
			t.Errorf("unexpected leftover %s", e.Name())
		}
	}
}

func TestWriteBadPathErrorMentionsOperation(t *testing.T) {
	err := Write(filepath.Join(t.TempDir(), "no-such-dir", "x"), []byte("x"), 0o644)
	if err == nil || !bytes.Contains([]byte(err.Error()), []byte("atomicfile:")) {
		t.Fatalf("error = %v, want wrapped atomicfile error", err)
	}
}
