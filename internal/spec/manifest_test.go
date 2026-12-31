package spec

import (
	"strings"
	"testing"
)

func TestBuiltinManifestsValid(t *testing.T) {
	ms, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) == 0 {
		t.Fatal("no builtin manifests")
	}
}

const minimal = `
spec: emx.engine/v1
id: toy
name: Toy
binary: {candidates: [toy-server]}
launch: {command: ["{bin}", --port, "{port}"]}
health: {path: /health}
capabilities: {formats: [gguf], quantizations: ["*"], apis: [chat]}
`

const host = "host: {load: /admin/load, unload: /admin/unload, models: /admin/models}\n"

func TestParseRejects(t *testing.T) {
	cases := map[string]struct{ yaml, want string }{
		"no port": {
			strings.Replace(minimal, `--port, "{port}"`, `--x`, 1), "must place {port}",
		},
		"unknown placeholder": {
			strings.Replace(minimal, `"{bin}"`, `"{binary}"`, 1), "unknown placeholder {binary}",
		},
		"unknown flag": {
			minimal + "flags: {context: [-c, \"{value}\"]}\n", "not a unified flag",
		},
		"valued flag without value": {
			minimal + "flags: {ctx: [-c]}\n", "must place {value}",
		},
		"unknown api": {
			strings.Replace(minimal, "apis: [chat]", "apis: [chat, speech]", 1), `"speech" unknown`,
		},
		"unknown field": {
			minimal + "lanuch: {}\n", "field lanuch not found",
		},
		"priority for unsupported format": {
			minimal + "routing: {priority: {safetensors: 5}}\n", "format not in capabilities.formats",
		},
		"host without paths": {
			minimal + "host: {load: /admin/load}\n", "host.unload: required",
		},
		"host launch naming a model": {
			strings.Replace(minimal, `"{bin}"`, `"{bin}", -m, "{model_path}"`, 1) + host, "per-model placeholder {model_path}",
		},
		"host with per-model flags": {
			minimal + host + "flags: {ctx: [-c, \"{value}\"]}\n", "takes no per-model flags",
		},
		"api_key_env that is no variable name": {
			strings.Replace(minimal, `"{port}"]`, `"{port}"], api_key_env: "TOY KEY"`, 1), "launch.api_key_env",
		},
		"host with api_key_env": {
			strings.Replace(minimal, `"{port}"]`, `"{port}"], api_key_env: TOY_API_KEY`, 1) + host, "launch.api_key_env: a multi-model host",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(c.yaml), "test")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want error containing %q, got %v", c.want, err)
			}
		})
	}
}

func TestParseAcceptsShorthandAndEnvPlaceholders(t *testing.T) {
	y := minimal + `flags:
  ctx: [-c, "{value}"]
  gpus: {env: {CUDA_VISIBLE_DEVICES: "{value}"}}
  flash_attn: [-fa, "on"]
`
	y = strings.Replace(y, "health:", "vars: {p: \"{env.PATH}\"}\nhealth:", 1)
	m, err := Parse([]byte(y), "test")
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Flags["ctx"].Args; len(got) != 2 || got[0] != "-c" {
		t.Fatalf("shorthand args: %v", got)
	}
}

func TestExpand(t *testing.T) {
	t.Setenv("EMX_T", "/x")
	got, err := Expand("{a}:{env.EMX_T}:{env.EMX_UNSET}", map[string]string{"a": "1"})
	if err != nil || got != "1:/x:" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := Expand("{missing}", nil); err == nil {
		t.Fatal("unknown placeholder accepted")
	}
}

// launch.api_key_env moves the engine API key from the command line to the engine's environment.
func TestAPIKeyEnvReplacesTheArgumentMapping(t *testing.T) {
	y := minimal + "flags: {api_key: [--api-key, \"{value}\"]}\n"
	m, err := Parse([]byte(y), "test")
	if err != nil {
		t.Fatal(err)
	}
	if fm, ok := m.FlagMapFor("api_key"); !ok || len(fm.Args) != 2 || len(fm.Env) != 0 {
		t.Fatalf("argv mapping: %+v %v", fm, ok)
	}
	m, err = Parse([]byte(strings.Replace(y, `"{port}"]`, `"{port}"], api_key_env: TOY_API_KEY`, 1)), "test")
	if err != nil {
		t.Fatal(err)
	}
	if fm, ok := m.FlagMapFor("api_key"); !ok || len(fm.Args) != 0 || fm.Env["TOY_API_KEY"] != "{value}" {
		t.Fatalf("env mapping: %+v %v", fm, ok)
	}
	if _, ok := m.FlagMapFor("ctx"); ok {
		t.Fatal("a flag the manifest does not map was reported as supported")
	}
}

// Flags that let their value pick code or files on the host are marked, so the settings API can refuse them.
func TestHostOnlyFlags(t *testing.T) {
	for _, f := range Unified {
		if want := f.Key == "trust_remote_code"; f.HostOnly != want {
			t.Errorf("%s: HostOnly = %v, want %v", f.Key, f.HostOnly, want)
		}
	}
}

