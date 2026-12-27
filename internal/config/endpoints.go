package config

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/spec"
)

// Endpoint is an OpenAI-compatible server emx did not start (one `emx detect --add` found on this machine,
// or any other address): the gateway routes its models to it and lists them, and never starts, stops,
// evicts or places it.
type Endpoint struct {
	Name string `yaml:"name" json:"name"`
	// URL is the server's root, without /v1 (http://127.0.0.1:11434).
	URL string `yaml:"url" json:"url"`
	// Engine is what the server is (vllm, sglang, llama.cpp, ollama, lmstudio, tgi or openai); for display.
	Engine string `yaml:"engine,omitempty" json:"engine,omitempty"`
	// APIs it serves (default chat, completions and embeddings: the server answers what it can).
	APIs []string `yaml:"apis,omitempty" json:"apis,omitempty"`
	// APIKeyEnv names the environment variable holding the key the server requires.
	APIKeyEnv string `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
}

// DefaultEndpointAPIs are what an endpoint is assumed to serve when it does not say.
var DefaultEndpointAPIs = []string{"chat", "completions", "embeddings"}

// EndpointAPIs are the APIs e serves.
func (e Endpoint) EndpointAPIs() []string {
	if len(e.APIs) > 0 {
		return e.APIs
	}
	return DefaultEndpointAPIs
}

// NormalizeEndpointURL trims a trailing slash and /v1 from u: endpoints are stored by their root.
func NormalizeEndpointURL(u string) string {
	u = strings.TrimRight(strings.TrimSpace(u), "/")
	return strings.TrimRight(strings.TrimSuffix(u, "/v1"), "/")
}

func validateEndpoints(eps []Endpoint) error {
	seen := map[string]bool{}
	for _, e := range eps {
		if !NameRe.MatchString(e.Name) {
			return fmt.Errorf("endpoints: name %q must match %s", e.Name, NameRe)
		}
		if seen[e.Name] {
			return fmt.Errorf("endpoints: %q is listed twice", e.Name)
		}
		seen[e.Name] = true
		u, err := url.Parse(e.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return fmt.Errorf("endpoints: %s: url %q: want http(s)://host:port without credentials", e.Name, e.URL)
		}
		if NormalizeEndpointURL(e.URL) != e.URL {
			return fmt.Errorf("endpoints: %s: url %q: give the server's root (%s)", e.Name, e.URL, NormalizeEndpointURL(e.URL))
		}
		for _, a := range e.APIs {
			if _, ok := spec.APIs[a]; !ok {
				return fmt.Errorf("endpoints: %s: unknown api %q", e.Name, a)
			}
		}
		if e.APIKeyEnv != "" && strings.ContainsAny(e.APIKeyEnv, " =") {
			return fmt.Errorf("endpoints: %s: api_key_env %q is not a variable name", e.Name, e.APIKeyEnv)
		}
	}
	return nil
}

// Endpoint returns the endpoint called name.
func (c *Config) Endpoint(name string) (Endpoint, bool) {
	i := slices.IndexFunc(c.Endpoints, func(e Endpoint) bool { return e.Name == name })
	if i < 0 {
		return Endpoint{}, false
	}
	return c.Endpoints[i], true
}
