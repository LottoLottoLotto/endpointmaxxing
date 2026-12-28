// Package ttbundle implements Tenstorrent bare-metal and ttnn bundle discovery,
// manifest validation, Hugging Face / local pulling, scaffolding, and execution.
package ttbundle

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/model"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/tenstorrent"
	"gopkg.in/yaml.v3"
)

// BundleSpecVersion is the schema identifier for tt-bundle.yaml manifests.
const BundleSpecVersion = "ttx.bundle/v1"

// WeightsSpec names the upstream model weights (never redistributed in bundles).
type WeightsSpec struct {
	RepoID    string   `yaml:"repo_id,omitempty" json:"repo_id,omitempty"`
	Revision  string   `yaml:"revision,omitempty" json:"revision,omitempty"`
	Auxiliary []string `yaml:"auxiliary,omitempty" json:"auxiliary,omitempty"`
}

// SourceBuildSpec describes how to compile a bare-metal engine locally from source.
type SourceBuildSpec struct {
	Repo     string   `yaml:"repo,omitempty" json:"repo,omitempty"`
	Ref      string   `yaml:"ref,omitempty" json:"ref,omitempty"`
	Build    []string `yaml:"build,omitempty" json:"build,omitempty"`
	Artifact string   `yaml:"artifact,omitempty" json:"artifact,omitempty"`
}

// RuntimeSpec locates or fetches the bare-metal executable or container image.
type RuntimeSpec struct {
	Binary string           `yaml:"binary,omitempty" json:"binary,omitempty"`
	URL    string           `yaml:"url,omitempty" json:"url,omitempty"`
	SHA256 string           `yaml:"sha256,omitempty" json:"sha256,omitempty"`
	Image  string           `yaml:"image,omitempty" json:"image,omitempty"` // for v5.1 container bundles
	Source *SourceBuildSpec `yaml:"source,omitempty" json:"source,omitempty"`
}

// PrepareSpec defines a one-time or resumable weight conversion/packing step.
type PrepareSpec struct {
	Marker  string   `yaml:"marker,omitempty" json:"marker,omitempty"`
	Command []string `yaml:"command,omitempty" json:"command,omitempty"`
}

// ProfileSpec describes a selectable quantization or runtime profile (e.g. performance vs lossless).
type ProfileSpec struct {
	Description string            `yaml:"description,omitempty" json:"description,omitempty"`
	Args        []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env         map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	Bytes       int64             `yaml:"bytes,omitempty" json:"bytes,omitempty"`
}

// ServeSpec defines how a bare-metal bundle starts its OpenAI-compatible server.
type ServeSpec struct {
	Command    []string          `yaml:"command,omitempty" json:"command,omitempty"`
	Env        map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	HealthPath string            `yaml:"health_path,omitempty" json:"health_path,omitempty"`
	CtxFlag    string            `yaml:"ctx_flag,omitempty" json:"ctx_flag,omitempty"`
	UsersFlag  string            `yaml:"users_flag,omitempty" json:"users_flag,omitempty"`
}

// Manifest is the normalized view of either tt-bundle.yaml or tt_kernel_manifest.json.
type Manifest struct {
	Spec           string                 `yaml:"spec" json:"spec"`
	Name           string                 `yaml:"name" json:"name"`
	Description    string                 `yaml:"description,omitempty" json:"description,omitempty"`
	Homepage       string                 `yaml:"homepage,omitempty" json:"homepage,omitempty"`
	Kind           string                 `yaml:"kind" json:"kind"` // baremetal | ttnn-v6 | container
	Arch           string                 `yaml:"arch,omitempty" json:"arch,omitempty"`
	Devices        int                    `yaml:"devices" json:"devices"`
	Topology       string                 `yaml:"topology,omitempty" json:"topology,omitempty"`
	MinKMD         string                 `yaml:"min_kmd,omitempty" json:"min_kmd,omitempty"`
	MinRAMGiB      int                    `yaml:"min_ram_gib,omitempty" json:"min_ram_gib,omitempty"`
	MinDiskGiB     int                    `yaml:"min_disk_gib,omitempty" json:"min_disk_gib,omitempty"`
	MaxModelLen    int                    `yaml:"max_model_len,omitempty" json:"max_model_len,omitempty"`
	MaxNumSeqs     int                    `yaml:"max_num_seqs,omitempty" json:"max_num_seqs,omitempty"`
	Vision         *bool                  `yaml:"vision,omitempty" json:"vision,omitempty"`
	Weights        WeightsSpec            `yaml:"weights,omitempty" json:"weights,omitempty"`
	Runtime        RuntimeSpec            `yaml:"runtime,omitempty" json:"runtime,omitempty"`
	Prepare        *PrepareSpec           `yaml:"prepare,omitempty" json:"prepare,omitempty"`
	Profiles       map[string]ProfileSpec `yaml:"profiles,omitempty" json:"profiles,omitempty"`
	DefaultProfile string                 `yaml:"default_profile,omitempty" json:"default_profile,omitempty"`
	Serve          ServeSpec              `yaml:"serve,omitempty" json:"serve,omitempty"`
	Env            map[string]string      `yaml:"env,omitempty" json:"env,omitempty"`

	// Dir and ManifestFile are populated by LoadDir.
	Dir          string `yaml:"-" json:"dir,omitempty"`
	ManifestFile string `yaml:"-" json:"manifest_file,omitempty"`
}

