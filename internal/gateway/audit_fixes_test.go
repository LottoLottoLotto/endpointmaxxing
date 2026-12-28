package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/config"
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
