// Package model identifies a model's format, architecture and quantization
// from its files, so routing can match it against engine capabilities.
package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/paths"
)

// Info is what emx knows about a model source.
type Info struct {
	Source string `json:"source"`
	// Path is the local file or directory engines load ("" for an uncached HF repo).
	Path string `json:"path,omitempty"`
	// Ref is what path-or-repo engines (vLLM, SGLang) are given: Path, or the repo id.
	Ref    string `json:"ref"`
	Format string `json:"format"`
	Arch   string `json:"arch,omitempty"`
	// Quant is the GGUF file type (Q4_K_M, ...) or the HF quantization method (fp8, gptq, ...).
	Quant string `json:"quant,omitempty"`
	Bytes int64  `json:"bytes,omitempty"`
}

var repoRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)

// IsRepoID reports whether source has the form of a Hugging Face repo id (org/name); a source is one when
// no local path of that name exists.
func IsRepoID(source string) bool {
	return repoRe.MatchString(source) && !strings.HasPrefix(source, ".")
}

// MissingLocal reports whether source names a local file or directory that does not exist (a Hugging Face
// repo id is never missing here: it downloads on first use).
func MissingLocal(source string) bool {
	p := paths.Expand(source)
	if _, err := os.Stat(p); err != nil {
		return os.IsNotExist(err) && !IsRepoID(source)
	}
	return strataWeightsMissing(p)
}

// strataWeightsMissing reports whether path is a Strata or Tundra config that names weight files (.gguf) which are
// gone: the config is only a pointer, and a model whose weights were deleted cannot start.
func strataWeightsMissing(path string) bool {
	if !strings.HasSuffix(path, ".json") {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var c strataConfig
	if json.Unmarshal(data, &c) != nil || c.Exe == "" {
		return false
	}
	for _, arg := range c.Args {
		if filepath.IsAbs(arg) && strings.HasSuffix(strings.ToLower(arg), ".gguf") {
			if _, err := os.Stat(arg); os.IsNotExist(err) {
				return true
			}
		}
	}
	return false
}

// FormatRule describes a manifest-declared custom format detector.
type FormatRule struct {
	Format     string
	Files      []string
	Extensions []string
	Config     []string
}

// InspectOptions configures model inspection with manifest-declared custom
// format detectors and an optional fallback format (used when the caller
// explicitly pins an engine that accepts custom/wildcard formats).
type InspectOptions struct {
	Rules          []FormatRule
	FallbackFormat string
}

// Inspect identifies source: a .gguf file, a directory of GGUF shards or of a
// Hugging Face checkpoint, a Strata or Tundra config, a Hyperflare runtime core (a packed
// .safetensors file or a core directory), or a Hugging Face repo id.
func Inspect(source string) (*Info, error) {
	return InspectWith(source, InspectOptions{})
}

// InspectWith identifies source using built-in detectors plus opts.Rules.
func InspectWith(source string, opts InspectOptions) (*Info, error) {
	info, err := inspect(source, opts)
	if info != nil {
		// These come out of the model's own files and are shown in terminals and stored in models.yaml.
		info.Arch, info.Quant = label(info.Arch), label(info.Quant)
	}
	return info, err
}

// label makes text taken from a model file safe to print and store: printable characters only, at most 64.
func label(s string) string {
	out := make([]rune, 0, min(len(s), 64))
	for _, r := range s {
		if len(out) == 64 {
			break
		}
		if unicode.IsPrint(r) {
			out = append(out, r)
		}
	}
	return string(out)
}

func inspect(source string, opts InspectOptions) (*Info, error) {
	p := paths.Expand(source)
	st, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) && IsRepoID(source) {
			return inspectRepo(source)
		}
		// Name the source as the caller wrote it: the expanded path may hold values of environment variables.
		var pe *fs.PathError
		if errors.As(err, &pe) {
			return nil, fmt.Errorf("%s: %w", source, pe.Err)
		}
		return nil, err
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return inspectDir(source, abs, opts)
	}
	lower := strings.ToLower(abs)
	for _, r := range opts.Rules {
		for _, ext := range r.Extensions {
			if strings.HasSuffix(lower, strings.ToLower(ext)) {
				return &Info{Source: source, Path: abs, Ref: abs, Format: r.Format, Bytes: fileSize(abs)}, nil
			}
		}
	}
	switch {
	case strings.HasSuffix(lower, ".gguf"):
		return inspectGGUF(source, abs)
	case strings.HasSuffix(abs, ".json"):
		return inspectStrata(source, abs)
	case strings.HasSuffix(lower, ".safetensors"):
		return inspectFlareFile(source, abs)
	}
	if opts.FallbackFormat != "" {
		return &Info{Source: source, Path: abs, Ref: abs, Format: opts.FallbackFormat, Bytes: fileSize(abs)}, nil
	}
	return nil, fmt.Errorf("%s: unrecognized model file (want .gguf, a checkpoint directory, a Strata or Tundra .json config, a Hyperflare core or an org/name repo id)", source)
}

