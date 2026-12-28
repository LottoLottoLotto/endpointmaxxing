package bench

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/app"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/config"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/runtime"
)

func setupFakeTTSysfs(t *testing.T, cardTypes []string) {
	t.Helper()
	dir := t.TempDir()
	old := ttSysClassRoot
	ttSysClassRoot = dir
	t.Cleanup(func() { ttSysClassRoot = old })
	for i, typ := range cardTypes {
		cdir := filepath.Join(dir, fmt.Sprintf("tenstorrent!%d", i))
		if err := os.MkdirAll(cdir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cdir, "tt_card_type"), []byte(typ+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDetectHardwareTenstorrentMultiASIC(t *testing.T) {
	t.Run("QuietBox 2 4x p300c collapses to 2x Tenstorrent P300 (64GB each)", func(t *testing.T) {
		setupFakeTTSysfs(t, []string{"p300c", "p300c", "p300c", "p300c"})
		hw, problems := DetectHardware(&runtime.Instance{Accelerator: "tenstorrent", Devices: []int{0, 1, 2, 3}})
		if len(problems) != 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
		if hw["gpuName"] != "Tenstorrent P300" || hw["gpuCount"] != 2 || hw["vramGb"] != float64(64) {
			t.Fatalf("unexpected QB2 hardware: %+v", hw)
		}
	})

	t.Run("Single P150a", func(t *testing.T) {
		setupFakeTTSysfs(t, []string{"p150a"})
		hw, problems := DetectHardware(&runtime.Instance{Accelerator: "tenstorrent", Devices: []int{0}})
		if len(problems) != 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
		if hw["gpuName"] != "Tenstorrent P150" || hw["gpuCount"] != 1 || hw["vramGb"] != float64(32) {
			t.Fatalf("unexpected P150 hardware: %+v", hw)
		}
	})

	t.Run("T3000 8x n300 collapses to 4x Tenstorrent N300 (24GB each)", func(t *testing.T) {
		setupFakeTTSysfs(t, []string{"n300", "n300", "n300", "n300", "n300", "n300", "n300", "n300"})
		hw, problems := DetectHardware(&runtime.Instance{Accelerator: "tenstorrent", Devices: []int{0, 1, 2, 3, 4, 5, 6, 7}})
		if len(problems) != 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
		if hw["gpuName"] != "Tenstorrent N300" || hw["gpuCount"] != 4 || hw["vramGb"] != float64(24) {
			t.Fatalf("unexpected T3000 hardware: %+v", hw)
		}
	})
}

func TestResolveTTBundleProvenanceZeroProblems(t *testing.T) {
	t.Setenv("EMX_HOME", t.TempDir())
	setupFakeTTSysfs(t, []string{"p300c", "p300c", "p300c", "p300c"})

	bundleDir := filepath.Join(t.TempDir(), "nemochonk-nano-95b")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	km := `{
  "schema_version": "6",
  "name": "nemochonk-nano-95b",
  "tt_metal_version": "regen-bare-metal-v3.1.0",
  "arch": "blackhole",
  "device_count": 4,
  "weights": {
    "repo_id": "mistralai/NemoChonk-Nano-95B-A7B-Preview",
    "revision": "001e8a39c5a0559a4da5683056bcc5547f0a2a18"
  },
  "resources": {
    "max_model_len": 1048576,
    "max_num_seqs": 8
  }
}`
	prov := `{
  "engine_commit": "13670b43a59d1d5b672bd894b5045c12e04c030a",
  "engine_version": "v3.1.0-nemochonk-nano-95b",
  "github_release": "https://github.com/LottoLottoLotto/qb2-baremetal/releases/tag/v3.1.0-nemochonk-nano-95b"
}`
	_ = os.WriteFile(filepath.Join(bundleDir, "tt_kernel_manifest.json"), []byte(km), 0o644)
	_ = os.WriteFile(filepath.Join(bundleDir, "PROVENANCE.json"), []byte(prov), 0o644)

	a, err := app.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	m := config.Model{Name: "nemochonk-nano-95b", Source: bundleDir, Format: "tt-bundle", Quant: "baremetal", Engine: "tt-bundle", Devices: 4}
	in := &runtime.Instance{ID: "nemochonk-nano-95b.tt-bundle", Name: "nemochonk-nano-95b", Engine: "tt-bundle", Accelerator: "tenstorrent", Devices: []int{0, 1, 2, 3}}
	meta := Resolve(a, m, in)
	if len(meta.Problems) != 0 {
		t.Fatalf("expected 0 problems, got %v", meta.Problems)
	}
	if meta.HFID != "mistralai/NemoChonk-Nano-95B-A7B-Preview" || meta.Revision != "001e8a39c5a0559a4da5683056bcc5547f0a2a18" {
		t.Fatalf("unexpected HF metadata: %+v", meta)
	}
	if meta.Backend != "baremetal" || meta.EngineName != "tt-lab" || meta.EngineRepository != "https://github.com/LottoLottoLotto/qb2-baremetal" || meta.EngineCommit != "13670b43a59d1d5b672bd894b5045c12e04c030a" || meta.ContextLength != 1048576 {
		t.Fatalf("unexpected provenance: %+v", meta)
	}
	if meta.Hardware["gpuName"] != "Tenstorrent P300" || meta.Hardware["gpuCount"] != 2 || meta.Hardware["vramGb"] != float64(64) {
		t.Fatalf("unexpected hardware: %+v", meta.Hardware)
	}
}
