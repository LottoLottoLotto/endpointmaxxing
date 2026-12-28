package model

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// TTBundleSummary holds the routing and placement metadata emx extracts from a
// Tenstorrent bundle directory (tt-bundle.yaml, tt-bundle.json, or tt_kernel_manifest.json).
type TTBundleSummary struct {
	Name           string
	Kind           string // "baremetal", "ttnn-v6", "container"
	Arch           string // "blackhole", "wormhole_b0", ...
	Topology       string // "p300x2", "p150", ...
	Devices        int
	MaxModelLen    int
	WeightsRepo    string
	DefaultProfile string
	Bytes          int64
	ManifestFile   string
}

type ttBundleYAMLFile struct {
	Spec           string `yaml:"spec" json:"spec"`
	Name           string `yaml:"name" json:"name"`
	Kind           string `yaml:"kind" json:"kind"`
	Arch           string `yaml:"arch" json:"arch"`
	Devices        int    `yaml:"devices" json:"devices"`
	Topology       string `yaml:"topology" json:"topology"`
	DefaultProfile string `yaml:"default_profile" json:"default_profile"`
	Weights        struct {
		RepoID string `yaml:"repo_id" json:"repo_id"`
	} `yaml:"weights" json:"weights"`
	Runtime struct {
		Binary string `yaml:"binary" json:"binary"`
	} `yaml:"runtime" json:"runtime"`
	Profiles map[string]struct {
		Bytes int64 `yaml:"bytes" json:"bytes"`
	} `yaml:"profiles" json:"profiles"`
}

type ttKernelManifestFile struct {
	SchemaVersion  string `json:"schema_version"`
	Name           string `json:"name"`
	TTMetalVersion string `json:"tt_metal_version"`
	Arch           string `json:"arch"`
	DeviceCount    int    `json:"device_count"`
	Weights        struct {
		RepoID string `json:"repo_id"`
	} `json:"weights"`
	Mesh struct {
		Devices  int    `json:"devices"`
		Topology string `json:"topology"`
	} `json:"mesh"`
	Resources struct {
		MaxModelLen        int `json:"max_model_len"`
		TTAdditionalConfig struct {
			WeightProfiles map[string]struct {
				ConvertedTotalBytes int64 `json:"converted_total_bytes"`
			} `json:"weight_profiles"`
		} `json:"tt_additional_config"`
	} `json:"resources"`
	Deps *struct {
		Kind string `json:"kind"`
	} `json:"deps"`
	Container   any `json:"container"`
	TTBaremetal *struct {
		Binary string `json:"binary"`
	} `json:"tt_baremetal"`
}

// IsTTBundleDir reports whether dir holds a recognized Tenstorrent bundle manifest.
func IsTTBundleDir(dir string) bool {
	for _, name := range []string{"tt-bundle.yaml", "tt-bundle.json", "tt_kernel_manifest.json"} {
		if st, err := os.Stat(filepath.Join(dir, name)); err == nil && st.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// ValidateBundleRelativePath rejects empty, absolute, parent-escaping (..), or
// symlink-escaping paths referenced inside a bundle directory.
func ValidateBundleRelativePath(dir, rel string) (string, error) {
	if rel == "" {
		return "", fmt.Errorf("empty bundle path")
	}
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("bundle path %q must be relative to bundle directory", rel)
	}
	clean := filepath.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("bundle path %q escapes bundle directory", rel)
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	resolvedDir, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		resolvedDir = absDir
	}
	target := filepath.Join(absDir, clean)
	if _, err := os.Lstat(target); err == nil {
		resolvedTarget, rerr := filepath.EvalSymlinks(target)
		if rerr != nil {
			return "", fmt.Errorf("bundle path %q: %w", rel, rerr)
		}
		if resolvedTarget != resolvedDir && !strings.HasPrefix(resolvedTarget, resolvedDir+string(filepath.Separator)) {
			return "", fmt.Errorf("bundle path %q resolves outside bundle directory", rel)
		}
	}
	return target, nil
}

