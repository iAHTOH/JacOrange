package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func tarGzBytes(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBackupArchiveRejectsTooManyEntries(t *testing.T) {
	archive := tarGzBytes(t, map[string][]byte{
		"cookie/a.json": []byte("a"),
		"cookie/b.json": []byte("b"),
		"cookie/c.json": []byte("c"),
	})
	if _, _, err := readBackupArchiveLimits(bytes.NewReader(archive), 2, 1024); err == nil || !strings.Contains(err.Error(), "more than 2 entries") {
		t.Fatalf("err = %v, want entry-count limit error", err)
	}
}

func TestBackupArchiveRejectsTooMuchUnpackedData(t *testing.T) {
	archive := tarGzBytes(t, map[string][]byte{
		"cookie/a.json": []byte("12345"),
		"cookie/b.json": []byte("67890"),
	})
	if _, _, err := readBackupArchiveLimits(bytes.NewReader(archive), 10, 8); err == nil || !strings.Contains(err.Error(), "unpacked archive exceeds") {
		t.Fatalf("err = %v, want unpacked-size limit error", err)
	}
}

func TestBackupArchiveRejectsDeclaredOversizedMember(t *testing.T) {
	var body bytes.Buffer
	gz := gzip.NewWriter(&body)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Name: "temp/cf_auto.json",
		Mode: 0o644,
		Size: backupMaxUpload + 1,
	}); err != nil {
		t.Fatal(err)
	}
	// Header alone is enough: validation must reject the declared size before
	// trying to read the body. Ignore close errors from the deliberately
	// incomplete archive.
	_ = tw.Close()
	_ = gz.Close()
	_, _, err := readBackupArchive(bytes.NewReader(body.Bytes()))
	if err == nil || !strings.Contains(err.Error(), "member limit") {
		t.Fatalf("err = %v, want member-size limit error", err)
	}
}

func TestBackupRestoreRejectsOversizedRequestBody(t *testing.T) {
	s, _ := backupServer(t)
	req := httptest.NewRequest(http.MethodPost, "/admin/backup/restore",
		bytes.NewReader(make([]byte, backupMaxUpload+1)))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Content-Type", "application/octet-stream")
	rec := httptest.NewRecorder()
	s.handleAdminBackupRestore(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "limit") && !strings.Contains(rec.Body.String(), "too large") {
		t.Fatalf("unexpected error body: %s", rec.Body.String())
	}
}
