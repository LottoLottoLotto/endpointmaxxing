package model

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestInspectAnyAcceptsCustomDirAndFile(t *testing.T) {
	dir := t.TempDir()
	// Directory with Mistral-style params.json + weights (no HF config.json)
	if err := os.WriteFile(filepath.Join(dir, "params.json"), []byte(`{"dim":3072}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "consolidated-00.safetensors"), make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	// Strict Inspect still rejects it
	if _, err := Inspect(dir); err == nil {
		t.Fatal("expected strict Inspect to reject directory without config.json or .gguf")
	}
	// InspectAny accepts it as format "any" with total byte size for placement
	info, err := InspectAny(dir)
	if err != nil {
		t.Fatalf("InspectAny(dir) failed: %v", err)
	}
	if info.Format != "any" {
		t.Fatalf("Format = %q, want any", info.Format)
	}
	if info.Bytes < 1024 {
		t.Fatalf("Bytes = %d, want >= 1024", info.Bytes)
	}
	// Lone arbitrary file
	f := filepath.Join(dir, "custom.bin")
	if err := os.WriteFile(f, make([]byte, 256), 0o644); err != nil {
		t.Fatal(err)
	}
	finfo, err := InspectAny(f)
	if err != nil {
		t.Fatalf("InspectAny(file) failed: %v", err)
	}
	if finfo.Format != "any" || finfo.Bytes != 256 {
		t.Fatalf("InspectAny(file) = %+v", finfo)
	}
	// Missing path still fails with os.ErrNotExist
	if _, err := InspectAny(filepath.Join(dir, "does-not-exist")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist, got %v", err)
	}
}
