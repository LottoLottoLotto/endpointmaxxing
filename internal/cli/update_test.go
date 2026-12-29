package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestUpdateEMXFromRelease(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix atomic replace test")
	}
	assetName, err := emxAssetName("v0.3.7", "linux", "amd64")
	if err != nil || assetName != "emx_0.3.7_linux_amd64.tar.gz" {
		t.Fatalf("emxAssetName = %q, %v", assetName, err)
	}

	newBin := []byte("#!/bin/sh\necho new-emx-v0.3.7\n")
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "emx", Mode: 0o755, Size: int64(len(newBin)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(newBin)
	_ = tw.Close()
	_ = gz.Close()
	archive := buf.Bytes()

	sum := sha256.Sum256(archive)
	checksums := fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), assetName)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/checksums.txt":
			w.Write([]byte(checksums))
		case "/" + assetName:
			w.Write(archive)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	target := filepath.Join(t.TempDir(), "emx")
	if err := os.WriteFile(target, []byte("old-emx"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := updateEMXFromRelease(context.Background(), srv.Client(), srv.URL+"/"+assetName, srv.URL+"/checksums.txt", assetName, target); err != nil {
		t.Fatalf("updateEMXFromRelease: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, newBin) {
		t.Fatalf("binary content = %q, want %q", got, newBin)
	}
	if err := verifyReleaseSHA256([]byte("0000000000000000000000000000000000000000000000000000000000000000  "+assetName+"\n"), assetName, archive); err == nil {
		t.Fatalf("expected checksum mismatch error")
	}
}