// LoadDir parses tt-bundle.yaml, tt-bundle.json, or tt_kernel_manifest.json from dir.
func LoadDir(dir string) (*Manifest, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for _, fname := range []string{"tt-bundle.yaml", "tt-bundle.json"} {
		p := filepath.Join(abs, fname)
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var m Manifest
		if err := yaml.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		m.Dir, m.ManifestFile = abs, fname
		normalizeManifest(&m)
		return &m, nil
	}
	kmPath := filepath.Join(abs, "tt_kernel_manifest.json")
	data, err := os.ReadFile(kmPath)
	if err != nil {
		return nil, fmt.Errorf("%s: no tt-bundle.yaml, tt-bundle.json, or tt_kernel_manifest.json found", abs)
	}
	m, err := parseKernelManifest(data, kmPath)
	if err != nil {
		return nil, err
	}
	m.Dir, m.ManifestFile = abs, "tt_kernel_manifest.json"
	normalizeManifest(m)
	return m, nil
}

type rawKernelManifest struct {
	SchemaVersion  string            `json:"schema_version"`
	Name           string            `json:"name"`
	TTMetalVersion string            `json:"tt_metal_version"`
	Arch           string            `json:"arch"`
	DeviceCount    int               `json:"device_count"`
	Env            map[string]string `json:"env"`
	Weights        struct {
		RepoID   string `json:"repo_id"`
		Revision string `json:"revision"`
	} `json:"weights"`
	AuxiliaryWeights []struct {
		RepoID string `json:"repo_id"`
	} `json:"auxiliary_weights"`
	Mesh *struct {
		Devices  int    `json:"devices"`
		Topology string `json:"topology"`
	} `json:"mesh"`
	Resources *struct {
		MaxModelLen        int `json:"max_model_len"`
		TTAdditionalConfig struct {
			WeightProfiles map[string]struct {
				Description         string `json:"description"`
				ConvertedTotalBytes int64  `json:"converted_total_bytes"`
			} `json:"weight_profiles"`
		} `json:"tt_additional_config"`
	} `json:"resources"`
	Container *struct {
		Image json.RawMessage `json:"image"`
		Serve *struct {
			MeshDevice string            `json:"mesh_device"`
			Args       []string          `json:"args"`
			Env        map[string]string `json:"env"`
		} `json:"serve"`
	} `json:"container"`
	TTBaremetal *struct {
		MinKMD     string       `json:"min_kmd"`
		MinRAMGiB  int          `json:"min_ram_gib"`
		MinDiskGiB int          `json:"min_disk_gib"`
		Runtime    RuntimeSpec  `json:"runtime"`
		Prepare    *PrepareSpec `json:"prepare"`
		Serve      ServeSpec    `json:"serve"`
	} `json:"tt_baremetal"`
}