func inspectGGUF(source, path string) (*Info, error) {
	h, err := ReadGGUFHeader(path)
	if err != nil {
		return nil, err
	}
	info := &Info{Source: source, Path: path, Ref: path, Format: "gguf", Arch: h.Arch, Quant: h.FileType}
	// Split models: the first shard is what engines load; size counts all shards.
	if m := shardRe.FindStringSubmatch(path); m != nil {
		shards, _ := filepath.Glob(m[1] + "-*-of-" + m[2] + ".gguf")
		for _, s := range shards {
			info.Bytes += fileSize(s)
		}
	} else {
		info.Bytes = fileSize(path)
	}
	return info, nil
}

var shardRe = regexp.MustCompile(`^(.*)-\d{5}-of-(\d{5})\.gguf$`)

func inspectDir(source, dir string, opts InspectOptions) (*Info, error) {
	for _, r := range opts.Rules {
		for _, f := range r.Files {
			if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
				return inspectCustomDir(source, dir, r), nil
			}
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); err == nil {
		return inspectCheckpoint(source, dir, dir)
	}
	if isFlareCoreDir(dir) {
		return inspectFlareDir(source, dir)
	}
	ggufs, _ := filepath.Glob(filepath.Join(dir, "*.gguf"))
	var main []string
	for _, g := range ggufs {
		base := strings.ToLower(filepath.Base(g))
		// Vision projectors and MTP/draft heads ride along with the main model.
		if strings.Contains(base, "mmproj") || strings.Contains(base, "mtp-only") {
			continue
		}
		if m := shardRe.FindStringSubmatch(g); m != nil && !strings.HasSuffix(g, "-00001-of-"+m[2]+".gguf") {
			continue
		}
		main = append(main, g)
	}
	sort.Strings(main)
	switch len(main) {
	case 0:
		if opts.FallbackFormat != "" {
			return inspectCustomDir(source, dir, FormatRule{Format: opts.FallbackFormat, Config: []string{"config.json"}}), nil
		}
		return nil, fmt.Errorf("%s: no config.json and no .gguf model in directory", source)
	case 1:
		info, err := inspectGGUF(source, main[0])
		if info != nil {
			info.Source = source
		}
		return info, err
	}
	names := make([]string, len(main))
	for i, g := range main {
		names[i] = filepath.Base(g)
	}
	return nil, fmt.Errorf("%s: several GGUF models (%s); pass the file", source, strings.Join(names, ", "))
}

func inspectCustomDir(source, dir string, r FormatRule) *Info {
	info := &Info{Source: source, Path: dir, Ref: dir, Format: r.Format}
	configs := r.Config
	if len(configs) == 0 {
		configs = []string{"config.json"}
	}
	for _, rel := range configs {
		data, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			continue
		}
		var c hfConfig
		if json.Unmarshal(data, &c) != nil {
			continue
		}
		if len(c.Architectures) > 0 {
			info.Arch = c.Architectures[0]
		} else {
			info.Arch = c.ModelType
		}
		switch {
		case c.Quant != nil && c.Quant.Method != "":
			info.Quant = strings.ToLower(c.Quant.Method)
		case c.MLXQuant != nil:
			info.Quant = "mlx"
		}
		break
	}
	info.Bytes = customDirBytes(dir)
	return info
}

func customDirBytes(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p == dir {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || name == "venv" || name == "__pycache__" {
				return filepath.SkipDir
			}
			rel, _ := filepath.Rel(dir, p)
			if strings.Count(filepath.ToSlash(rel), "/") >= 2 {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			if st, err := d.Info(); err == nil {
				total += st.Size()
			}
		}
		return nil
	})
	return total
}

// hfConfig is the part of a Hugging Face config.json routing needs.
type hfConfig struct {
	Architectures []string `json:"architectures"`
	ModelType     string   `json:"model_type"`
	Quant         *struct {
		Method string `json:"quant_method"`
	} `json:"quantization_config"`
	// MLX checkpoints describe quantization as {"bits", "group_size"} under "quantization".
	MLXQuant *struct {
		Bits int `json:"bits"`
	} `json:"quantization"`
}

