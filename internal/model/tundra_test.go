package model

import (
	"os"
	"path/filepath"
	"testing"
)

// Tundra is a Strata fork whose configs have the same shape: they must reach the right engine.
func TestTundraAndStrataConfigsAreToldApart(t *testing.T) {
	dir := t.TempDir()
	for name, tc := range map[string]struct{ body, format, arch, quant string }{
		"frost": {`{"exe":"./tundra","arch":"qwen4exp_q4_lite","model_name":"qwen4","args":["--pack","p","--native","models/Qwen4-35B-A3B-FROST3.5-00001-of-00002.gguf","--ple-gguf","ngram/Qwen4-35B-A3B-ngram-IQ4_NL.gguf"]}`,
			"tundra-config", "qwen4exp_q4_lite", "FROST3.5"},
		"frost4":     {`{"exe":"/opt/t/tundra","args":["--native","/m/Qwen4-35B-A3B-FROST4-00001-of-00002.gguf"]}`, "tundra-config", "", "FROST4"},
		"family":     {`{"exe":"/opt/t/tundra-hy4","model_name":"hy40","args":["--native","/m/Hy4.1-UD-Q4_K_XL-00001-of-00003.gguf"]}`, "tundra-config", "hy40", "Q4_K_XL"},
		"windows":    {`{"exe":"C:\\t\\Tundra.exe","args":["--gguf","C:\\m\\Muse-GSQ-RCO-IQ3_XXS.gguf","--draft-gguf","C:\\m\\dflash-Q4_K.gguf"]}`, "tundra-config", "", "IQ3_XXS"},
		"unlabelled": {`{"exe":"/opt/t/tundra","args":["--native","/m/trunk40.gguf","--ple-gguf","/m/x-IQ4_NL.gguf"]}`, "tundra-config", "", ""},
		"strata":     {`{"exe":"/home/tundra/Strata/strata","model_name":"flash-iq3_s","args":["-m","x"]}`, "strata-config", "qwen3.8-flash-next", "IQ3_S"},
	} {
		p := filepath.Join(dir, name+".json")
		if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := Inspect(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if info.Format != tc.format || info.Arch != tc.arch || info.Quant != tc.quant {
			t.Errorf("%s: %s %q %q, want %s %q %q", name, info.Format, info.Arch, info.Quant, tc.format, tc.arch, tc.quant)
		}
	}
}
