package ttbundle

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// InitOpts configures InitBundle scaffolding for third-party bare-metal or ttnn authors.
type InitOpts struct {
	Name        string
	Kind        string // baremetal | ttnn-v6
	Arch        string // blackhole | wormhole_b0
	Devices     int
	Topology    string
	WeightsRepo string
	Binary      string
	Description string
	Force       bool
}

// InitBundle writes a ready-to-publish tt-bundle.yaml, a tt-cli-compatible
// tt_kernel_manifest.json (schema 6), and a starter run.sh into dir.
func InitBundle(dir string, opts InitOpts) (*Manifest, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = sanitizeSlug(filepath.Base(dir))
	}
	if name == "" {
		name = "my-tt-model"
	}
	kind := strings.ToLower(strings.TrimSpace(opts.Kind))
	if kind == "" {
		kind = "baremetal"
	}
	arch := strings.ToLower(strings.TrimSpace(opts.Arch))
	if arch == "" {
		arch = "blackhole"
	}
	devices := opts.Devices
	if devices <= 0 {
		devices = 4
	}
	topo := strings.TrimSpace(opts.Topology)
	if topo == "" {
		switch {
		case arch == "blackhole" && devices == 4:
			topo = "P300x2"
		case arch == "blackhole" && devices == 1:
			topo = "P150"
		case arch == "wormhole_b0" && devices == 8:
			topo = "T3000"
		}
	}
	bin := strings.TrimSpace(opts.Binary)
	if bin == "" && kind == "baremetal" {
		bin = "bin/" + sanitizeSlug(name) + "-serve"
	}
	desc := opts.Description
	if desc == "" {
		desc = fmt.Sprintf("%s (%s) bundle for %dx %s", name, kind, devices, arch)
	}

	m := &Manifest{
		Spec:        BundleSpecVersion,
		Name:        name,
		Description: desc,
		Kind:        kind,
		Arch:        arch,
		Devices:     devices,
		Topology:    topo,
		MinKMD:      "2.11.0",
		Weights:     WeightsSpec{RepoID: opts.WeightsRepo},
		Runtime:     RuntimeSpec{Binary: bin},
		Serve: ServeSpec{
			HealthPath: "/health",
		},
	}
	if kind == "baremetal" {
		m.Serve.Command = []string{"{bin}", "--host", "{host}", "--port", "{port}", "--model-id", "{name}", "--cache-dir", "{cache_dir}"}
	}

	yamlPath := filepath.Join(dir, "tt-bundle.yaml")
	if !opts.Force && fileExists(yamlPath) {
		return nil, fmt.Errorf("%s already exists (pass --force to overwrite)", yamlPath)
	}
	yb, err := yaml.Marshal(m)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(yamlPath, yb, 0o644); err != nil {
		return nil, err
	}

	// Emit a tt-model-manager schema v6 compatible manifest so the bundle works
	// seamlessly in both ttx/emx and stock tt-cli.
	ttMetalVer := "ttnn-v6"
	if kind == "baremetal" {
		ttMetalVer = "bare-metal-ttx-v1"
	}
	km := map[string]any{
		"schema_version":   "6",
		"name":             name,
		"tt_metal_version": ttMetalVer,
		"arch":             arch,
		"device_count":     devices,
		"producer": map[string]any{
			"tt_kernel_version": "0.2.0",
			"created_at":        time.Now().UTC().Format(time.RFC3339),
			"hostname":          "",
		},
		"weights": map[string]any{
			"repo_id":   opts.WeightsRepo,
			"repo_type": "model",
		},
		"mesh": map[string]any{
			"devices":  devices,
			"topology": topo,
		},
		"deps": map[string]any{
			"kind": "vllm",
		},
	}
	if kind == "baremetal" {
		km["tt_baremetal"] = map[string]any{
			"min_kmd": "2.11.0",
			"runtime": m.Runtime,
			"serve":   m.Serve,
		}
	}
	kb, err := json.MarshalIndent(km, "", "  ")
	if err != nil {
		return nil, err
	}
	kb = append(kb, '\n')
	if err := os.WriteFile(filepath.Join(dir, "tt_kernel_manifest.json"), kb, 0o644); err != nil {
		return nil, err
	}

	runSh := fmt.Sprintf(`#!/usr/bin/env bash
# Starter run.sh for %s — works standalone, via emx/ttx, and via tt-model serve.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HOST="${HOST:-127.0.0.1}"
PORT="${PORT:-8000}"
NAME="%s"
EXTRA=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --host) HOST="$2"; shift 2 ;;
    --port) PORT="$2"; shift 2 ;;
    --served-model-name|--model-id|--model) NAME="$2"; shift 2 ;;
    *) EXTRA+=("$1"); shift ;;
  esac
done
if command -v ttx >/dev/null 2>&1; then
  exec ttx exec-bundle "${HERE}" --host "${HOST}" --port "${PORT}" --name "${NAME}" -- "${EXTRA[@]}"
fi
echo "Install ttx (or edit run.sh) to launch %s" >&2
exit 1
`, name, name, name)
	if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte(runSh), 0o755); err != nil {
		return nil, err
	}
	return LoadDir(dir)
}