func inspectCheckpoint(source, dir, ref string) (*Info, error) {
	data, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return nil, err
	}
	var c hfConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%s/config.json: %w", dir, err)
	}
	info := &Info{Source: source, Path: dir, Ref: ref, Format: "safetensors"}
	if len(c.Architectures) > 0 {
		info.Arch = c.Architectures[0]
	} else {
		info.Arch = c.ModelType
	}
	switch {
	case c.Quant != nil && c.Quant.Method != "":
		info.Quant = strings.ToLower(c.Quant.Method)
	case c.MLXQuant != nil:
		info.Quant = "mlx"
	default:
		q, err := os.ReadFile(filepath.Join(dir, "quantize_config.json"))
		if err != nil {
			break
		}
		// AutoGPTQ checkpoints predating quantization_config.
		var qc struct {
			Method string `json:"quant_method"`
		}
		if json.Unmarshal(q, &qc) == nil && qc.Method != "" {
			info.Quant = strings.ToLower(qc.Method)
		} else {
			info.Quant = "gptq"
		}
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.safetensors"))
	if len(files) == 0 {
		bins, _ := filepath.Glob(filepath.Join(dir, "*.bin"))
		files = bins
	}
	for _, f := range files {
		info.Bytes += fileSize(f)
	}
	return info, nil
}

// HFSnapshot finds repo's snapshot of its main branch in the local Hugging Face cache: the directory and
// the commit it holds. ok is false when the repo was not downloaded.
func HFSnapshot(repo string) (dir, revision string, ok bool) {
	hub := os.Getenv("HF_HUB_CACHE")
	if hub == "" {
		hfHome := os.Getenv("HF_HOME")
		if hfHome == "" {
			hfHome = filepath.Join(paths.Home(), ".cache", "huggingface")
		}
		hub = filepath.Join(hfHome, "hub")
	}
	base := filepath.Join(hub, "models--"+strings.ReplaceAll(repo, "/", "--"))
	ref, err := os.ReadFile(filepath.Join(base, "refs", "main"))
	if err != nil {
		return "", "", false
	}
	revision = strings.TrimSpace(string(ref))
	if revision == "" || strings.ContainsAny(revision, `/\.`) {
		return "", "", false
	}
	dir = filepath.Join(base, "snapshots", revision)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "", "", false
	}
	return dir, revision, true
}

// inspectRepo resolves a Hugging Face repo id from the local HF cache when present.
func inspectRepo(repo string) (*Info, error) {
	if snap, _, ok := HFSnapshot(repo); ok {
		if _, err := os.Stat(filepath.Join(snap, "config.json")); err == nil {
			// Engines resolve the repo id against the same cache themselves.
			return inspectCheckpoint(repo, snap, repo)
		}
	}
	// Not downloaded: the engine fetches it; format is the HF default.
	return &Info{Source: repo, Ref: repo, Format: "safetensors"}, nil
}

// strataConfig is the part of a Strata strata-<model>.json routing needs. Tundra, a Strata fork, writes its
// configs in the same shape; the engine program they name (tundra, tundra-hy4, ...) tells them apart.
type strataConfig struct {
	Exe       string   `json:"exe"`
	Args      []string `json:"args"`
	Arch      string   `json:"arch"`
	ModelName string   `json:"model_name"`
}

func (c *strataConfig) tundra() bool {
	exe := strings.ToLower(c.Exe[strings.LastIndexAny(c.Exe, `/\`)+1:])
	exe = strings.TrimSuffix(exe, ".exe")
	return exe == "tundra" || strings.HasPrefix(exe, "tundra-")
}

// weightQuantRe finds the quantization in a GGUF file name, FROST (Tundra's own) included.
var weightQuantRe = regexp.MustCompile(`(?i)(?:^|[-_.])(FROST\d(?:\.\d)?|I?Q\d(?:_[0-9A-Z]+)*|MXFP\d|BF16|F16)(?:$|[-_.])`)

// weightsQuant is the quantization of the main weights: those of the first GGUF argument, which is the
// model in every config Tundra writes (drafters, projectors and n-gram tables follow it).
func (c *strataConfig) weightsQuant() string {
	for _, arg := range c.Args {
		if !strings.HasSuffix(strings.ToLower(arg), ".gguf") {
			continue
		}
		name := arg[strings.LastIndexAny(arg, `/\`)+1:]
		if m := weightQuantRe.FindStringSubmatch(name[:len(name)-len(".gguf")]); m != nil {
			return strings.ToUpper(m[1])
		}
		return ""
	}
	return ""
}

func inspectStrata(source, path string) (*Info, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c strataConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	if c.Exe == "" || len(c.Args) == 0 {
		return nil, fmt.Errorf("%s: JSON is not a Strata or Tundra config (no exe/args)", source)
	}
	if c.tundra() {
		arch := c.Arch
		if arch == "" {
			arch = c.ModelName
		}
		return &Info{Source: source, Path: path, Ref: path, Format: "tundra-config", Arch: arch, Quant: c.weightsQuant()}, nil
	}
	info := &Info{Source: source, Path: path, Ref: path, Format: "strata-config", Arch: "qwen3.8-flash-next"}
	if i := strings.LastIndex(c.ModelName, "-"); i > 0 {
		info.Quant = strings.ToUpper(c.ModelName[i+1:])
	}
	return info, nil
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return st.Size()
}