func parseKernelManifest(data []byte, path string) (*Manifest, error) {
	var km rawKernelManifest
	if err := json.Unmarshal(data, &km); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	switch km.SchemaVersion {
	case "5", "5.1", "6":
	default:
		return nil, fmt.Errorf("%s: unsupported tt_kernel_manifest schema_version %q (want 5, 5.1, or 6)", path, km.SchemaVersion)
	}
	devices := km.DeviceCount
	topo := ""
	if km.Mesh != nil {
		if devices <= 0 {
			devices = km.Mesh.Devices
		}
		topo = km.Mesh.Topology
	}
	maxModelLen := 0
	if km.Resources != nil {
		maxModelLen = km.Resources.MaxModelLen
	}
	kind := "ttnn-v6"
	switch {
	case km.TTBaremetal != nil || strings.Contains(strings.ToLower(km.TTMetalVersion), "bare-metal") || strings.Contains(strings.ToLower(km.TTMetalVersion), "baremetal"):
		kind = "baremetal"
	case km.Container != nil || km.SchemaVersion == "5" || km.SchemaVersion == "5.1":
		kind = "container"
	}
	var aux []string
	for _, a := range km.AuxiliaryWeights {
		if a.RepoID != "" {
			aux = append(aux, a.RepoID)
		}
	}
	envCopy := map[string]string{}
	for k, v := range km.Env {
		envCopy[k] = v
	}
	m := &Manifest{
		Spec:        "tt-kernel-manifest/v" + km.SchemaVersion,
		Name:        km.Name,
		Kind:        kind,
		Arch:        km.Arch,
		Devices:     devices,
		Topology:    topo,
		MaxModelLen: maxModelLen,
		Weights: WeightsSpec{
			RepoID:    km.Weights.RepoID,
			Revision:  km.Weights.Revision,
			Auxiliary: aux,
		},
		Env: envCopy,
	}
	if km.Container != nil {
		if img := parseContainerImage(km.Container.Image); img != "" {
			m.Runtime.Image = img
		}
		if km.Container.Serve != nil {
			if m.Topology == "" && km.Container.Serve.MeshDevice != "" {
				m.Topology = km.Container.Serve.MeshDevice
			}
			for k, v := range km.Container.Serve.Env {
				m.Env[k] = v
			}
		}
	}
	if km.TTBaremetal != nil {
		m.MinKMD = km.TTBaremetal.MinKMD
		m.MinRAMGiB = km.TTBaremetal.MinRAMGiB
		m.MinDiskGiB = km.TTBaremetal.MinDiskGiB
		m.Runtime = km.TTBaremetal.Runtime
		m.Prepare = km.TTBaremetal.Prepare
		m.Serve = km.TTBaremetal.Serve
	}
	if km.Resources != nil && len(km.Resources.TTAdditionalConfig.WeightProfiles) > 0 {
		m.Profiles = map[string]ProfileSpec{}
		for k, wp := range km.Resources.TTAdditionalConfig.WeightProfiles {
			name := k
			mode := k
			switch k {
			case "performance_default":
				name = "performance"
				mode = "performance"
				m.DefaultProfile = "performance"
			case "accuracy_mode":
				name = "lossless"
				mode = "accuracy"
			}
			m.Profiles[name] = ProfileSpec{
				Description: wp.Description,
				Args:        []string{"--mode", mode},
				Bytes:       wp.ConvertedTotalBytes,
			}
		}
	}
	return m, nil
}

