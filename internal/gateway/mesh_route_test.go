package gateway

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/app"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/config"
)

// Routing between machines: with measured speeds, the machine that would finish the request sooner wins,
// even when it is busier; without them, the one with fewer requests ahead per slot.
func TestRouteCandidatesPreferTheSoonerMachine(t *testing.T) {
	cpu := routeCand{name: "cpu", busy: 0, serves: 1, speed: 30}
	gpu := routeCand{name: "gpu", busy: 3, serves: 1, speed: 400} // three ahead, still sooner: 4/400 < 1/30
	cs := []routeCand{cpu, gpu}
	sortCands(cs)
	if cs[0].name != "gpu" {
		t.Fatalf("by speed: %v first", cs[0].name)
	}
	slowGPU := routeCand{name: "gpu", busy: 20, serves: 1, speed: 400} // 21/400 > 1/30
	cs = []routeCand{slowGPU, cpu}
	sortCands(cs)
	if cs[0].name != "cpu" {
		t.Fatalf("a long queue must lose to an idle machine: %v first", cs[0].name)
	}
	unmeasured := routeCand{name: "new", busy: 0, serves: 1}
	cs = []routeCand{gpu, unmeasured}
	sortCands(cs)
	if cs[0].name != "new" {
		t.Fatalf("without every speed, requests ahead decide: %v first", cs[0].name)
	}
	shared := routeCand{name: "shared", busy: 7, serves: 8, speed: 100} // a free slot: no round to wait
	single := routeCand{name: "single", busy: 1, serves: 1, speed: 100}
	cs = []routeCand{single, shared}
	sortCands(cs)
	if cs[0].name != "shared" {
		t.Fatalf("a free slot beats a queue at the same speed: %v first", cs[0].name)
	}
	// Equal cost: shared prefix warmth breaks the tie.
	cold := routeCand{name: "cold", busy: 0, serves: 1, speed: 100, shared: 0}
	warm := routeCand{name: "warm", busy: 0, serves: 1, speed: 100, shared: routeMinChunks + 4}
	cs = []routeCand{cold, warm}
	sortCands(cs)
	if cs[0].name != "warm" {
		t.Fatalf("equal cost should prefer warm prefix holder: %v first", cs[0].name)
	}
}

func TestMeshCrossNodeCacheAffinity(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	a, err := app.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.SetOverlay(func(c *config.Config) {
		c.Mesh = config.Mesh{
			Node: "edge",
			Peers: []config.MeshPeer{
				{Name: "peer-a", URL: "http://10.0.0.1:7777"},
				{Name: "peer-b", URL: "http://10.0.0.2:7777"},
			},
		}
	})
	g := &Gateway{App: a, active: map[string]int{}}
	g.mesh.peers = map[string]*peerView{
		"peer-a": {
			Name:  "peer-a",
			URL:   "http://10.0.0.1:7777",
			Up:    true,
			state: &peerState{Serving: map[string]servingState{"m": {Ready: true, Active: 0, Serves: 2, Speed: 100}}},
		},
		"peer-b": {
			Name:  "peer-b",
			URL:   "http://10.0.0.2:7777",
			Up:    true,
			state: &peerState{Serving: map[string]servingState{"m": {Ready: true, Active: 0, Serves: 2, Speed: 100}}},
		},
	}

	turn1 := fingerprintOf([]byte(strings.Repeat("system prompt and conversation turn 1. ", 60))).chain
	turn2 := fingerprintOf([]byte(strings.Repeat("system prompt and conversation turn 1. ", 60) + "follow-up question 2")).chain

	// Record turn 1 on peer-b; turn 2 should stick to peer-b even though peer-a sorts first alphabetically.
	g.routes.record(meshNodeKey("peer-b", "m"), turn1, time.Now())
	cands, outcome := g.meshTargets(context.Background(), "m", "chat", turn2)
	if outcome != routeHolder || len(cands) == 0 || cands[0].Owner != "peer-b" {
		t.Fatalf("expected holder peer-b, got outcome=%q cands=%v", outcome, cands)
	}

	// Saturate peer-b: turn 2 should spill to peer-a.
	g.mesh.peers["peer-b"].state.Serving["m"] = servingState{Ready: true, Active: 2, Serves: 2, Speed: 100}
	cands, outcome = g.meshTargets(context.Background(), "m", "chat", turn2)
	if outcome != routeSpilled || len(cands) == 0 || cands[0].Owner != "peer-a" {
		t.Fatalf("expected spilled peer-a, got outcome=%q cands=%v", outcome, cands)
	}
}

func TestEngineManifestHotReload(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	a, err := app.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, ok := a.EngineRegistry().Get("hot-custom"); ok {
		t.Fatal("hot-custom should not exist initially")
	}
	before := configStamps()
	if err := os.MkdirAll(config.EnginesDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `spec: emx.engine/v1
id: hot-custom
name: Hot Custom
binary: {candidates: [hot-custom]}
launch: {command: ["{bin}", --port, "{port}"]}
health: {path: /health}
capabilities: {formats: [hot-fmt], quantizations: ["*"], apis: [chat]}
`
	if err := os.WriteFile(filepath.Join(config.EnginesDir(), "hot-custom.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	after := configStamps()
	if !stampsDiffer(before, after) {
		t.Fatal("configStamps did not detect new engine manifest")
	}
	if err := a.Refresh(); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if _, ok := a.EngineRegistry().Get("hot-custom"); !ok {
		t.Fatal("Refresh did not load hot-custom engine manifest")
	}
}

func TestSharedSettingPaths(t *testing.T) {
	for path, want := range map[string]bool{
		"/emx/v1/keys": true, "/emx/v1/keys/alice/rotate": true, "/emx/v1/teams/ml": true, "/emx/v1/prices/q*": true,
		"/emx/v1/aliases/chat": true, "/emx/v1/models": false, "/emx/v1/clients/bob/data": false,
	} {
		if sharedSetting(path) != want {
			t.Errorf("%s: %v", path, !want)
		}
	}
}

func TestHeterogeneousServiceTimeAndLiveEWMASpeed(t *testing.T) {
	// Node A has faster decode (120 tok/s) but slow prefill (300 tok/s);
	// Node B has slightly slower decode (100 tok/s) but fast prefill (3000 tok/s).
	// On a 3000-token prompt + 32-token answer:
	//   A = 3000/300 + 32/120 = 10.27s
	//   B = 3000/3000 + 32/100 = 1.32s -> B wins!
	nodeA := routeCand{name: "slow-pf", busy: 0, serves: 1, speed: 120, prefillSpeed: 300, estPrompt: 3000, estOut: 32}
	nodeB := routeCand{name: "fast-pf", busy: 0, serves: 1, speed: 100, prefillSpeed: 3000, estPrompt: 3000, estOut: 32}
	cs := []routeCand{nodeA, nodeB}
	sortCands(cs)
	if cs[0].name != "fast-pf" {
		t.Fatalf("expected fast-pf to win on 3000-tok prompt + short gen, got %s", cs[0].name)
	}

	// On a short 32-token prompt + 1024-token generation:
	//   A = 32/300 + 1024/120 = 8.64s
	//   B = 32/3000 + 1024/100 = 10.25s -> A wins!
	nodeA.estPrompt, nodeA.estOut = 32, 1024
	nodeB.estPrompt, nodeB.estOut = 32, 1024
	cs = []routeCand{nodeB, nodeA}
	sortCands(cs)
	if cs[0].name != "slow-pf" {
		t.Fatalf("expected faster decoder slow-pf to win on 1024-tok generation, got %s", cs[0].name)
	}
}
