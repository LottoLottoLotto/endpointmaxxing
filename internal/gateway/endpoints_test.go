package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/config"
)

// A configured endpoint's models are listed and routed to with its own key; when it stops answering, a
// request for a model only it serves says so instead of trying to start the model.
func TestEndpointIsRoutedAndListed(t *testing.T) {
	t.Setenv("EMX_HOME", t.TempDir())
	t.Setenv("OLLAMA_KEY", "server-key")
	var gotAuth, gotBody string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer server-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1/models" {
			w.Write([]byte(`{"object":"list","data":[{"id":"llama3:8b","object":"model","owned_by":"library"}]}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		gotAuth, gotBody = r.Header.Get("Authorization"), string(b)
		w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1}}`))
	}))
	if _, err := config.Update(func(c *config.Config) error {
		c.Endpoints = []config.Endpoint{{Name: "ollama", URL: backend.URL, Engine: "ollama", APIKeyEnv: "OLLAMA_KEY"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, srv := newGateway(t)

	post := func(body string) (int, string) {
		resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	body := `{"model":"llama3:8b","messages":[]}`
	if status, out := post(body); status != 200 || gotBody != body || gotAuth != "Bearer server-key" {
		t.Fatalf("routed: status %d (%s), endpoint saw %q with %q", status, out, gotBody, gotAuth)
	}

	resp, err := http.Get(srv.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Data []struct {
			ID  string         `json:"id"`
			EMX map[string]any `json:"emx"`
		} `json:"data"`
	}
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list.Data) != 1 || list.Data[0].ID != "llama3:8b" || list.Data[0].EMX["endpoint"] != "ollama" {
		t.Fatalf("/v1/models: %+v, want llama3:8b from endpoint ollama", list.Data)
	}

	// Omitting "model" routes to the sole ready model on an external endpoint too.
	if status, out := post(`{"messages":[]}`); status != 200 || !strings.Contains(gotBody, `"model":"llama3:8b"`) {
		t.Fatalf("soleModel on endpoint: status %d (%s), endpoint saw %q", status, out, gotBody)
	}

	backend.Close()
	// The first request still finds it ready (the status is cached briefly) and fails over to nothing; the
	// next knows it is down and names it rather than trying to start a model emx does not have.
	if status, out := post(body); status != http.StatusBadGateway || !strings.Contains(out, "endpoint:ollama") {
		t.Fatalf("endpoint just went down: status %d %s, want 502 naming the endpoint", status, out)
	}
	if status, out := post(body); status != http.StatusBadGateway || !strings.Contains(out, "endpoint ollama serves") {
		t.Fatalf("endpoint down: status %d %s, want 502 saying it does not answer", status, out)
	}
	if status, _ := post(`{"model":"other","messages":[]}`); status != http.StatusNotFound {
		t.Fatalf("a model no endpoint serves: status %d, want 404", status)
	}
}

// Once a previously-seen endpoint starts failing and its cache TTL expires, failed refreshes still advance
// the cache timestamp so subsequent requests do not stall probing it on every call.
func TestEndpointModelsBackoffAfterFailure(t *testing.T) {
	t.Setenv("EMX_HOME", t.TempDir())
	var fail atomic.Bool
	var hits atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if fail.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"object":"list","data":[{"id":"m","object":"model"}]}`))
	}))
	defer backend.Close()
	ep := config.Endpoint{Name: "ep", URL: backend.URL}
	g, _ := newGateway(t)

	if got := g.endpointModels(context.Background(), ep, ""); len(got) != 1 || got[0] != "m" {
		t.Fatalf("initial models = %v, want [m]", got)
	}
	// Expire the cache and fail the next probe; the last list is kept and cached for another TTL.
	fail.Store(true)
	g.endpoints.mu.Lock()
	e := g.endpoints.byEP[ep.Name]
	e.at = time.Now().Add(-endpointModelsTTL - time.Second)
	g.endpoints.byEP[ep.Name] = e
	g.endpoints.mu.Unlock()

	for range 5 {
		if got := g.endpointModels(context.Background(), ep, ""); len(got) != 1 || got[0] != "m" {
			t.Fatalf("stale models = %v, want [m]", got)
		}
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("endpoint /v1/models probed %d times, want 2 (1 initial + 1 failed refresh)", got)
	}
}
