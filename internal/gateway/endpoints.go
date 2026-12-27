package gateway

import (
	"context"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/config"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/detect"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/runtime"
)

// endpointEngine marks the stand-in instance of a configured endpoint when its engine is not named.
const endpointEngine = "endpoint"

// endpointModelsTTL is how long an endpoint's model list is trusted before it is asked again.
const endpointModelsTTL = 15 * time.Second

// endpointCache holds each endpoint's model list, by name, and deduplicates concurrent refreshes.
type endpointCache struct {
	mu       sync.Mutex
	byEP     map[string]endpointModels
	inflight map[string]*endpointCall
}

type endpointCall struct {
	done   chan struct{}
	models []string
}

type endpointModels struct {
	url    string // the list is the answer of this address (a changed URL asks again)
	models []string
	at     time.Time
}

var endpointClient = &http.Client{
	Timeout:       5 * time.Second,
	Transport:     &http.Transport{Proxy: nil},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// endpointID is the stand-in instance id of endpoint name.
func endpointID(name string) string { return "endpoint:" + name }

// endpointInstances are stand-ins for the configured endpoints (config.Endpoint), serving the models each
// lists now. Their status is their health URL's answer (instanceStatus), like any instance's.
func (g *Gateway) endpointInstances(ctx context.Context) []*runtime.Instance {
	eps := g.App.Config().Endpoints
	if len(eps) == 0 {
		return nil
	}
	out := make([]*runtime.Instance, 0, len(eps))
	for _, ep := range eps {
		key := ""
		if ep.APIKeyEnv != "" {
			key = os.Getenv(ep.APIKeyEnv)
		}
		engine := ep.Engine
		if engine == "" {
			engine = endpointEngine
		}
		out = append(out, &runtime.Instance{ID: endpointID(ep.Name), Name: ep.Name, Engine: engine, BaseURL: ep.URL,
			HealthURL: ep.URL + "/v1/models", APIs: ep.EndpointAPIs(), APIKey: key, Owner: "endpoint", External: true,
			Serves: g.endpointModels(ctx, ep, key)})
	}
	return out
}

// endpointModels is what ep serves: its /v1/models, asked at most every endpointModelsTTL. An endpoint that
// does not answer keeps its last list for another TTL (its health decides whether it is routed to), and
// concurrent callers share a single in-flight probe.
func (g *Gateway) endpointModels(ctx context.Context, ep config.Endpoint, key string) []string {
	c := &g.endpoints
	c.mu.Lock()
	cached, ok := c.byEP[ep.Name]
	if ok && cached.url == ep.URL && time.Since(cached.at) < endpointModelsTTL {
		c.mu.Unlock()
		return cached.models
	}
	if call := c.inflight[ep.Name]; call != nil {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.models
		case <-ctx.Done():
			if ok && cached.url == ep.URL {
				return cached.models
			}
			return nil
		}
	}
	if c.inflight == nil {
		c.inflight = map[string]*endpointCall{}
	}
	call := &endpointCall{done: make(chan struct{})}
	c.inflight[ep.Name] = call
	c.mu.Unlock()

	models, err := detect.Models(context.WithoutCancel(ctx), endpointClient, ep.URL, key)
	if err != nil {
		if ok && cached.url == ep.URL {
			models = cached.models
		} else {
			g.Log.Printf("endpoint %s: listing models: %v", ep.Name, err)
			models = nil
		}
	}
	c.mu.Lock()
	if c.byEP == nil {
		c.byEP = map[string]endpointModels{}
	}
	c.byEP[ep.Name] = endpointModels{url: ep.URL, models: models, at: time.Now()}
	call.models = models
	delete(c.inflight, ep.Name)
	close(call.done)
	c.mu.Unlock()
	return models
}
