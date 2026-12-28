package ttbundle

import "strings"

// CatalogEntry describes a curated, verified Tenstorrent bare-metal or ttnn bundle.
type CatalogEntry struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Author      string   `json:"author"`
	Kind        string   `json:"kind"` // baremetal | ttnn-v6
	Arch        string   `json:"arch"`
	Devices     int      `json:"devices"`
	Topology    string   `json:"topology"`
	MinKMD      string   `json:"min_kmd,omitempty"`
	MinRAMGiB   int      `json:"min_ram_gib,omitempty"`
	MinDiskGiB  int      `json:"min_disk_gib,omitempty"`
	HFRepo      string   `json:"hf_repo"`
	WeightsRepo string   `json:"weights_repo"`
	Headline    string   `json:"headline"`
	Status      string   `json:"status"` // release | experimental
	Tags        []string `json:"tags,omitempty"`
	// Overlay is merged when pulling from a HF repo that doesn't yet include a tt-bundle.yaml.
	Overlay *Manifest `json:"-"`
}

// ManifestView converts a catalog entry into a Manifest for compatibility checks.
func (c CatalogEntry) ManifestView() *Manifest {
	m := &Manifest{
		Spec:       BundleSpecVersion,
		Name:       c.ID,
		Kind:       c.Kind,
		Arch:       c.Arch,
		Devices:    c.Devices,
		Topology:   c.Topology,
		MinKMD:     c.MinKMD,
		MinRAMGiB:  c.MinRAMGiB,
		MinDiskGiB: c.MinDiskGiB,
		Weights:    WeightsSpec{RepoID: c.WeightsRepo},
	}
	if c.Overlay != nil {
		m.Runtime = c.Overlay.Runtime
		m.Serve = c.Overlay.Serve
		m.Prepare = c.Overlay.Prepare
		m.Profiles = c.Overlay.Profiles
		m.DefaultProfile = c.Overlay.DefaultProfile
	}
	return m
}