// InspectTTBundle parses a Tenstorrent bundle directory's manifest and verifies
// that local entrypoints (run.sh, install.sh, relative binary) do not escape dir.
func InspectTTBundle(dir string) (*TTBundleSummary, error) {
	// Refuse symlinked run.sh or install.sh escaping the bundle root.
	for _, script := range []string{"run.sh", "install.sh"} {
		if _, err := os.Lstat(filepath.Join(dir, script)); err == nil {
			if _, err := ValidateBundleRelativePath(dir, script); err != nil {
				return nil, err
			}
		}
	}

	for _, name := range []string{"tt-bundle.yaml", "tt-bundle.json"} {
		p := filepath.Join(dir, name)
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var b ttBundleYAMLFile
		if err := yaml.Unmarshal(data, &b); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		if b.Spec != "" && b.Spec != "ttx.bundle/v1" {
			return nil, fmt.Errorf("%s: unsupported spec %q (want ttx.bundle/v1)", p, b.Spec)
		}
		if b.Runtime.Binary != "" && (strings.Contains(b.Runtime.Binary, "/") || strings.Contains(b.Runtime.Binary, string(filepath.Separator))) {
			if _, err := ValidateBundleRelativePath(dir, b.Runtime.Binary); err != nil {
				return nil, fmt.Errorf("%s: runtime.binary: %w", p, err)
			}
		}
		kind := strings.ToLower(strings.TrimSpace(b.Kind))
		if kind == "" {
			kind = "baremetal"
		}
		devices := b.Devices
		if devices <= 0 {
			devices = 1
		}
		var bytes int64
		if prof, ok := b.Profiles[b.DefaultProfile]; ok && prof.Bytes > 0 {
			bytes = prof.Bytes
		} else {
			for _, prof := range b.Profiles {
				if prof.Bytes > bytes {
					bytes = prof.Bytes
				}
			}
		}
		return &TTBundleSummary{
			Name:           b.Name,
			Kind:           kind,
			Arch:           strings.ToLower(strings.TrimSpace(b.Arch)),
			Topology:       strings.TrimSpace(b.Topology),
			Devices:        devices,
			WeightsRepo:    strings.TrimSpace(b.Weights.RepoID),
			DefaultProfile: strings.TrimSpace(b.DefaultProfile),
			Bytes:          bytes,
			ManifestFile:   name,
		}, nil
	}

	p := filepath.Join(dir, "tt_kernel_manifest.json")
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("%s: no tt-bundle.yaml or tt_kernel_manifest.json", dir)
	}
	var km ttKernelManifestFile
	if err := json.Unmarshal(data, &km); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	switch km.SchemaVersion {
	case "5", "5.1", "6":
	default:
		return nil, fmt.Errorf("%s: unsupported tt_kernel_manifest schema_version %q (want 5, 5.1, or 6)", p, km.SchemaVersion)
	}
	if km.TTBaremetal != nil && km.TTBaremetal.Binary != "" && strings.Contains(km.TTBaremetal.Binary, "/") {
		if _, err := ValidateBundleRelativePath(dir, km.TTBaremetal.Binary); err != nil {
			return nil, fmt.Errorf("%s: tt_baremetal.binary: %w", p, err)
		}
	}
	devices := km.DeviceCount
	if devices <= 0 {
		devices = km.Mesh.Devices
	}
	if devices <= 0 {
		devices = 1
	}
	kind := "ttnn-v6"
	switch {
	case km.TTBaremetal != nil || strings.Contains(strings.ToLower(km.TTMetalVersion), "bare-metal") || strings.Contains(strings.ToLower(km.TTMetalVersion), "baremetal"):
		kind = "baremetal"
	case km.Container != nil:
		kind = "container"
	case km.SchemaVersion == "5" || km.SchemaVersion == "5.1":
		kind = "container"
	}
	var bytes int64
	if def, ok := km.Resources.TTAdditionalConfig.WeightProfiles["performance_default"]; ok && def.ConvertedTotalBytes > 0 {
		bytes = def.ConvertedTotalBytes
	} else {
		for _, wp := range km.Resources.TTAdditionalConfig.WeightProfiles {
			if wp.ConvertedTotalBytes > bytes {
				bytes = wp.ConvertedTotalBytes
			}
		}
	}
	return &TTBundleSummary{
		Name:         km.Name,
		Kind:         kind,
		Arch:         strings.ToLower(strings.TrimSpace(km.Arch)),
		Topology:     strings.TrimSpace(km.Mesh.Topology),
		Devices:      devices,
		MaxModelLen:  km.Resources.MaxModelLen,
		WeightsRepo:  strings.TrimSpace(km.Weights.RepoID),
		Bytes:        bytes,
		ManifestFile: "tt_kernel_manifest.json",
	}, nil
}

func inspectTTBundle(source, dir string) (*Info, error) {
	b, err := InspectTTBundle(dir)
	if err != nil {
		return nil, err
	}
	arch := b.Arch
	if arch == "" {
		arch = "tenstorrent"
	}
	if b.Topology != "" {
		arch = arch + "-" + strings.ToLower(b.Topology)
	}
	bytes := b.Bytes
	if bytes == 0 {
		if st, serr := os.Stat(dir); serr == nil {
			bytes = pathBytes(dir, st)
		}
	}
	return &Info{
		Source: source,
		Path:   dir,
		Ref:    dir,
		Format: "tt-bundle",
		Arch:   arch,
		Quant:  b.Kind,
		Bytes:  bytes,
	}, nil
}