func TestContextReadAndRegistered(t *testing.T) {
	c := &Context{Path: "/v1/models", Field: "data.0.meta.n_ctx", SplitBy: "parallel"}
	for body, want := range map[string]int{
		`{"data":[{"meta":{"n_ctx":32768}}]}`:   32768,
		`{"data":[]}`:                           0,
		`{"data":[{"meta":{"n_ctx":"32768"}}]}`: 0,
		`{"data":[{"meta":{"n_ctx":-1}}]}`:      0,
		`not json`:                              0,
	} {
		if got := c.Read([]byte(body)); got != want {
			t.Errorf("Read(%s) = %d, want %d", body, got, want)
		}
	}
	for want, flags := range map[int]map[string]string{
		4096:  {"ctx": "16384", "parallel": "4"},
		16384: {"ctx": "16384"},
		0:     {"parallel": "4"},
	} {
		if got := c.Registered(flags); got != want {
			t.Errorf("Registered(%v) = %d, want %d", flags, got, want)
		}
	}
	var none *Context
	if got := none.Registered(map[string]string{"ctx": "8192", "parallel": "2"}); got != 8192 {
		t.Errorf("an engine that does not split its context: %d, want 8192", got)
	}
}

func TestSlotsAreAskedOrFixedNotBoth(t *testing.T) {
	if n := (&Slots{Path: "/props", Field: "total_slots"}).Read([]byte(`{"total_slots":4}`)); n != 4 {
		t.Errorf("slots read %d, want 4", n)
	}
	raw, ok := BuiltinYAML("llama.cpp")
	if !ok {
		t.Fatal("no builtin llama.cpp manifest")
	}
	base := string(raw)
	i := strings.Index(base, "\nslots:\n")
	j := strings.Index(base[i+1:], "\n\n") + i + 1
	for block, ok := range map[string]bool{
		"slots:\n  count: 1\n":                                       true,
		"slots:\n  path: /props\n  field: total_slots\n":             true,
		"slots:\n  count: 2\n  path: /props\n  field: total_slots\n": false,
		"slots:\n  path: /props\n":                                   false,
		"slots:\n  count: -1\n":                                      false,
	} {
		_, err := Parse([]byte(base[:i+1]+block+base[j:]), "test")
		if (err == nil) != ok {
			t.Errorf("%q: %v, want accepted=%v", block, err, ok)
		}
	}
}

func TestCustomFormatsAndDetect(t *testing.T) {
	valid := `
spec: emx.engine/v1
id: ttmx
name: TTMaxxing
binary: {candidates: [ttmx]}
launch: {command: ["{bin}", serve, "{model_path}", --port, "{port}"]}
health: {path: /health}
detect:
  tt-bundle:
    files: [tt-bundle.yaml, tt_kernel_manifest.json]
    extensions: [.q4q]
    config: [config.json, hf/config.json]
capabilities: {formats: [tt-bundle], quantizations: ["*"], apis: [chat]}
routing: {priority: {tt-bundle: 100}}
`
	m, err := Parse([]byte(valid), "test")
	if err != nil {
		t.Fatalf("valid custom format rejected: %v", err)
	}
	if !m.HasFormat("tt-bundle") || m.HasFormat("gguf") {
		t.Fatalf("HasFormat mismatch: tt-bundle=%v gguf=%v", m.HasFormat("tt-bundle"), m.HasFormat("gguf"))
	}

	wild := strings.Replace(minimal, "formats: [gguf]", `formats: ["*"]`, 1) + "routing: {priority: {\"*\": 10}}\n"
	mw, err := Parse([]byte(wild), "test")
	if err != nil {
		t.Fatalf("wildcard format rejected: %v", err)
	}
	if !mw.HasFormat("anything") {
		t.Fatal("wildcard manifest should accept any format")
	}

	reject := map[string]struct{ yaml, want string }{
		"bad format name": {
			strings.Replace(minimal, "formats: [gguf]", `formats: ["Bad Format"]`, 1), "must be \"*\" or match",
		},
		"detect unlisted format": {
			minimal + "detect:\n  tt-bundle: {files: [tt-bundle.yaml]}\n", "must be listed in capabilities.formats",
		},
		"detect builtin format": {
			minimal + "detect:\n  gguf: {extensions: [.gguf]}\n", "cannot override built-in format detection",
		},
		"detect empty": {
			strings.Replace(minimal, "formats: [gguf]", "formats: [tt-bundle]", 1) + "detect:\n  tt-bundle: {}\n", "needs files or extensions",
		},
		"detect path traversal": {
			strings.Replace(minimal, "formats: [gguf]", "formats: [tt-bundle]", 1) + "detect:\n  tt-bundle: {files: [../escape]}\n", "relative path without ..",
		},
		"detect bad extension": {
			strings.Replace(minimal, "formats: [gguf]", "formats: [tt-bundle]", 1) + "detect:\n  tt-bundle: {extensions: [q4q]}\n", "file suffix starting with '.'",
		},
	}
	for name, tc := range reject {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml), "test")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}
