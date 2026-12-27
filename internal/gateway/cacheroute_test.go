package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/config"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/runtime"
)

// Two replicas of one model: each conversation's next turn goes back to the replica that served its first,
// whichever order the round-robin would have picked.
func TestCacheRoutingKeepsConversationsOnTheirReplica(t *testing.T) {
	t.Setenv("EMX_HOME", t.TempDir())
	var mu sync.Mutex
	served := map[string][]string{} // replica -> conversations it served, in order
	replica := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				w.Write([]byte(`{"object":"list","data":[{"id":"m","object":"model"}]}`))
				return
			}
			b, _ := io.ReadAll(r.Body)
			conv := "a"
			if strings.Contains(string(b), "conversation b") {
				conv = "b"
			}
			mu.Lock()
			served[name] = append(served[name], conv)
			mu.Unlock()
			w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":1}}`))
		}))
	}
	one, two := replica("one"), replica("two")
	defer one.Close()
	defer two.Close()
	if _, err := config.Update(func(c *config.Config) error {
		c.Endpoints = []config.Endpoint{{Name: "one", URL: one.URL}, {Name: "two", URL: two.URL}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, srv := newGateway(t)

	system := strings.Repeat("You are a careful assistant. ", 200) // a long start, different per conversation
	turn := func(conv string, turns int) string {
		msgs := []string{fmt.Sprintf(`{"role":"system","content":"conversation %s: %s"}`, conv, system)}
		for i := range turns {
			msgs = append(msgs, fmt.Sprintf(`{"role":"user","content":"question %d of conversation %s"}`, i, conv),
				fmt.Sprintf(`{"role":"assistant","content":"answer %d"}`, i))
		}
		body := `{"model":"m","messages":[` + strings.Join(msgs, ",") + `]}`
		resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
		return resp.Header.Get("X-Emx-Cache-Route")
	}
	turn("a", 1)
	turn("b", 1)
	// b goes first in the second round: round-robin alone would now swap the conversations' replicas.
	for i, order := range [][]string{{"b", "a"}, {"b", "b", "a"}, {"a", "a", "b"}} {
		for _, c := range order {
			if got := turn(c, i+2); got != routeHolder {
				t.Fatalf("conversation %s turn %d: route %q, want %q", c, i+2, got, routeHolder)
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for name, convs := range served {
		for _, c := range convs[1:] {
			if c != convs[0] {
				t.Fatalf("replica %s served %v: a conversation moved between replicas", name, convs)
			}
		}
	}
	if len(served) != 2 {
		t.Fatalf("served %v: the two conversations should have spread over both replicas", served)
	}
}

// A busy cache holder is waited for while recomputing the prefix elsewhere would take longer; after that the
// request goes to the least loaded other replica.
func TestCacheRoutingWaitsForABusyHolderThenSpills(t *testing.T) {
	t.Setenv("EMX_HOME", t.TempDir())
	g, _ := newGateway(t)
	holder := &runtime.Instance{ID: "m.a", Name: "m", StartTick: 1}
	other := &runtime.Instance{ID: "m.b", Name: "m", StartTick: 1}
	for _, in := range []*runtime.Instance{holder, other} {
		g.reports.Store(fmt.Sprintf("%s/%d", in.ID, in.StartTick), engineReport{slots: 1})
	}
	// Prompt speed: 1000 tokens/s at 4 bytes per token, so 32 chunks (2 KiB, 512 tokens) take about 0.5 s.
	for range 3 {
		g.iso.learn("m", 4000, 1000, 0, 0, time.Second)
	}
	prompt := fingerprintOf([]byte(strings.Repeat("x", 32*cacheChunk)))
	g.routes.record(routeKey(holder), prompt.chain, time.Now())
	g.acquire(holder.ID) // its only slot is in use

	go func() {
		time.Sleep(100 * time.Millisecond)
		g.release(holder.ID)
	}()
	got, outcome, reserved := g.cacheRoute(context.Background(), "m", []*runtime.Instance{other, holder}, prompt.chain)
	if outcome != routeWaited || got[0] != holder || reserved != holder.ID {
		t.Fatalf("holder freed in time: %s first, outcome %q, reserved %q; want the holder after waiting", got[0].ID, outcome, reserved)
	}
	// waitSlot claimed the freed slot atomically, so the holder is busy again until reserved is released.
	defer g.release(reserved)
	start := time.Now()
	got, outcome, reserved2 := g.cacheRoute(context.Background(), "m", []*runtime.Instance{holder, other}, prompt.chain)
	waited := time.Since(start)
	if outcome != routeSpilled || got[0] != other || got[1] != holder || reserved2 != "" {
		t.Fatalf("holder stayed busy: order %s,%s outcome %q reserved %q; want the other replica first", got[0].ID, got[1].ID, outcome, reserved2)
	}
	if waited < 400*time.Millisecond || waited > 2*time.Second {
		t.Fatalf("waited %s, want about the 0.5 s recomputing the prefix would take", waited)
	}

	// A prompt no replica holds goes to the least loaded one.
	g.acquire(other.ID)
	defer g.release(other.ID)
	fresh := fingerprintOf([]byte(strings.Repeat("y", 32*cacheChunk)))
	g.release(holder.ID)
	got, outcome, _ = g.cacheRoute(context.Background(), "m", []*runtime.Instance{other, holder}, fresh.chain)
	g.acquire(holder.ID)
	if outcome != routeSpread || got[0] != holder {
		t.Fatalf("no holder: %s first, outcome %q; want the idle replica", got[0].ID, outcome)
	}
}
