package cli

import (
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/config"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/detect"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/runtime"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/settings"
)

// ---- detect ----

// detected is one server `emx detect` found, with the endpoint it is (or was just) added as.
type detected struct {
	detect.Server
	Endpoint string `json:"endpoint,omitempty"`
	Added    bool   `json:"added,omitempty"`
}

func cmdDetect() *command {
	return &command{name: "detect", synopsis: "[--add]",
		summary: "find OpenAI-compatible model servers already running on this machine (vLLM, SGLang, llama.cpp, Ollama, LM Studio, TGI); --add routes to them through the gateway",
		tool:    true,
		build: func(fs *flag.FlagSet) action {
			add := fs.Bool("add", false, "add every server found that is not an endpoint yet (emx endpoint list)")
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("detect", pos, 0, 0); err != nil {
					return err
				}
				a, err := e.app()
				if err != nil {
					return err
				}
				// The ports of instances emx runs and of its gateway are emx's own, not discoveries.
				skip := map[int]bool{}
				ins, _ := runtime.List()
				for _, in := range ins {
					if in.Alive() && in.Port > 0 {
						skip[in.Port] = true
					}
				}
				if p := a.Config().Gateway.Port; p > 0 {
					skip[p] = true
				}
				cfg := a.Config()
				byURL := map[string]string{}
				names := map[string]bool{}
				for _, ep := range cfg.Endpoints {
					byURL[ep.URL] = ep.Name
					names[ep.Name] = true
				}
				var found []detected
				var adds []config.Endpoint
				for _, s := range detect.Scan(e.ctx, skip) {
					d := detected{Server: s, Endpoint: byURL[s.URL]}
					if d.Endpoint == "" && *add {
						d.Endpoint, d.Added = endpointName(s, names), true
						names[d.Endpoint] = true
						adds = append(adds, config.Endpoint{Name: d.Endpoint, URL: s.URL, Engine: s.Engine})
					}
					found = append(found, d)
				}
				if len(adds) > 0 {
					res, err := settings.PutEndpoints(adds...)
					if err != nil {
						return err
					}
					e.applied(res)
				}
				if found == nil {
					found = []detected{}
				}
				return e.out(found, func(w io.Writer) {
					if len(found) == 0 {
						fmt.Fprintln(w, "no model server found on this machine's loopback ports (emx endpoint add names one elsewhere)")
						return
					}
					rows := make([][]string, len(found))
					for i, d := range found {
						ep := d.Endpoint
						switch {
						case d.Added:
							ep += " (added)"
						case ep == "":
							ep = "-"
						}
						rows[i] = []string{d.URL, d.Engine, dash(d.Version), modelSummary(d.Models), ep}
					}
					e.table("URL\tENGINE\tVERSION\tMODELS\tENDPOINT", rows)
					if !*add {
						for _, d := range found {
							if d.Endpoint == "" {
								fmt.Fprintln(w, "\nemx detect --add routes the new ones through the gateway (their models are listed in /v1/models).")
								break
							}
						}
					}
				})
			}
		}}
}

// endpointName names a server found: its engine and port (ollama-11434), made unique among taken.
func endpointName(s detect.Server, taken map[string]bool) string {
	base := s.Engine + "-" + strconv.Itoa(s.Port)
	name := base
	for i := 2; taken[name]; i++ {
		name = base + "-" + strconv.Itoa(i)
	}
	return name
}

func modelSummary(models []string) string {
	switch {
	case len(models) == 0:
		return "(none loaded)"
	case len(models) > 3:
		return strings.Join(models[:3], ", ") + fmt.Sprintf(" and %d more", len(models)-3)
	}
	return strings.Join(models, ", ")
}

// ---- endpoint ----

func cmdEndpoint() *command {
	return &command{name: "endpoint", summary: "OpenAI-compatible servers emx did not start, routed to through the gateway",
		sub: []*command{endpointListCmd(), endpointAddCmd(), endpointRmCmd()}}
}

func endpointListCmd() *command {
	return &command{name: "list", summary: "configured endpoints", tool: true,
		build: func(fs *flag.FlagSet) action {
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("endpoint list", pos, 0, 0); err != nil {
					return err
				}
				a, err := e.app()
				if err != nil {
					return err
				}
				eps := a.Config().Endpoints
				if eps == nil {
					eps = []config.Endpoint{}
				}
				return e.out(eps, func(w io.Writer) {
					if len(eps) == 0 {
						fmt.Fprintln(w, "no endpoints (emx detect --add, or emx endpoint add <name> <url>)")
						return
					}
					rows := make([][]string, len(eps))
					for i, ep := range eps {
						rows[i] = []string{ep.Name, ep.URL, dash(ep.Engine), strings.Join(ep.EndpointAPIs(), ","), dash(ep.APIKeyEnv)}
					}
					e.table("NAME\tURL\tENGINE\tAPIS\tKEY FROM", rows)
				})
			}
		}}
}

func endpointAddCmd() *command {
	return &command{name: "add", synopsis: "<name> <url> [--engine E] [--apis chat,completions,embeddings] [--api-key-env VAR]",
		summary: "route to an OpenAI-compatible server at url (its root or its /v1); replaces an endpoint of the same name",
		build: func(fs *flag.FlagSet) action {
			engine := fs.String("engine", "", "what the server is, for display (vllm, sglang, llama.cpp, ollama, lmstudio, tgi, openai)")
			apis := fs.String("apis", "", "the APIs it serves (default chat,completions,embeddings)")
			keyEnv := fs.String("api-key-env", "", "environment variable of the gateway holding the key the server requires")
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("endpoint add", pos, 2, 2); err != nil {
					return err
				}
				ep := config.Endpoint{Name: pos[0], URL: pos[1], Engine: *engine, APIs: splitList(*apis), APIKeyEnv: *keyEnv}
				res, err := settings.PutEndpoints(ep)
				if err != nil {
					return err
				}
				e.applied(res)
				ep.URL = config.NormalizeEndpointURL(ep.URL)
				return e.out(ep, func(w io.Writer) { fmt.Fprintf(w, "endpoint %s -> %s\n", ep.Name, ep.URL) })
			}
		}}
}

func endpointRmCmd() *command {
	return &command{name: "rm", synopsis: "<name>...", summary: "stop routing to endpoints (the servers keep running)", tool: true,
		build: func(fs *flag.FlagSet) action {
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("endpoint rm", pos, 1, -1); err != nil {
					return err
				}
				for _, n := range pos {
					res, err := settings.RemoveEndpoint(n)
					if err != nil {
						return err
					}
					e.applied(res)
				}
				return e.out(map[string][]string{"removed": pos}, func(w io.Writer) {
					fmt.Fprintf(w, "removed %s\n", strings.Join(pos, ", "))
				})
			}
		}}
}
