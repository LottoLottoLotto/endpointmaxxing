package gateway

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/runtime"
)

// Cache-aware routing (gateway.cache_routing). With several replicas of a model here (instances and
// endpoints), the next turn of a conversation goes back to the replica that served the turn before: that
// replica's prefix cache most likely still holds the whole conversation, so it skips recomputing it. When
// that replica is busy (all its slots in use), the request waits for it up to the time recomputing what only
// it holds would take elsewhere, at the model's measured prompt speed (at most routeMaxWait; routeDefaultWait
// until the speed is measured), then goes to the least loaded other replica.
//
// A request that continues nothing (a new conversation) goes to the least loaded replica, and among equally
// loaded ones to the one holding most of its start (a shared system prompt and tools): sending every new
// conversation that shares a system prompt to one replica would leave the others idle.
//
// Only fingerprints are kept (chained hashes of 64-byte chunks of the prompt, as cache isolation keeps),
// never prompt text. Replicas on other machines of a mesh are not ranked by cache: the machine is chosen
// first, then its replicas.
//
// The design (continuations pinned to their cache holder, waiting for a busy holder by the re-prefill time
// it saves, new conversations spread by load with cache warmth only a tie-break) follows WS Model Proxy's
// cache-aware pool routing (https://github.com/FlyCockpit/ws-model-proxy, docs/external-fallback.md; MIT,
// Copyright (c) 2026 FlyCockpit LLC, by Christopher Kapic).

const (
	routePrintsPer   = 64               // remembered prompts per replica
	routeMaxChunks   = 8192             // a prompt is matched on its first 512 KiB
	routeMinChunks   = 16               // a shared prefix shorter than 1 KiB is no reason to prefer a replica
	routeMaxAge      = 30 * time.Minute // engines evict older prefixes; so does the gateway
	routeMaxWait     = 30 * time.Second
	routeDefaultWait = 2 * time.Second
)

// Route outcomes, reported as X-Emx-Cache-Route and in emx_cache_route_total.
const (
	routeHolder  = "holder"  // the replica that served the conversation's previous turn took it
	routeWaited  = "waited"  // it was busy, and freed in time
	routeSpilled = "spilled" // it stayed busy: another replica took it
	routeSpread  = "spread"  // a new conversation: the least loaded replica took it
)

type routedPrint struct {
	chain []uint64
	at    time.Time
}

// cacheRoutes remembers, per replica (instance id and start, so a restarted engine starts cold), the prompts
// it served recently.
type cacheRoutes struct {
	mu      sync.Mutex
	byInst  map[string][]routedPrint
	pruneAt time.Time
}

func routeKey(in *runtime.Instance) string { return fmt.Sprintf("%s/%d", in.ID, in.StartTick) }

// match is, over the replica's remembered prompts, the most leading chunks of chain one shares (shared) and
// the longest one chain continues in full (continued: the next turn of a conversation it served; 0 if none).
func (c *cacheRoutes) match(key string, chain []uint64, now time.Time) (shared, continued int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.byInst[key] {
		if now.Sub(p.at) > routeMaxAge {
			continue
		}
		n := 0
		for n < len(p.chain) && n < len(chain) && p.chain[n] == chain[n] {
			n++
		}
		shared = max(shared, n)
		if continues(chain, p.chain, n) {
			continued = max(continued, len(p.chain))
		}
	}
	return shared, continued
}

// continues reports whether a prompt with chain starts with all of an earlier prompt with chain prev, given
// that they share n leading chunks: all of prev's but its last, which the longer prompt extends (a partial
// chunk hashes differently once more bytes follow), or all of a prompt cut at routeMaxChunks.
func continues(chain, prev []uint64, n int) bool {
	return len(chain) >= len(prev) && (n >= len(prev)-1 || n == routeMaxChunks)
}

// record remembers that the replica served a prompt. A prompt that continues a remembered one replaces it
// (the next turn of a conversation holds all of the previous one).
func (c *cacheRoutes) record(key string, chain []uint64, now time.Time) {
	if len(chain) == 0 {
		return
	}
	chain = slices.Clone(chain[:min(len(chain), routeMaxChunks)])
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byInst == nil {
		c.byInst = map[string][]routedPrint{}
	}
	prints := slices.DeleteFunc(c.byInst[key], func(p routedPrint) bool {
		if now.Sub(p.at) > routeMaxAge {
			return true
		}
		n := 0
		for n < len(p.chain) && n < len(chain) && p.chain[n] == chain[n] {
			n++
		}
		return continues(chain, p.chain, n)
	})
	prints = append(prints, routedPrint{chain: chain, at: now})
	if len(prints) > routePrintsPer {
		prints = prints[len(prints)-routePrintsPer:]
	}
	c.byInst[key] = prints
	if now.After(c.pruneAt) { // replicas that stopped leave nothing behind for long
		c.pruneAt = now.Add(routeMaxAge)
		for k, ps := range c.byInst {
			if len(ps) == 0 || now.Sub(ps[len(ps)-1].at) > routeMaxAge {
				delete(c.byInst, k)
			}
		}
	}
}

