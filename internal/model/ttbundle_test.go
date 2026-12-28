package model

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectTTBundleYAMLAndKernelManifest(t *testing.T) {
	t.Run("baremetal yaml", func(t *testing.T) {
		dir := t.TempDir()
		y := `spec: ttx.bundle/v1
name: nemochonk-nano-95b
kind: baremetal
arch: blackhole
devices: 4
topology: p300x2
runtime:
  binary: bin/tt-lab
default_profile: performance
profiles:
  performance:
    bytes: 60960858112
`
		if err := os.WriteFile(filepath.Join(dir, "tt-bundle.yaml"), []byte(y), 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := Inspect(dir)
		if err != nil {
			t.Fatal(err)
		}
		if info.Format != "tt-bundle" || info.Arch != "blackhole-p300x2" || info.Quant != "baremetal" || info.Bytes != 60960858112 {
			t.Fatalf("unexpected info: %+v", info)
		}
		sum, err := InspectTTBundle(dir)
		if err != nil {
			t.Fatal(err)
		}
		if sum.Devices != 4 || sum.Kind != "baremetal" {
			t.Fatalf("unexpected summary: %+v", sum)
		}
	})

	t.Run("tt_kernel_manifest v6 ttnn", func(t *testing.T) {
		dir := t.TempDir()
		j := `{
  "schema_version": "6",
  "name": "qwen4-35b-a3b-p150",
  "tt_metal_version": "0.60.0",
  "arch": "blackhole",
  "device_count": 1,
  "mesh": {"devices": 1, "topology": "P150"},
  "weights": {"repo_id": "Qwen/Qwen4-35B-A3B"},
  "deps": {"kind": "vllm"}
}`
		if err := os.WriteFile(filepath.Join(dir, "tt_kernel_manifest.json"), []byte(j), 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := Inspect(dir)
		if err != nil {
			t.Fatal(err)
		}
		if info.Format != "tt-bundle" || info.Quant != "ttnn-v6" || info.Arch != "blackhole-p150" {
			t.Fatalf("unexpected info: %+v", info)
		}
	})

	t.Run("rejects path traversal and escaping symlink", func(t *testing.T) {
		dir := t.TempDir()
		y := "spec: ttx.bundle/v1\nname: bad\nkind: baremetal\nruntime:\n  binary: ../escape\n"
		_ = os.WriteFile(filepath.Join(dir, "tt-bundle.yaml"), []byte(y), 0o644)
		if _, err := Inspect(dir); err == nil || !strings.Contains(err.Error(), "escapes") {
			t.Fatalf("expected traversal error, got %v", err)
		}

		dir2 := t.TempDir()
		outside := filepath.Join(t.TempDir(), "evil.sh")
		_ = os.WriteFile(outside, []byte("#!/bin/sh\n"), 0o755)
		_ = os.WriteFile(filepath.Join(dir2, "tt-bundle.yaml"), []byte("spec: ttx.bundle/v1\nname: bad2\nkind: baremetal\n"), 0o644)
		if err := os.Symlink(outside, filepath.Join(dir2, "run.sh")); err != nil {
			t.Fatal(err)
		}
		if _, err := Inspect(dir2); err == nil || !strings.Contains(err.Error(), "outside bundle directory") {
			t.Fatalf("expected symlink escape error, got %v", err)
		}
	})
}
