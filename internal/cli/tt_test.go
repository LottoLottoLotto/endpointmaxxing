package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/app"
)

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out, errBuf bytes.Buffer
	e := &env{ctx: t.Context(), stdout: &out, stderr: &errBuf, owner: "cli"}
	var rest []string
	for _, a := range args {
		if a == "--json" {
			e.json = true
			continue
		}
		rest = append(rest, a)
	}
	err := execute(e, rest)
	e.close()
	return out.String(), err
}

func TestTTInitValidatePullAndAutoDevices(t *testing.T) {
	t.Setenv("EMX_HOME", t.TempDir())
	bundleDir := filepath.Join(t.TempDir(), "my-bm")

	if _, err := runCLI(t, "tt", "init", bundleDir, "--name", "my-bm", "--kind", "baremetal", "--devices", "4", "--weights", "org/model", "--bin", "bin/my-serve"); err != nil {
		t.Fatalf("tt init failed: %v", err)
	}
	binPath := filepath.Join(bundleDir, "bin", "my-serve")
	_ = os.MkdirAll(filepath.Dir(binPath), 0o755)
	_ = os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755)

	valOut, err := runCLI(t, "--json", "tt", "validate", bundleDir)
	if err != nil {
		t.Fatalf("tt validate failed: %v", err)
	}
	var valRes map[string]any
	if err := json.Unmarshal([]byte(valOut), &valRes); err != nil || valRes["valid"] != true {
		t.Fatalf("unexpected validate json: %s (%v)", valOut, err)
	}

	pullOut, err := runCLI(t, "--json", "tt", "pull", bundleDir, "--name", "my-bm")
	if err != nil {
		t.Fatalf("tt pull failed: %v", err)
	}
	if !strings.Contains(pullOut, `"registered": true`) || !strings.Contains(pullOut, `"engine": "tt-bundle"`) {
		t.Fatalf("unexpected pull output: %s", pullOut)
	}

	// Verify emx model registry stored Devices=4 and Engine=tt-bundle automatically.
	a, err := app.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	m, ok := a.RegisteredModel("my-bm")
	if !ok {
		t.Fatal("my-bm not registered in emx")
	}
	if m.Devices != 4 || m.Engine != "tt-bundle" || m.Format != "tt-bundle" {
		t.Fatalf("unexpected registered model: %+v", m)
	}

	// Verify tt list --json includes the installed bundle and catalog entries.
	listOut, err := runCLI(t, "--json", "tt", "list", "--all")
	if err != nil {
		t.Fatalf("tt list failed: %v", err)
	}
	if !strings.Contains(listOut, "nemochonk-nano-95b") || !strings.Contains(listOut, "my-bm") {
		t.Fatalf("unexpected tt list output: %s", listOut)
	}
}
