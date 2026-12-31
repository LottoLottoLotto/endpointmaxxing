package model

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInspectWithCustomDirAndNestedConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tt-bundle.yaml"), []byte("spec: ttx.bundle/v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "hf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hf", "config.json"), []byte(`{"architectures":["Gemma4ForConditionalGeneration"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "weights.bin"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}

	rules := []FormatRule{{
		Format: "tt-bundle",
		Files:  []string{"tt-bundle.yaml", "tt_kernel_manifest.json"},
		Config: []string{"config.json", "hf/config.json"},
	}}
	info, err := InspectWith(dir, InspectOptions{Rules: rules})
	if err != nil {
		t.Fatalf("InspectWith: %v", err)
	}
	if info.Format != "tt-bundle" {
		t.Fatalf("format = %q, want tt-bundle", info.Format)
	}
	if info.Arch != "Gemma4ForConditionalGeneration" {
		t.Fatalf("arch = %q, want Gemma4ForConditionalGeneration", info.Arch)
	}
	if info.Bytes < 4096 {
		t.Fatalf("bytes = %d, want >= 4096", info.Bytes)
	}
}

func TestInspectWithCustomRuleBeatsGenericConfigJSON(t *testing.T) {
	dir := t.TempDir()
	// Bundles like tt-model/v6 have both tt_kernel_manifest.json and config.json at root.
	_ = os.WriteFile(filepath.Join(dir, "tt_kernel_manifest.json"), []byte(`{"format":"tt-model/v6"}`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"architectures":["Qwen3ForCausalLM"]}`), 0o644)

	rules := []FormatRule{{
		Format: "tt-bundle",
		Files:  []string{"tt-bundle.yaml", "tt_kernel_manifest.json"},
		Config: []string{"config.json"},
	}}
	info, err := InspectWith(dir, InspectOptions{Rules: rules})
	if err != nil {
		t.Fatalf("InspectWith: %v", err)
	}
	if info.Format != "tt-bundle" || info.Arch != "Qwen3ForCausalLM" {
		t.Fatalf("got format=%q arch=%q, want tt-bundle / Qwen3ForCausalLM", info.Format, info.Arch)
	}
}

func TestInspectWithCustomExtensionAndFallback(t *testing.T) {
	dir := t.TempDir()
	blob := filepath.Join(dir, "model.Q4Q")
	_ = os.WriteFile(blob, make([]byte, 128), 0o644)

	info, err := InspectWith(blob, InspectOptions{
		Rules: []FormatRule{{Format: "q4q", Extensions: []string{".q4q"}}},
	})
	if err != nil {
		t.Fatalf("extension inspect: %v", err)
	}
	if info.Format != "q4q" || info.Bytes != 128 {
		t.Fatalf("got %+v", info)
	}

	// Unrecognized directory succeeds when FallbackFormat is set (pinned custom engine).
	opaqueDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(opaqueDir, "custom.bin"), make([]byte, 64), 0o644)
	if _, err := InspectWith(opaqueDir, InspectOptions{}); err == nil {
		t.Fatal("expected error without FallbackFormat")
	}
	info, err = InspectWith(opaqueDir, InspectOptions{FallbackFormat: "custom"})
	if err != nil {
		t.Fatalf("fallback dir inspect: %v", err)
	}
	if info.Format != "custom" || info.Bytes != 64 {
		t.Fatalf("got %+v", info)
	}
}