func parseContainerImage(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && s != "" {
		return s
	}
	var obj struct {
		Tag        string `json:"tag"`
		Repository string `json:"repository"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		if obj.Tag != "" {
			return obj.Tag
		}
		return obj.Repository
	}
	return ""
}

func normalizeManifest(m *Manifest) {
	m.Kind = strings.ToLower(strings.TrimSpace(m.Kind))
	if m.Kind == "" {
		m.Kind = "baremetal"
	}
	m.Arch = strings.ToLower(strings.TrimSpace(m.Arch))
	if m.Devices <= 0 {
		m.Devices = 1
	}
	if m.Serve.HealthPath == "" {
		m.Serve.HealthPath = "/health"
	}
	if m.DefaultProfile == "" && len(m.Profiles) > 0 {
		if _, ok := m.Profiles["performance"]; ok {
			m.DefaultProfile = "performance"
		} else {
			keys := make([]string, 0, len(m.Profiles))
			for k := range m.Profiles {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			m.DefaultProfile = keys[0]
		}
	}
}

// Validate checks manifest fields, path-safety invariants, and remote binary hashes.
func Validate(dir string) (*Manifest, []string, error) {
	m, err := LoadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var warns []string
	if m.ManifestFile != "tt_kernel_manifest.json" && m.Spec != "" && m.Spec != BundleSpecVersion {
		return nil, nil, fmt.Errorf("unsupported spec %q (want %s)", m.Spec, BundleSpecVersion)
	}
	if strings.TrimSpace(m.Name) == "" {
		return nil, nil, fmt.Errorf("manifest name is required")
	}
	switch m.Kind {
	case "baremetal", "ttnn-v6", "container":
	default:
		return nil, nil, fmt.Errorf("unsupported kind %q (want baremetal, ttnn-v6, or container)", m.Kind)
	}
	if m.Runtime.URL != "" && strings.TrimSpace(m.Runtime.SHA256) == "" {
		return nil, nil, fmt.Errorf("runtime.sha256 is required whenever runtime.url is set")
	}
	if m.Runtime.Binary != "" && (strings.Contains(m.Runtime.Binary, "/") || strings.Contains(m.Runtime.Binary, string(filepath.Separator))) {
		if _, err := model.ValidateBundleRelativePath(m.Dir, m.Runtime.Binary); err != nil {
			return nil, nil, fmt.Errorf("runtime.binary: %w", err)
		}
	}
	for _, script := range []string{"run.sh", "install.sh"} {
		if _, err := os.Lstat(filepath.Join(m.Dir, script)); err == nil {
			if _, err := model.ValidateBundleRelativePath(m.Dir, script); err != nil {
				return nil, nil, err
			}
		}
	}
	if m.Prepare != nil && m.Prepare.Marker != "" {
		if _, err := model.ValidateBundleRelativePath(m.Dir, m.Prepare.Marker); err != nil {
			return nil, nil, fmt.Errorf("prepare.marker: %w", err)
		}
	}
	hasRunSh := fileExists(filepath.Join(m.Dir, "run.sh"))
	if len(m.Serve.Command) == 0 && !hasRunSh && m.Runtime.Image == "" {
		warns = append(warns, "bundle has no serve.command, run.sh, or container image yet")
	}
	if m.Kind == "baremetal" && m.Runtime.Binary != "" && strings.Contains(m.Runtime.Binary, "/") {
		if !fileExists(filepath.Join(m.Dir, m.Runtime.Binary)) {
			if m.Runtime.URL != "" || m.Runtime.Source != nil {
				warns = append(warns, fmt.Sprintf("binary %s not built/fetched yet (will fetch or build on pull)", m.Runtime.Binary))
			} else {
				warns = append(warns, fmt.Sprintf("binary %s does not exist in bundle yet", m.Runtime.Binary))
			}
		}
	}
	return m, warns, nil
}

// Compatible checks whether this bundle can run on host.
func (m *Manifest) Compatible(host tenstorrent.HostReport) (bool, []string) {
	var reasons []string
	if host.ChipCount == 0 {
		reasons = append(reasons, "no Tenstorrent chips detected")
	} else {
		if m.Devices > host.ChipCount {
			reasons = append(reasons, fmt.Sprintf("needs %d chips (host has %d)", m.Devices, host.ChipCount))
		}
		if m.Arch != "" && host.Arch != "" && host.Arch != "unknown" && !archMatches(m.Arch, host.Arch) {
			reasons = append(reasons, fmt.Sprintf("needs %s (host is %s)", m.Arch, host.Arch))
		}
	}
	if m.MinKMD != "" && host.KMDVersion != "" && !tenstorrent.VersionAtLeast(host.KMDVersion, m.MinKMD) {
		reasons = append(reasons, fmt.Sprintf("needs tt-kmd >= %s (host has %s)", m.MinKMD, host.KMDVersion))
	}
	if m.MinRAMGiB > 0 && host.HostRAMTotalGiB > 0 && host.HostRAMTotalGiB < float64(m.MinRAMGiB)*0.92 {
		reasons = append(reasons, fmt.Sprintf("needs ~%d GiB host RAM (host has %.0f GiB)", m.MinRAMGiB, host.HostRAMTotalGiB))
	}
	if m.MinDiskGiB > 0 && host.DataFreeGiB > 0 && host.DataFreeGiB < float64(m.MinDiskGiB) {
		reasons = append(reasons, fmt.Sprintf("needs %d GiB free disk (%.0f GiB free)", m.MinDiskGiB, host.DataFreeGiB))
	}
	return len(reasons) == 0, reasons
}

func archMatches(want, have string) bool {
	w := strings.ToLower(strings.TrimSpace(want))
	h := strings.ToLower(strings.TrimSpace(have))
	if w == h {
		return true
	}
	if strings.HasPrefix(w, "wormhole") && strings.HasPrefix(h, "wormhole") {
		return true
	}
	if strings.HasPrefix(w, "blackhole") && strings.HasPrefix(h, "blackhole") {
		return true
	}
	return false
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