// Catalog returns the built-in curated index of QuietBox 2 and P150 builds.
// Users can also pull ANY third-party Hugging Face repo (`ttx pull org/repo`)
// or local bundle directory (`ttx pull ./my-bundle`) without it being listed here.
func Catalog() []CatalogEntry {
	return []CatalogEntry{
		{
			ID:          "nemochonk-nano-95b",
			Title:       "NemoChonk-Nano-95B (MTP-3 Bare-Metal)",
			Author:      "Lottolabs",
			Kind:        "baremetal",
			Arch:        "blackhole",
			Devices:     4,
			Topology:    "p300x2",
			MinKMD:      "2.11.0",
			MinRAMGiB:   48,
			MinDiskGiB:  70,
			HFRepo:      "Lottolabs/NemoChonk-Nano-95B-A7B-Preview-TT-Mixed-BFP4-BFP8-QB2-tt-model",
			WeightsRepo: "mistralai/NemoChonk-Nano-95B-A7B-Preview",
			Headline:    "301.6 t/s B=1 MTP-3 | 1,520 t/s B=8 | 14,042 t/s 4K prefill",
			Status:      "release",
			Tags:        []string{"qb2", "blackhole", "baremetal", "mistral", "mtp3", "verified"},
			Overlay: &Manifest{
				Spec:           BundleSpecVersion,
				Name:           "nemochonk-nano-95b",
				Description:    "NemoChonk-Nano-95B bare-metal 5-RISC Blackhole engine (v3.1.0)",
				Homepage:       "https://github.com/LottoLottoLotto/qb2-baremetal",
				Kind:           "baremetal",
				Arch:           "blackhole",
				Devices:        4,
				Topology:       "p300x2",
				MinKMD:         "2.11.0",
				MinRAMGiB:      48,
				MinDiskGiB:     70,
				MaxModelLen:    1048576,
				Weights:        WeightsSpec{RepoID: "mistralai/NemoChonk-Nano-95B-A7B-Preview", Revision: "001e8a39c5a0559a4da5683056bcc5547f0a2a18"},
				DefaultProfile: "performance",
				Runtime: RuntimeSpec{
					Binary: "runtime/tt-lab",
					Source: &SourceBuildSpec{
						Repo:     "https://github.com/LottoLottoLotto/qb2-baremetal.git",
						Ref:      "v3.1.0-nemochonk-nano-95b",
						Build:    []string{"python3", "make.py", "_out/tt-lab"},
						Artifact: "_out/tt-lab",
					},
				},
				Profiles: map[string]ProfileSpec{
					"performance": {Description: "Mixed BFP4 MoE + BFP8 dense/GDP/DSA + MTP-3 (25.9 GiB/chip)", Args: []string{"--mode", "performance"}, Bytes: 60960858112},
					"lossless":    {Description: "All-BFP8 lossless backbone + MTP-BFP8", Args: []string{"--mode", "accuracy"}, Bytes: 107215638528},
				},
			},
		},
		{
			ID:          "ling-3.3-flash",
			Title:       "Ling-3.3-Flash-564B + DSpark (Bare-Metal Hybrid)",
			Author:      "Lottolabs",
			Kind:        "baremetal",
			Arch:        "blackhole",
			Devices:     4,
			Topology:    "p300x2",
			MinKMD:      "2.11.0",
			MinRAMGiB:   220,
			MinDiskGiB:  260,
			HFRepo:      "Lottolabs/Ling-3.3-Flash-TT-Baremetal-QB2-Experimental",
			WeightsRepo: "inclusionAI/Ling-3.3-flash",
			Headline:    "564B KDA+CSA+512E MoE + 3L DSpark | 495.8 us 157K TP4 LM Head",
			Status:      "experimental",
			Tags:        []string{"qb2", "blackhole", "baremetal", "ling", "dspark", "ddr5-hybrid"},
			Overlay: &Manifest{
				Spec:        BundleSpecVersion,
				Name:        "ling-3.3-flash",
				Description: "Ling-3.3-Flash 564B + DSpark bare-metal 5-RISC Blackhole engine",
				Homepage:    "https://github.com/LottoLottoLotto/qb2-baremetal",
				Kind:        "baremetal",
				Arch:        "blackhole",
				Devices:     4,
				Topology:    "p300x2",
				MinKMD:      "2.11.0",
				MinRAMGiB:   220,
				MinDiskGiB:  260,
				Weights:     WeightsSpec{RepoID: "inclusionAI/Ling-3.3-flash", Auxiliary: []string{"inclusionAI/Ling-3.3-flash-dspark"}},
				Runtime: RuntimeSpec{
					Binary: "runtime/ling-serve",
					Source: &SourceBuildSpec{
						Repo:     "https://github.com/LottoLottoLotto/qb2-baremetal.git",
						Ref:      "main",
						Build:    []string{"python3", "make.py", "_out/ling-serve"},
						Artifact: "_out/ling-serve",
					},
				},
				Serve: ServeSpec{
					Command:    []string{"{bin}", "--packed-dir", "{cache_dir}", "--host", "{host}", "--port", "{port}", "--model-id", "{name}"},
					HealthPath: "/health",
				},
			},
		},
		{
			ID:          "deepseek-v4.1-flash",
			Title:       "DeepSeek-V4.1-Flash-671B (Bare-Metal Hybrid)",
			Author:      "Lottolabs",
			Kind:        "baremetal",
			Arch:        "blackhole",
			Devices:     4,
			Topology:    "p300x2",
			MinKMD:      "2.11.0",
			MinRAMGiB:   220,
			MinDiskGiB:  260,
			HFRepo:      "Lottolabs/DeepSeek-V4.1-Flash-TT-Baremetal-QB2-Experimental",
			WeightsRepo: "deepseek-ai/DeepSeek-V4.1-Flash-1214",
			Headline:    "45.4 t/s turbo spec | 19.3 t/s lossless spec | 403 t/s prefill",
			Status:      "experimental",
			Tags:        []string{"qb2", "blackhole", "baremetal", "deepseek", "engram", "ddr5-hybrid"},
			Overlay: &Manifest{
				Spec:        BundleSpecVersion,
				Name:        "deepseek-v4.1-flash",
				Description: "DeepSeek-V4.1-Flash-671B Stage-35 bare-metal Blackhole engine",
				Homepage:    "https://github.com/LottoLottoLotto/qb2-baremetal",
				Kind:        "baremetal",
				Arch:        "blackhole",
				Devices:     4,
				Topology:    "p300x2",
				MinKMD:      "2.11.0",
				MinRAMGiB:   220,
				MinDiskGiB:  260,
				Weights:     WeightsSpec{RepoID: "deepseek-ai/DeepSeek-V4.1-Flash-1214"},
				Runtime: RuntimeSpec{
					Binary: "runtime/test-ds-stage5-spec",
					Source: &SourceBuildSpec{
						Repo:     "https://github.com/LottoLottoLotto/qb2-baremetal.git",
						Ref:      "v0.35.0-exp-deepseek-v4.1-flash",
						Build:    []string{"python3", "make.py", "_out/libds_regen.so", "_out/test-ds-stage5-spec"},
						Artifact: "_out/test-ds-stage5-spec",
					},
				},
			},
		},
		{
			ID:          "glimmer-1.5-30b",
			Title:       "Muse-Glimmer-1.5-30B (TT-Metal DFlash2 Spec)",
			Author:      "Lottolabs",
			Kind:        "ttnn-v6",
			Arch:        "blackhole",
			Devices:     4,
			Topology:    "p300x2",
			MinKMD:      "2.11.0",
			MinRAMGiB:   64,
			MinDiskGiB:  80,
			HFRepo:      "Lottolabs/Muse-Glimmer-1.5-30B-TT-QB2-Experimental",
			WeightsRepo: "meta-models/Muse-Glimmer-1.5-30B",
			Headline:    "85.6 t/s lossless greedy | 96.0 t/s scaled-BFP4 (DFlash2)",
			Status:      "experimental",
			Tags:        []string{"qb2", "blackhole", "ttnn", "glimmer", "dflash2"},
			Overlay: &Manifest{
				Spec:        BundleSpecVersion,
				Name:        "glimmer-1.5-30b",
				Description: "Muse-Glimmer-1.5-30B custom TT-Metal DFlash2 speculative server",
				Homepage:    "https://github.com/LottoLottoLotto/qb2-baremetal",
				Kind:        "ttnn-v6",
				Arch:        "blackhole",
				Devices:     4,
				Topology:    "p300x2",
				MinKMD:      "2.11.0",
				MinRAMGiB:   64,
				MinDiskGiB:  80,
				Weights:     WeightsSpec{RepoID: "meta-models/Muse-Glimmer-1.5-30B"},
				Serve: ServeSpec{
					Command:    []string{"bash", "./server/start_server.sh"},
					HealthPath: "/health",
				},
			},
		},
		{
			ID:          "qwen4-35b-a3b-p150",
			Title:       "Qwen4-35B-A3B (Single-Chip P150 TT-NN v5.1)",
			Author:      "Lottolabs",
			Kind:        "container",
			Arch:        "blackhole",
			Devices:     1,
			Topology:    "p150",
			MinKMD:      "2.11.0",
			MinRAMGiB:   32,
			MinDiskGiB:  45,
			HFRepo:      "Lottolabs/Qwen4-35B-A3B-TT-Mixed-BFP4-BFP8-P150-tt-model",
			WeightsRepo: "Lottolabs/Qwen4-35B-A3B-TT-Mixed-BFP4-BFP8-P150",
			Headline:    "115 t/s single | 168 t/s 4-client on 1x Blackhole P150 (r8.1)",
			Status:      "release",
			Tags:        []string{"p150", "qb2", "blackhole", "ttnn", "qwen4"},
		},
	}
}

// LookupCatalog finds an entry by exact ID or HF repo ID (case-insensitive).
func LookupCatalog(ref string) (CatalogEntry, bool) {
	q := strings.ToLower(strings.TrimSpace(ref))
	for _, c := range Catalog() {
		if strings.ToLower(c.ID) == q || strings.ToLower(c.HFRepo) == q {
			return c, true
		}
	}
	return CatalogEntry{}, false
}
