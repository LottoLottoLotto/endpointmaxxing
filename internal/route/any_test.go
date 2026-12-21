package route

import (
	"testing"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/spec"
)

func TestRankAnyFormat(t *testing.T) {
	llama := &spec.Manifest{
		ID:           "llama.cpp",
		Capabilities: spec.Capabilities{Formats: []string{"gguf"}, Quantizations: []string{"*"}},
		Routing:      spec.Routing{Priority: map[string]int{"gguf": 60}},
	}
	vllm := &spec.Manifest{
		ID:           "vllm",
		Capabilities: spec.Capabilities{Formats: []string{"safetensors"}, Quantizations: []string{"*"}},
		Routing:      spec.Routing{Priority: map[string]int{"safetensors": 80}},
	}
	ttmx := &spec.Manifest{
		ID:           "ttmx",
		Capabilities: spec.Capabilities{Formats: []string{"any"}, Quantizations: []string{"*"}},
		Routing:      spec.Routing{Priority: map[string]int{"any": 0}},
	}
	allInstalled := func(string) bool { return true }

	// 1. Unpinned gguf with ONLY ttmx installed -> NOT compatible, Pick returns error
	candsUnpinned := Rank(Model{Format: "gguf"}, []*spec.Manifest{ttmx}, allInstalled, nil)
	if len(candsUnpinned) != 1 || candsUnpinned[0].Compatible {
		t.Fatalf("expected unpinned gguf to be incompatible with any-only engine, got %+v", candsUnpinned)
	}
	if pick, err := Pick(candsUnpinned); err == nil {
		t.Fatalf("expected Pick error for unpinned gguf with only ttmx installed, got %q", pick)
	}

	// 2. Pinned gguf -> compatible and picked
	candsPinned := Rank(Model{Format: "gguf", Engine: "ttmx"}, []*spec.Manifest{ttmx}, allInstalled, nil)
	if pick, err := Pick(candsPinned); err != nil || pick != "ttmx" {
		t.Fatalf("Pick(gguf, pinned=ttmx) = %q, %v; want ttmx", pick, err)
	}

	// 3. Format "any" model -> routes to ttmx
	candsAny := Rank(Model{Format: "any"}, []*spec.Manifest{vllm, ttmx}, allInstalled, nil)
	if pick, err := Pick(candsAny); err != nil || pick != "ttmx" {
		t.Fatalf("Pick(any) = %q, %v; want ttmx", pick, err)
	}

	// 4. Unpinned gguf with llama.cpp + ttmx -> llama.cpp wins and ttmx is NOT compatible
	candsBoth := Rank(Model{Format: "gguf"}, []*spec.Manifest{llama, ttmx}, allInstalled, nil)
	if pick, err := Pick(candsBoth); err != nil || pick != "llama.cpp" {
		t.Fatalf("Pick(gguf, llama+ttmx) = %q, %v; want llama.cpp", pick, err)
	}
	for _, c := range candsBoth {
		if c.Engine == "ttmx" && c.Compatible {
			t.Fatalf("expected ttmx to be incompatible for unpinned gguf, got %+v", c)
		}
	}
}