// replicaLoad is one candidate's state for routing.
type replicaLoad struct {
	in        *runtime.Instance
	shared    int // leading chunks of the prompt it holds
	continued int // chunks of an earlier prompt of the same conversation it served
	active    int
	slots     int // requests it serves at once; 0 when its engine does not say
}

func (r replicaLoad) busy() bool { return r.slots > 0 && r.active >= r.slots }

// load is how full the replica is, for spreading: in-flight requests per slot (per request when unknown).
func (r replicaLoad) load() float64 { return float64(r.active) / float64(max(r.slots, 1)) }

func byLoad(a, b replicaLoad) int {
	switch la, lb := a.load(), b.load(); {
	case la < lb:
		return -1
	case la > lb:
		return 1
	}
	return 0
}

// cacheRoute orders local candidates for a request whose prompt has fingerprint chain (see the comment at
// the top). The order of equals is kept (round-robin from ready). outcome is empty when there was nothing
// to choose. When waitSlot claims a freed slot on the holder, reservedID names that instance so the caller
// passes the already-acquired slot into forward (or releases it on early exit).
func (g *Gateway) cacheRoute(ctx context.Context, model string, cands []*runtime.Instance, chain []uint64) ([]*runtime.Instance, string, string) {
	if len(cands) < 2 || len(chain) == 0 {
		return cands, "", ""
	}
	now := time.Now()
	reps := make([]replicaLoad, len(cands))
	for i, in := range cands {
		g.activeMu.Lock()
		active := g.active[in.ID]
		g.activeMu.Unlock()
		shared, continued := g.routes.match(routeKey(in), chain, now)
		reps[i] = replicaLoad{in: in, shared: shared, continued: continued, active: active, slots: g.instanceReport(ctx, in).slots}
	}
	instances := func(rs []replicaLoad) []*runtime.Instance {
		out := make([]*runtime.Instance, len(rs))
		for i, r := range rs {
			out[i] = r.in
		}
		return out
	}
	// Least loaded first; among equals, the one holding most of the prompt's start.
	spread := func(rs []replicaLoad) {
		slices.SortStableFunc(rs, func(a, b replicaLoad) int {
			if c := byLoad(a, b); c != 0 {
				return c
			}
			return b.shared - a.shared
		})
	}
	// The holder continues the longest earlier prompt; among holders of equal ones, the least loaded.
	slices.SortStableFunc(reps, func(a, b replicaLoad) int {
		if a.continued != b.continued {
			return b.continued - a.continued
		}
		return byLoad(a, b)
	})
	holder := reps[0]
	if holder.continued < routeMinChunks {
		spread(reps)
		return instances(reps), routeSpread, ""
	}
	rest := reps[1:]
	spread(rest)
	if !holder.busy() {
		return append([]*runtime.Instance{holder.in}, instances(rest)...), routeHolder, ""
	}
	other := 0 // the most of the prompt another replica holds
	for _, r := range rest {
		other = max(other, r.shared)
	}
	wait := g.iso.holdFor(model, max(holder.shared-other, 0)*cacheChunk) // the re-prefill the holder saves
	if wait <= 0 {
		wait = routeDefaultWait
	}
	if g.waitSlot(ctx, holder.in.ID, holder.slots, min(wait, routeMaxWait)) {
		return append([]*runtime.Instance{holder.in}, instances(rest)...), routeWaited, holder.in.ID
	}
	return append(instances(rest), holder.in), routeSpilled, ""
}

// waitSlot waits up to max for instance id to have fewer than slots requests in flight and atomically
// claims that slot (incrementing active[id]) when it succeeds; false when it did not.
func (g *Gateway) waitSlot(ctx context.Context, id string, slots int, max time.Duration) bool {
	wake := func() {
		g.activeMu.Lock()
		g.idle.Broadcast()
		g.activeMu.Unlock()
	}
	timer := time.AfterFunc(max, wake)
	defer timer.Stop()
	stop := context.AfterFunc(ctx, wake)
	defer stop()
	deadline := time.Now().Add(max)
	g.activeMu.Lock()
	defer g.activeMu.Unlock()
	for g.active[id] >= slots {
		if !time.Now().Before(deadline) || ctx.Err() != nil {
			return false
		}
		g.idle.Wait()
	}
	g.active[id]++
	g.lastUsed[id] = time.Now()
	return true
}
