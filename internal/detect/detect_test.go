package detect

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
)

// routes answers fetches from a fixed table; everything else fails as a 404 would.
func routes(m map[string]string) Fetch {
	return func(route string) (string, bool) {
		b, ok := m[route]
		return b, ok
	}
}

func TestProbeIdentifiesEngines(t *testing.T) {
	cases := []struct {
		name        string
		routes      map[string]string
		engine, ver string
		models      []string
	}{
		{"vllm by owned_by", map[string]string{
			"v1/models": `{"object":"list","data":[{"id":"Qwen/Qwen3-8B","object":"model","owned_by":"vllm"}]}`,
			"version":   `{"version":"0.11.0"}`,
		}, EngineVLLM, "0.11.0", []string{"Qwen/Qwen3-8B"}},
		{"llama.cpp by /props", map[string]string{
			"v1/models": `{"object":"list","data":[{"id":"qwen3-4b","object":"model","owned_by":"me"}]}`,
			"props":     `{"default_generation_settings":{},"total_slots":4,"build_info":"b6000-abc"}`,
		}, EngineLlamaCpp, "b6000-abc", []string{"qwen3-4b"}},
		{"ollama with nothing pulled", map[string]string{
			"v1/models":   `{"object":"list","data":null}`,
			"api/version": `{"version":"0.12.3"}`,
		}, EngineOllama, "0.12.3", []string{}},
		{"lm studio", map[string]string{
			"v1/models":     `{"object":"list","data":[{"id":"gemma","object":"model","owned_by":"organization_owner"}]}`,
			"api/v0/models": `{"object":"list","data":[{"id":"gemma","object":"model"}]}`,
		}, EngineLMStudio, "", []string{"gemma"}},
		{"tgi without /v1/models", map[string]string{
			"info": `{"model_id":"bigscience/bloom","version":"3.3.0","router":"text-generation-router"}`,
		}, EngineTGI, "3.3.0", []string{"bigscience/bloom"}},
		{"unknown openai server, duplicate and control-character ids dropped", map[string]string{
			"v1/models": `{"object":"list","data":[{"id":"a","object":"model"},{"id":"a","object":"model"},{"id":"b\u0007","object":"model"}]}`,
		}, EngineOpenAI, "", []string{"a"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Probe(routes(c.routes))
			if s == nil {
				t.Fatal("not identified")
			}
			if s.Engine != c.engine || s.Version != c.ver || !slices.Equal(s.Models, c.models) {
				t.Fatalf("got %s %q %q, want %s %q %q", s.Engine, s.Version, s.Models, c.engine, c.ver, c.models)
			}
		})
	}
}

func TestProbeRejectsWhatIsNotAModelServer(t *testing.T) {
	for _, r := range []map[string]string{
		{},
		{"v1/models": `<html>dev server</html>`},
		{"v1/models": `{"object":"list","data":[{"id":"x","object":"file"}]}`},
		{"info": `{"model_id":"x","router":"something-else"}`},
	} {
		if s := Probe(routes(r)); s != nil {
			t.Fatalf("%v identified as %+v", r, s)
		}
	}
}

func TestMergeListening(t *testing.T) {
	v4 := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:1F40 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 1 1
   1: 00000000:2CAA 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 2 1
   2: 0A01A8C0:04D2 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 3 1
   3: 0100007F:1F41 0100007F:9C40 01 00000000:00000000 00:00000000 00000000  1000        0 4 1
`
	v6 := `  sl  local_address                         remote_address                        st
   0: 00000000000000000000000001000000:7530 00000000000000000000000000000000:0000 0A
   1: 0000000000000000FFFF00000100007F:0BB8 00000000000000000000000000000000:0000 0A
   2: B80D0120000000000000000001000000:0050 00000000000000000000000000000000:0000 0A
`
	ports := map[int]Listening{}
	MergeListening(ports, v4, false)
	MergeListening(ports, v6, true)
	want := map[int]Listening{
		8000:  {V4: true}, // 127.0.0.1
		11434: {V4: true}, // 0.0.0.0
		30000: {V6: true}, // ::1
		3000:  {V4: true}, // ::ffff:127.0.0.1
	}
	if len(ports) != len(want) {
		t.Fatalf("got %v, want %v (a LAN address, an established connection and a global v6 address are not listeners here)", ports, want)
	}
	for p, l := range want {
		if ports[p] != l {
			t.Fatalf("port %d: got %+v, want %+v", p, ports[p], l)
		}
	}
}

func TestCandidatePorts(t *testing.T) {
	listening := map[int]Listening{5432: {V4: true}, 7810: {V4: true}, 9501: {V4: true}, 631: {V4: true}, 8000: {V4: true}}
	got := CandidatePorts([]int{8000, 11434}, listening, map[int]bool{7810: true})
	if want := []int{8000, 11434, 9501}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want well-known first, then listeners >= 1024 that are neither skipped nor databases: %v", got, want)
	}
}

func TestScanFindsALoopbackServer(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Write([]byte(`{"object":"list","data":[{"id":"m","object":"model","owned_by":"sglang"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer backend.Close()
	_, portText, _ := net.SplitHostPort(backend.Listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	s := probePort(context.Background(), port, map[int]Listening{port: {V4: true}})
	if s == nil || s.Engine != EngineSGLang || s.URL != "http://127.0.0.1:"+portText || !slices.Equal(s.Models, []string{"m"}) {
		t.Fatalf("got %+v", s)
	}
}
