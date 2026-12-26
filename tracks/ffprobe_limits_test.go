package tracks

import (
	"archive/tar"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ulikunitz/xz"
)

func TestReadFFprobeLimitedRejectsOverflow(t *testing.T) {
	if _, err := readFFprobeLimited(strings.NewReader("12345"), 4, "test"); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("err = %v, want limit error", err)
	}
	got, err := readFFprobeLimited(strings.NewReader("1234"), 4, "test")
	if err != nil || string(got) != "1234" {
		t.Fatalf("exact limit read = %q, %v", got, err)
	}
}

func TestFetchURLRejectsOversizedResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("123456789"))
	}))
	defer srv.Close()
	if _, err := fetchURLWithLimit(context.Background(), srv.URL, 8); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("err = %v, want limit error", err)
	}
	got, err := fetchURLWithLimit(context.Background(), srv.URL, 9)
	if err != nil || string(got) != "123456789" {
		t.Fatalf("exact limit fetch = %q, %v", got, err)
	}
}

func TestWriteStreamToIsAtomicAndLimited(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "ffprobe")
	if err := os.WriteFile(dest, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeStreamToLimit(dest, strings.NewReader("123456789"), 8); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("err = %v, want limit error", err)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "old" {
		t.Fatalf("oversized extraction changed destination: %q, %v", got, err)
	}
	if err := writeStreamToLimit(dest, strings.NewReader("new-binary"), 64); err != nil {
		t.Fatalf("writeStreamTo: %v", err)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "new-binary" {
		t.Fatalf("destination = %q, %v", got, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "ffprobe" {
		t.Fatalf("leftover temp files: %v", entries)
	}
}

func TestExtractFromTarXZRejectsOversizedEntry(t *testing.T) {
	var archive bytes.Buffer
	xw, err := xz.NewWriter(&archive)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(xw)
	if err := tw.WriteHeader(&tar.Header{
		Name:     "ffmpeg/ffprobe",
		Mode:     0o755,
		Typeflag: tar.TypeReg,
		Size:     maxFFprobeBinaryBytes + 1,
	}); err != nil {
		t.Fatal(err)
	}
	// The header alone is enough: the declared size must be rejected before
	// reading the body. Ignore the deliberate incomplete-archive errors.
	_ = tw.Close()
	_ = xw.Close()

	dest := filepath.Join(t.TempDir(), "ffprobe")
	err = extractFromTarXZ(archive.Bytes(), "ffprobe", dest)
	if err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("err = %v, want declared-size limit error", err)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("destination created despite oversized archive: %v", statErr)
	}
}
