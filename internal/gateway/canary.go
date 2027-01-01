package gateway

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/runtime"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/verify"
)

// canaryInterval bounds how often an idle ready instance is re-probed against its
// golden first-boot greedy fingerprint to catch silent accelerator SRAM/DRAM corruption.
const canaryInterval = 15 * time.Minute

type canaryEntry struct {
	golden    *verify.CanarySignature
	checkedAt time.Time
	running   bool
}

type canaryState struct {
	mu      sync.Mutex
	entries map[string]*canaryEntry // by instance ID
}

func (g *Gateway) maybeCheckCanary(in *runtime.Instance) {
	if in == nil || in.External || in.Hosting || in.BaseURL == "" {
		return
	}
	if len(in.APIs) > 0 && !slices.Contains(in.APIs, "chat") {
		return
	}
	// Never disturb an instance with active in-flight traffic.
	g.activeMu.Lock()
	busy := g.active[in.ID]
	g.activeMu.Unlock()
	if busy > 0 {
		return
	}

	g.canaries.mu.Lock()
	if g.canaries.entries == nil {
		g.canaries.entries = map[string]*canaryEntry{}
	}
	ent := g.canaries.entries[in.ID]
	if ent == nil {
		ent = &canaryEntry{}
		g.canaries.entries[in.ID] = ent
	}
	if ent.running || (!ent.checkedAt.IsZero() && time.Since(ent.checkedAt) < canaryInterval) {
		g.canaries.mu.Unlock()
		return
	}
	ent.running = true
	golden := ent.golden
	g.canaries.mu.Unlock()

	go func(inst *runtime.Instance, ref *verify.CanarySignature) {
		sig, err := verify.CaptureCanary(context.Background(), inst.BaseURL, inst.Name)
		g.canaries.mu.Lock()
		e := g.canaries.entries[inst.ID]
		if e != nil {
			e.running = false
			e.checkedAt = time.Now() // also after an error: an engine that refuses the probe is not asked at every health check
			if err == nil && e.golden == nil {
				e.golden = sig
			}
		}
		g.canaries.mu.Unlock()
		if err != nil || ref == nil || sig == nil {
			return
		}
		if drifted, why := verify.CheckCanary(ref, sig); drifted {
			g.Log.Printf("%s: %s; marking unhealthy", inst.ID, why)
			runtime.RecordEvent("canary_drift", inst, why)
			g.setStatus(inst.ID, statusUnhealthy)
			if g.gw().RestartCrashed && inst.Owner == "gateway" {
				g.waitIdle(inst.ID, 10*time.Second)
				if err := inst.StopFor("canary drift"); err == nil {
					g.restart(inst, "canary drift")
				}
			}
		}
	}(in, golden)
}
