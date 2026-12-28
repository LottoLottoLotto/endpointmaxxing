package ttbundle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/tenstorrent"
)

func TestCatalogCompatibilityQB2VsP150(t *testing.T) {
	qb2 := tenstorrent.HostReport{
		Arch:            "blackhole",
		Topology:        "qb2-p300x2",
		ChipCount:       4,
		KMDVersion:      "2.13.0",
		HostRAMTotalGiB: 249.3,
		DataFreeGiB:     900,
	}
	p150 := tenstorrent.HostReport{
		Arch:            "blackhole",
		Topology:        "p150",
		ChipCount:       1,
		KMDVersion:      "2.13.0",
		HostRAMTotalGiB: 64,
		DataFreeGiB:     500,
	}
	for _, c := range Catalog() {
		okQB2, reasonsQB2 := c.ManifestView().Compatible(qb2)
		if !okQB2 {
			t.Errorf("catalog entry %s should fit QB2, got reasons: %v", c.ID, reasonsQB2)
		}
		okP150, _ := c.ManifestView().Compatible(p150)
		if c.ID == "qwen4-35b-a3b-p150" && !okP150 {
			t.Errorf("qwen4-35b-a3b-p150 should fit P150")
		}
		if c.ID == "nemochonk-nano-95b" && okP150 {
			t.Errorf("4-chip nemochonk-nano-95b should not fit 1-chip P150")
		}
	}
}

func TestInitAndValidateBundle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rapidtt-demo")
	m, err := InitBundle(dir, InitOpts{
		Name:        "rapidtt-demo",
		Kind:        "baremetal",
		Arch:        "blackhole",
		Devices:     4,
		WeightsRepo: "mistralai/Mistral-Small-24B",
		Binary:      "bin/rapidtt-serve",
	})
	if err != nil {
		t.Fatal(err)
	}
	if m.Devices != 4 || m.Kind != "baremetal" || m.Topology != "P300x2" {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	// Create dummy executable to satisfy full validation without warnings.
	binPath := filepath.Join(dir, "bin", "rapidtt-serve")
	_ = os.MkdirAll(filepath.Dir(binPath), 0o755)
	_ = os.WriteFile(binPath, []byte("#!/bin/sh\necho ok\n"), 0o755)

	vm, warns, err := Validate(dir)
	if err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	if len(warns) != 0 || vm.Name != "rapidtt-demo" {
		t.Fatalf("unexpected validation result: warns=%v manifest=%+v", warns, vm)
	}
	plan, _, err := PlanExec(ExecOpts{
		Dir:      dir,
		Host:     "127.0.0.1",
		Port:     "9012",
		Name:     "rapidtt-demo",
		CacheDir: "/tmp/cache-demo",
	})
	if err != nil {
		t.Fatalf("PlanExec failed: %v", err)
	}
	if plan.Binary != binPath || !strings.Contains(strings.Join(plan.Argv, " "), "--port 9012") {
		t.Fatalf("unexpected exec plan: %+v", plan)
	}
}

func TestPullFromMockHuggingFaceAndVerifySHA256(t *testing.T) {
	t.Setenv("EMX_HOME", t.TempDir())

	runContent := []byte("#!/usr/bin/env bash\necho serving \"$@\"\n")
	binContent := []byte("#!/bin/sh\necho baremetal-bin\n")
	binHashBytes := sha256.Sum256(binContent)
	binHash := hex.EncodeToString(binHashBytes[:])

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/community/toy-bm/tree/main":
			_ = json.NewEncoder(w).Encode([]hfTreeEntry{
				{Type: "file", Path: "tt-bundle.yaml", Size: 200},
				{Type: "file", Path: "run.sh", Size: int64(len(runContent))},
				{Type: "file", Path: "model-00001.safetensors", Size: MaxBundleFileBytes + 1024},
			})
		case "/community/toy-bm/resolve/main/tt-bundle.yaml":
			fmt.Fprintf(w, `spec: ttx.bundle/v1
name: toy-bm
kind: baremetal
arch: blackhole
devices: 4
runtime:
  binary: bin/toy-serve
  url: %s/bin/toy-serve
  sha256: %s
serve:
  command: ["{bin}", "--host", "{host}", "--port", "{port}"]
`, srv.URL, binHash)
		case "/community/toy-bm/resolve/main/run.sh":
			_, _ = w.Write(runContent)
		case "/bin/toy-serve":
			_, _ = w.Write(binContent)
		case "/api/models/community/bad-hash/tree/main":
			_ = json.NewEncoder(w).Encode([]hfTreeEntry{
				{Type: "file", Path: "tt-bundle.yaml", Size: 200},
			})
		case "/community/bad-hash/resolve/main/tt-bundle.yaml":
			fmt.Fprintf(w, `spec: ttx.bundle/v1
name: bad-hash
kind: baremetal
runtime:
  binary: bin/toy-serve
  url: %s/bin/toy-serve
  sha256: 0000000000000000000000000000000000000000000000000000000000000000
`, srv.URL)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	oldHF := HFBaseURL
	HFBaseURL = srv.URL
	t.Cleanup(func() { HFBaseURL = oldHF })

	res, err := Pull(context.Background(), PullOpts{Ref: "community/toy-bm"})
	if err != nil {
		t.Fatalf("Pull failed: %v", err)
	}
	if res.Name != "toy-bm" || res.BuiltBinary == "" {
		t.Fatalf("unexpected pull result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(res.Dir, "model-00001.safetensors")); !os.IsNotExist(err) {
		t.Fatalf("giant safetensors blob should have been skipped")
	}

	// Bad sha256 must fail loudly and leave no corrupted binary behind.
	if _, err := Pull(context.Background(), PullOpts{Ref: "community/bad-hash"}); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got %v", err)
	}
}

func TestParseRealV51ContainerManifestObjectImage(t *testing.T) {
	dir := t.TempDir()
	km := `{
  "schema_version": "5.1",
  "name": "qwen4-35b-a3b-tt-p150",
  "tt_metal_version": "0.0.0.dev0",
  "arch": "blackhole",
  "device_count": 1,
  "weights": {"repo_id": "Lottolabs/Qwen4-35B-A3B-TT-Mixed-BFP4-BFP8-P150"},
  "mesh": null,
  "resources": null,
  "env": {},
  "container": {
    "image": {
      "registry": "hf",
      "repository": "qwen4-35b-a3b-tt-p150",
      "tag": "tt-model/qwen4-35b-a3b-tt-p150:a82f577908d4"
    },
    "serve": {
      "mesh_device": "P150",
      "env": {"VLLM_TARGET_DEVICE": "tt"}
    }
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "tt_kernel_manifest.json"), []byte(km), 0o644); err != nil {
		t.Fatal(err)
	}
	m, _, err := Validate(dir)
	if err != nil {
		t.Fatalf("Validate v5.1 container manifest failed: %v", err)
	}
	if m.Kind != "container" || m.Topology != "P150" || m.Runtime.Image != "tt-model/qwen4-35b-a3b-tt-p150:a82f577908d4" || m.Env["VLLM_TARGET_DEVICE"] != "tt" {
		t.Fatalf("unexpected v5.1 parsed manifest: %+v", m)
	}
}
