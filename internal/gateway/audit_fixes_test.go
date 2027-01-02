package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/app"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/config"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/runtime"
)

func TestClientsRefuseRedirects(t *testing.T) {
	targetHit := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHit = true
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()

	mc, err := meshClient("", config.TLS{}, time.Second)
	if err != nil {
		t.Fatalf("meshClient: %v", err)
	}
	res, err := mc.Get(redirect.URL)
	if err != nil {
		t.Fatalf("meshClient.Get: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusFound || targetHit {
		t.Fatalf("meshClient followed redirect: status=%d targetHit=%v", res.StatusCode, targetHit)
	}

	res2, err := webhookClient.Post(redirect.URL, "application/json", nil)
	if err != nil {
		t.Fatalf("webhookClient.Post: %v", err)
	}
	res2.Body.Close()
	if res2.StatusCode != http.StatusFound || targetHit {
		t.Fatalf("webhookClient followed redirect: status=%d targetHit=%v", res2.StatusCode, targetHit)
	}
}

func TestParseSinceRejectsNegativeDurations(t *testing.T) {
	for _, bad := range []string{"-7d", "-24h", "-5m"} {
		if _, err := ParseSince(bad); err == nil {
			t.Fatalf("ParseSince(%q) = nil, want error", bad)
		}
	}
	for _, good := range []string{"7d", "24h", "0s", "2026-10-01"} {
		if _, err := ParseSince(good); err != nil {
			t.Fatalf("ParseSince(%q) = %v, want nil", good, err)
		}
	}
}

func TestPreloadedModelsAreSupervisedEvenWhenCLIStarted(t *testing.T) {
	t.Setenv("EMX_HOME", t.TempDir())
	if _, err := config.Update(func(c *config.Config) error {
		c.Gateway.RestartCrashed = true
		c.Gateway.Preload = []string{"nemochonk-95b"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a, err := app.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	g := New(a, nil)
	defer g.Close()

	if !g.isPreloaded("nemochonk-95b") || g.isPreloaded("other") {
		t.Fatalf("isPreloaded mismatch")
	}
	if !g.supervised(&runtime.Instance{Name: "nemochonk-95b", Owner: "cli"}) {
		t.Fatalf("preloaded cli instance should be supervised for crash restarts")
	}
	if g.supervised(&runtime.Instance{Name: "other", Owner: "cli"}) {
		t.Fatalf("non-preloaded cli instance must not be auto-restarted")
	}
	if !g.supervised(&runtime.Instance{Name: "other", Owner: "gateway"}) {
		t.Fatalf("gateway-owned instance should be supervised")
	}
}
