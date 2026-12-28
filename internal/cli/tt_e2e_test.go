package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/app"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/config"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/gateway"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/lock"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/paths"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/runtime"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/tenstorrent"
)

// TestTTBundleEndToEndGatewayPrepareAndServe exercises the full lifecycle:
// 1. Lock-free `ttx prepare` runs while chip 0's lock is held by another job and produces a .ttq weight file.
// 2. Cold `GET /v1/models` on the emx gateway reports max_model_len, vision, concurrency (8), origin, and ready .ttq weight ID.
// 3. `POST /v1/chat/completions` through the emx gateway auto-starts the tt-bundle server, checks /health, and returns the completion.
// 4. `emx stop` cleanly terminates the server.
func TestTTBundleEndToEndGatewayPrepareAndServe(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required for mock OpenAI server")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash required for tt-bundle engine")
	}

	home := t.TempDir()
	t.Setenv("EMX_HOME", home)

	// Build a real mock bare-metal tt-bundle with a lock-free prepare script and a Python OpenAI HTTP server.
	srcBundle := filepath.Join(t.TempDir(), "mock-bm-bundle")
	if err := os.MkdirAll(filepath.Join(srcBundle, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	mockServer := `#!/usr/bin/env python3
import sys, json, http.server, socketserver

host, port, name = "127.0.0.1", 8000, "mock-bm"
args = sys.argv[1:]
i = 0
while i < len(args):
    if args[i] == "--host": host = args[i+1]; i += 2
    elif args[i] == "--port": port = int(args[i+1]); i += 2
    elif args[i] in ("--model-id", "--served-model-name"): name = args[i+1]; i += 2
    else: i += 1

class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        if self.path == "/health":
            self.send_response(200); self.end_headers(); self.wfile.write(b"ok")
        elif self.path == "/v1/models":
            body = json.dumps({"object": "list", "data": [{"id": name, "max_model_len": 131072}]}).encode()
            self.send_response(200); self.send_header("Content-Type", "application/json"); self.end_headers(); self.wfile.write(body)
        else:
            self.send_response(404); self.end_headers()
    def do_POST(self):
        n = int(self.headers.get("Content-Length", "0"))
        _ = self.rfile.read(n)
        body = json.dumps({
            "id": "chatcmpl-ttx-e2e",
            "object": "chat.completion",
            "model": name,
            "choices": [{"index": 0, "message": {"role": "assistant", "content": "hello from mock baremetal"}, "finish_reason": "stop"}],
            "usage": {"prompt_tokens": 5, "completion_tokens": 4, "total_tokens": 9}
        }).encode()
        self.send_response(200); self.send_header("Content-Type", "application/json"); self.end_headers(); self.wfile.write(body)

socketserver.TCPServer.allow_reuse_address = True
with socketserver.TCPServer((host, port), Handler) as httpd:
    httpd.serve_forever()
`
	if err := os.WriteFile(filepath.Join(srcBundle, "bin", "mock-serve"), []byte(mockServer), 0o755); err != nil {
		t.Fatal(err)
	}
	prepScript := `#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$1"
printf 'packed-bfp4-ttq-data' > "$1/mock-weights.ttq"
`
	if err := os.WriteFile(filepath.Join(srcBundle, "bin", "mock-pack"), []byte(prepScript), 0o755); err != nil {
		t.Fatal(err)
	}
	bundleYAML := `spec: ttx.bundle/v1
name: mock-bm
description: End-to-end mock baremetal bundle
kind: baremetal
arch: blackhole
devices: 1
topology: p150
max_model_len: 131072
max_num_seqs: 8
vision: true
weights:
  repo_id: mistralai/NemoChonk-Nano-95B-A7B-Preview
  revision: 001e8a39c5a0559a4da5683056bcc5547f0a2a18
runtime:
  binary: bin/mock-serve
prepare:
  marker: .ttx-prepared
  command: ["bash", "./bin/mock-pack", "{cache_dir}"]
serve:
  command: ["{bin}", "--host", "{host}", "--port", "{port}", "--model-id", "{name}"]
  health_path: /health
`
	if err := os.WriteFile(filepath.Join(srcBundle, "tt-bundle.yaml"), []byte(bundleYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	// Provide a standalone run.sh too so launch.sh works even without an external ttx binary on PATH.
	runSh := `#!/usr/bin/env bash
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
exec "${HERE}/bin/mock-serve" "$@"
`
	if err := os.WriteFile(filepath.Join(srcBundle, "run.sh"), []byte(runSh), 0o755); err != nil {
		t.Fatal(err)
	}

	// Pull & register via CLI.
	if _, err := runCLI(t, "--json", "tt", "pull", srcBundle, "--name", "mock-bm"); err != nil {
		t.Fatalf("tt pull failed: %v", err)
	}

	// Step 1: Hold a chip lock on chip 0, then verify `tt prepare` still runs completely lock-free!
	lockPattern := filepath.Join(t.TempDir(), "chip-{n}.lock")
	oldTT := runtime.TT
	runtime.TT = tenstorrent.Config{Lock: lockPattern}
	t.Cleanup(func() { runtime.TT = oldTT })

	lockFile, err := os.OpenFile(strings.ReplaceAll(lockPattern, "{n}", "0"), os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Try(lockFile); err != nil {
		t.Fatal(err)
	}
	prepOut, err := runCLI(t, "--json", "tt", "prepare", "mock-bm")
	if err != nil {
		lockFile.Close()
		t.Fatalf("tt prepare failed while chip lock held: %v", err)
	}
	if !strings.Contains(prepOut, `"prepared": true`) {
		lockFile.Close()
		t.Fatalf("expected prepared=true, got: %s", prepOut)
	}
	lockFile.Close()

	// Verify the .ttq weight file landed in ttx's cache dir.
	ttqPath := filepath.Join(paths.Data(), "ttx", "cache", "mock-bm", "mock-weights.ttq")
	if _, err := os.Stat(ttqPath); err != nil {
		t.Fatalf("expected prepared .ttq weight file at %s: %v", ttqPath, err)
	}

	// Step 2: Start an in-process emx gateway and check cold `/v1/models` metadata!
	a, err := app.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.SetOverlay(func(c *config.Config) {
		c.Gateway.Placement = config.PlacementOff // unit test may run on hosts without real /dev/tenstorrent
		c.Tenstorrent.Lock = lockPattern
	})
	gw := gateway.New(a, log.New(io.Discard, "", 0))
	defer gw.Close()
	gw.AllowOpen = true
	ts := httptest.NewServer(gw.Handler())
	defer ts.Close()
	t.Cleanup(func() {
		_, _ = runCLI(t, "stop", "--all")
	})

	resp, err := http.Get(ts.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/models status %d: %s", resp.StatusCode, body)
	}
	var list struct {
		Data []struct {
			ID            string `json:"id"`
			MaxModelLen   int    `json:"max_model_len"`
			ContextLength int    `json:"context_length"`
			Architecture  *struct {
				InputModalities []string `json:"input_modalities"`
			} `json:"architecture"`
			EMX map[string]any `json:"emx"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Data) != 1 {
		t.Fatalf("unexpected /v1/models response: %s (%v)", body, err)
	}
	entry := list.Data[0]
	if entry.ID != "mock-bm" || entry.MaxModelLen != 131072 || entry.ContextLength != 131072 {
		t.Fatalf("unexpected cold model context: %+v", entry)
	}
	if entry.Architecture == nil || !strings.Contains(strings.Join(entry.Architecture.InputModalities, ","), "image") {
		t.Fatalf("expected vision modality on cold tt-bundle: %+v", entry.Architecture)
	}
	conc, _ := entry.EMX["concurrency"].(map[string]any)
	if conc == nil || conc["serves"] != float64(8) || conc["mode"] != "shared" {
		t.Fatalf("expected cold concurrency serves=8 shared, got %+v", entry.EMX["concurrency"])
	}
	wt, _ := entry.EMX["weights"].(map[string]any)
	if wt == nil || wt["status"] != "ready" || wt["id"] == "" {
		t.Fatalf("expected ready .ttq weight fingerprint on cold /v1/models, got %+v", entry.EMX["weights"])
	}
	orig, _ := wt["origin"].(map[string]any)
	if orig == nil || orig["repo"] != "mistralai/NemoChonk-Nano-95B-A7B-Preview" {
		t.Fatalf("expected HF origin on /v1/models, got %+v", wt)
	}

	// Step 3: Send a real chat completion through the gateway -> triggers autostart -> 200 OK!
	// Clear EMX_SELF so launch.sh falls back cleanly to run.sh (since `go test` binary isn't `emx`).
	t.Setenv("EMX_SELF", "")
	chatReq := `{"model":"mock-bm","messages":[{"role":"user","content":"hi"}]}`
	cresp, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", bytes.NewBufferString(chatReq))
	if err != nil {
		t.Fatal(err)
	}
	cbody, _ := io.ReadAll(cresp.Body)
	cresp.Body.Close()
	if cresp.StatusCode != http.StatusOK || !strings.Contains(string(cbody), "hello from mock baremetal") {
		t.Fatalf("chat completion through gateway failed (%d): %s", cresp.StatusCode, cbody)
	}

	// Step 4: Stop cleanly via emx CLI.
	if _, err := runCLI(t, "stop", "mock-bm"); err != nil {
		t.Fatalf("stop mock-bm failed: %v", err)
	}
}
