package weights

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/paths"
)

func TestFingerprintTTBundleWithTTQCache(t *testing.T) {
	t.Setenv("EMX_HOME", t.TempDir())

	bundleDir := filepath.Join(paths.Data(), "ttx", "bundles", "nemochonk-demo")
	cacheDir := filepath.Join(paths.Data(), "ttx", "cache", "nemochonk-demo")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}

	km := `{
  "schema_version": "6",
  "name": "nemochonk-demo",
  "tt_metal_version": "regen-bare-metal-v3.1.0",
  "arch": "blackhole",
  "device_count": 4,
  "weights": {
    "repo_id": "mistralai/NemoChonk-Nano-95B-A7B-Preview",
    "revision": "001e8a39c5a0559a4da5683056bcc5547f0a2a18"
  }
}`
	_ = os.WriteFile(filepath.Join(bundleDir, "tt_kernel_manifest.json"), []byte(km), 0o644)
	_ = os.WriteFile(filepath.Join(cacheDir, "nemochonk-nano-tier1b.ttq"), []byte("fake-ttq-weights-payload"), 0o644)

	tr := New(filepath.Join(t.TempDir(), "weights.json"))
	rep := tr.Fingerprint(bundleDir, nil)
	if rep.Status != StatusReady || rep.ID == "" {
		t.Fatalf("expected ready fingerprint with ID, got %+v", rep)
	}
	if rep.Origin == nil || rep.Origin.Repo != "mistralai/NemoChonk-Nano-95B-A7B-Preview" || rep.Origin.Revision != "001e8a39c5a0559a4da5683056bcc5547f0a2a18" {
		t.Fatalf("unexpected origin: %+v", rep.Origin)
	}
	foundTTQ := false
	for _, f := range rep.Files {
		if f.Path == "cache/nemochonk-nano-tier1b.ttq" && f.Weight {
			foundTTQ = true
		}
	}
	if !foundTTQ {
		t.Fatalf("expected cached .ttq weight file in fingerprint, got %+v", rep.Files)
	}
}
