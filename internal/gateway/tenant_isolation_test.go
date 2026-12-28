package gateway

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/app"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/keys"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/paths"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/runtime"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/settings"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/spec"
)

func TestTenantIsolationHeaderAndEviction(t *testing.T) {
	t.Setenv("EMX_HOME", t.TempDir())

	var mu sync.Mutex
	var gotTenants []string
	var evictedPaths []string
	var evictedAuths []string

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/props" {
			w.Write([]byte(`{"total_slots":8,"modalities":{"vision":true}}`))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/admin/tenants/") && strings.HasSuffix(r.URL.Path, "/evict") {
			mu.Lock()
			evictedPaths = append(evictedPaths, r.URL.Path)
			evictedAuths = append(evictedAuths, r.Header.Get("Authorization"))
			mu.Unlock()
			w.Write([]byte(`{"evicted_snapshots":1}`))
			return
		}
		mu.Lock()
		gotTenants = append(gotTenants, r.Header.Get("X-Emx-Tenant"))
		mu.Unlock()
		w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":1}}`))
	}))
	defer backend.Close()

	in := runtime.Instance{
		ID:              "nc.tt-bundle",
		Name:            "nc",
		Engine:          "tt-bundle",
		PID:             os.Getpid(),
		StartTick:       selfStartTick(t),
		BaseURL:         backend.URL,
		HealthURL:       backend.URL + "/health",
		APIs:            []string{"chat", "completions", "responses"},
		APIKey:          "engine-secret-key",
		TenantIsolation: true,
		TenantEvict:     "/admin/tenants/{tenant}/evict",
	}
	data, _ := json.Marshal(in)
	dir := filepath.Join(paths.State(), "instances")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "nc.tt-bundle.json"), data, 0o644)

	a, err := app.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)

	// Create two user keys (alpha and beta) and an admin key.
	adminSec, _, err := settings.AddKey(a.Config(), keys.Key{Name: "adm", Role: keys.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	alphaSec, _, err := settings.AddKey(a.Config(), keys.Key{Name: "alpha", Role: keys.RoleUser, Team: "team-a"})
	if err != nil {
		t.Fatal(err)
	}
	betaSec, _, err := settings.AddKey(a.Config(), keys.Key{Name: "beta", Role: keys.RoleUser, Team: "team-b"})
	if err != nil {
		t.Fatal(err)
	}

	g := New(a, log.New(io.Discard, "", 0))
	srv := httptest.NewServer(g.Handler())
	defer srv.Close()

	doReq := func(method, path, body, key string, extra map[string]string) *http.Response {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp
	}

	// 1. Alpha sends request while trying to spoof X-Emx-Tenant: beta -> backend MUST see "alpha"!
	if resp := doReq("POST", "/v1/chat/completions", `{"model":"nc","messages":[]}`, alphaSec, map[string]string{"X-Emx-Tenant": "beta"}); resp.StatusCode != 200 {
		t.Fatalf("alpha chat: status %d", resp.StatusCode)
	}
	// 2. Beta sends request while trying to spoof X-Emx-Tenant: alpha -> backend MUST see "beta"!
	if resp := doReq("POST", "/v1/chat/completions", `{"model":"nc","messages":[]}`, betaSec, map[string]string{"X-Emx-Tenant": "alpha"}); resp.StatusCode != 200 {
		t.Fatalf("beta chat: status %d", resp.StatusCode)
	}

	mu.Lock()
	if len(gotTenants) != 2 || gotTenants[0] != "alpha" || gotTenants[1] != "beta" {
		t.Fatalf("gotTenants = %v, want [alpha beta]", gotTenants)
	}
	mu.Unlock()

	// 3. Removing key "alpha" via settings API MUST trigger authenticated POST /admin/tenants/alpha/evict!
	if resp := doReq("DELETE", "/emx/v1/keys/alpha", "", adminSec, nil); resp.StatusCode != 200 {
		t.Fatalf("delete alpha key: status %d", resp.StatusCode)
	}
	// 4. Explicit cache eviction endpoint MUST trigger authenticated POST /admin/tenants/beta/evict!
	if resp := doReq("POST", "/emx/v1/cache/evict", `{"tenant":"beta"}`, adminSec, nil); resp.StatusCode != 200 {
		t.Fatalf("evict beta cache: status %d", resp.StatusCode)
	}

	mu.Lock()
	if len(evictedPaths) != 2 || evictedPaths[0] != "/admin/tenants/alpha/evict" || evictedPaths[1] != "/admin/tenants/beta/evict" {
		t.Fatalf("evictedPaths = %v", evictedPaths)
	}
	for i, auth := range evictedAuths {
		if auth != "Bearer engine-secret-key" {
			t.Fatalf("evict[%d] Authorization = %q, want Bearer engine-secret-key", i, auth)
		}
	}
	mu.Unlock()
}

func TestBuiltinTTBundleAndTTMXManifests(t *testing.T) {
	all, err := spec.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*spec.Manifest{}
	for _, m := range all {
		byID[m.ID] = m
	}
	for _, id := range []string{"tt-bundle", "ttmx"} {
		m := byID[id]
		if m == nil {
			t.Fatalf("missing builtin engine %q", id)
		}
		if probs := m.Validate(); len(probs) > 0 {
			t.Fatalf("builtin %q invalid: %v", id, probs)
		}
		if !m.SupportsTenantIsolation() {
			t.Fatalf("builtin %q should declare tenant-isolation", id)
		}
		if m.Launch.TenantEvict != "/admin/tenants/{tenant}/evict" {
			t.Fatalf("builtin %q tenant_evict = %q", id, m.Launch.TenantEvict)
		}
		if m.Slots == nil || m.Slots.Path != "/props" || m.Slots.Field != "total_slots" {
			t.Fatalf("builtin %q slots = %+v", id, m.Slots)
		}
		if m.Vision == nil || m.Vision.Path != "/props" || m.Vision.Field != "modalities.vision" {
			t.Fatalf("builtin %q vision = %+v", id, m.Vision)
		}
	}
}
