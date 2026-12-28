package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/app"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/errs"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/paths"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/runtime"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/settings"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/tenstorrent"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/ttbundle"
)

func cmdTT() *command {
	return &command{
		name:    "tt",
		summary: "Tenstorrent bare-metal & ttnn bundles (doctor, list, search, info, pull, init, validate)",
		sub: []*command{
			ttDoctorCmd(),
			ttListCmd(),
			ttSearchCmd(),
			ttInfoCmd(),
			ttPullCmd(),
			ttPrepareCmd(),
			ttInitCmd(),
			ttValidateCmd(),
			ttExecBundleCmd(),
		},
	}
}

func ttDoctorCmd() *command {
	return &command{
		name:    "doctor",
		summary: "check Tenstorrent chips, tt-kmd, BAR4 WC, 1G hugepages, memlock, DDR5 and locks",
		tool:    true,
		build: func(fs *flag.FlagSet) action {
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("tt doctor", pos, 0, 0); err != nil {
					return err
				}
				if _, err := e.app(); err != nil {
					return err
				}
				rep := tenstorrent.ProbeHost(runtime.TT, paths.Data())
				return e.out(rep, func(w io.Writer) {
					fmt.Fprintf(w, "Tenstorrent Host Preflight (topology=%s arch=%s chips=%d kmd=%s ready=%s)\n\n",
						rep.Topology, dash(rep.Arch), rep.ChipCount, dash(rep.KMDVersion), yesno(rep.Ready()))
					for _, c := range rep.Checks {
						tag := strings.ToUpper(string(c.Status))
						fmt.Fprintf(w, "  [%-4s] %-13s %s\n", tag, c.Name, c.Detail)
						if c.Fix != "" {
							fmt.Fprintf(w, "         fix: %s\n", c.Fix)
						}
					}
					if len(rep.Chips) > 0 {
						fmt.Fprintln(w)
						rows := make([][]string, len(rep.Chips))
						for i, ch := range rep.Chips {
							state := "free"
							if ch.LockHeld || len(ch.Users) > 0 {
								state = fmt.Sprintf("busy (lock=%v pids=%v)", ch.LockHeld, ch.Users)
							}
							rows[i] = []string{
								strconv.Itoa(ch.Index),
								ch.Arch,
								dash(ch.PCIBDF),
								fmt.Sprintf("%d MiB", ch.BAR0MiB),
								fmt.Sprintf("%d MiB", ch.BAR4MiB),
								state,
								ch.Lock,
							}
						}
						e.table("CHIP\tARCH\tPCI\tBAR0\tBAR4\tSTATE\tLOCK", rows)
					}
				})
			}
		},
	}
}

func ttListCmd() *command {
	return &command{
		name:     "list",
		synopsis: "[--all] [--installed]",
		summary:  "list curated & installed Tenstorrent bare-metal and ttnn bundles for this hardware",
		tool:     true,
		build: func(fs *flag.FlagSet) action {
			all := fs.Bool("all", false, "show bundles even if incompatible with this machine")
			installedOnly := fs.Bool("installed", false, "show only locally pulled bundles")
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("tt list", pos, 0, 0); err != nil {
					return err
				}
				if _, err := e.app(); err != nil {
					return err
				}
				host := tenstorrent.ProbeHost(runtime.TT, paths.Data())
				installed := map[string]*ttbundle.Manifest{}
				for _, m := range ttbundle.ListInstalled() {
					installed[strings.ToLower(m.Name)] = m
					installed[strings.ToLower(filepath.Base(m.Dir))] = m
				}

				type row struct {
					ID         string   `json:"id"`
					Kind       string   `json:"kind"`
					Devices    int      `json:"devices"`
					Arch       string   `json:"arch"`
					Status     string   `json:"status"`
					Installed  bool     `json:"installed"`
					Compatible bool     `json:"compatible"`
					Reasons    []string `json:"reasons,omitempty"`
					Summary    string   `json:"summary"`
					Source     string   `json:"source"`
				}
				var out []row
				seen := map[string]bool{}
				if !*installedOnly {
					for _, c := range ttbundle.Catalog() {
						ok, reasons := c.ManifestView().Compatible(host)
						_, isInst := installed[strings.ToLower(c.ID)]
						if !*all && host.ChipCount > 0 && !ok && !isInst {
							continue
						}
						out = append(out, row{
							ID: c.ID, Kind: c.Kind, Devices: c.Devices, Arch: c.Arch,
							Status: c.Status, Installed: isInst, Compatible: ok, Reasons: reasons,
							Summary: c.Headline, Source: c.HFRepo,
						})
						seen[strings.ToLower(c.ID)] = true
					}
				}
				for _, m := range ttbundle.ListInstalled() {
					slug := strings.ToLower(filepath.Base(m.Dir))
					if seen[slug] || seen[strings.ToLower(m.Name)] {
						continue
					}
					ok, reasons := m.Compatible(host)
					out = append(out, row{
						ID: filepath.Base(m.Dir), Kind: m.Kind, Devices: m.Devices, Arch: m.Arch,
						Status: "local", Installed: true, Compatible: ok, Reasons: reasons,
						Summary: dash(m.Description), Source: m.Dir,
					})
					seen[slug] = true
				}
				return e.out(map[string]any{"topology": host.Topology, "chips": host.ChipCount, "bundles": out}, func(w io.Writer) {
					fmt.Fprintf(w, "Host: %s (%d chip(s), %.0f GiB RAM) — pull any bundle with: ttx pull <id|org/repo|dir>\n\n",
						host.Topology, host.ChipCount, host.HostRAMTotalGiB)
					if len(out) == 0 {
						fmt.Fprintln(w, "no matching bundles (try --all or 'ttx search')")
						return
					}
					rows := make([][]string, len(out))
					for i, r := range out {
						fit := "READY"
						if r.Installed {
							fit = "INSTALLED"
						} else if !r.Compatible {
							fit = strings.Join(r.Reasons, "; ")
						}
						rows[i] = []string{r.ID, r.Kind, fmt.Sprintf("%dx %s", r.Devices, dash(r.Arch)), fit, r.Summary}
					}
					e.table("MODEL\tKIND\tHARDWARE\tSTATUS\tHEADLINE", rows)
				})
			}
		},
	}
}

func ttSearchCmd() *command {
	return &command{
		name:     "search",
		synopsis: "[query] [--local]",
		summary:  "search the builtin catalog and Hugging Face Hub for Tenstorrent bundles",
		tool:     true,
		build: func(fs *flag.FlagSet) action {
			localOnly := fs.Bool("local", false, "search only the builtin catalog (no network)")
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("tt search", pos, 0, 1); err != nil {
					return err
				}
				query := ""
				if len(pos) == 1 {
					query = pos[0]
				}
				hits, err := ttbundle.Search(e.ctx, query, !*localOnly)
				if err != nil && len(hits) == 0 {
					return err
				}
				if err != nil {
					e.warn("%v (showing catalog matches)", err)
				}
				return e.out(hits, func(w io.Writer) {
					if len(hits) == 0 {
						fmt.Fprintln(w, "no matching Tenstorrent bundles")
						return
					}
					rows := make([][]string, len(hits))
					for i, h := range hits {
						hw := "-"
						if h.Devices > 0 {
							hw = fmt.Sprintf("%dx %s", h.Devices, dash(h.Arch))
						}
						rows[i] = []string{h.ID, h.Source, dash(h.Kind), hw, dash(h.Summary)}
					}
					e.table("BUNDLE\tSOURCE\tKIND\tHARDWARE\tSUMMARY", rows)
				})
			}
		},
	}
}

func ttInfoCmd() *command {
	return &command{
		name:     "info",
		synopsis: "<name|org/repo|dir>",
		summary:  "show a bundle's manifest, profiles and compatibility on this machine",
		tool:     true,
		build: func(fs *flag.FlagSet) action {
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("tt info", pos, 1, 1); err != nil {
					return err
				}
				a, err := e.app()
				if err != nil {
					return err
				}
				host := tenstorrent.ProbeHost(runtime.TT, paths.Data())
				m, src, err := resolveBundleInfo(a, pos[0])
				if err != nil {
					return err
				}
				ok, reasons := m.Compatible(host)
				return e.out(map[string]any{
					"source":     src,
					"manifest":   m,
					"compatible": ok,
					"reasons":    reasons,
					"topology":   host.Topology,
				}, func(w io.Writer) {
					fmt.Fprintf(w, "Bundle:   %s (%s)\n", m.Name, src)
					fmt.Fprintf(w, "Kind:     %s\n", m.Kind)
					fmt.Fprintf(w, "Hardware: %dx %s (topology=%s, min_kmd=%s, min_ram=%d GiB)\n",
						m.Devices, dash(m.Arch), dash(m.Topology), dash(m.MinKMD), m.MinRAMGiB)
					if m.Weights.RepoID != "" {
						fmt.Fprintf(w, "Weights:  %s\n", m.Weights.RepoID)
					}
					if m.Runtime.Binary != "" {
						fmt.Fprintf(w, "Binary:   %s\n", m.Runtime.Binary)
					}
					if len(m.Profiles) > 0 {
						keys := make([]string, 0, len(m.Profiles))
						for k := range m.Profiles {
							keys = append(keys, k)
						}
						sort.Strings(keys)
						fmt.Fprintln(w, "Profiles:")
						for _, k := range keys {
							p := m.Profiles[k]
							def := ""
							if k == m.DefaultProfile {
								def = " (default)"
							}
							fmt.Fprintf(w, "  - %s%s: %s\n", k, def, p.Description)
						}
					}
					if ok {
						fmt.Fprintf(w, "Host fit: READY on %s (%d chip(s))\n", host.Topology, host.ChipCount)
					} else {
						fmt.Fprintf(w, "Host fit: INCOMPATIBLE (%s)\n", strings.Join(reasons, "; "))
					}
				})
			}
		},
	}
}

func resolveBundleInfo(a *app.App, ref string) (*ttbundle.Manifest, string, error) {
	// 1. Registered emx model pointing at a bundle dir.
	if rm, ok := a.RegisteredModel(ref); ok {
		if m, err := ttbundle.LoadDir(rm.Source); err == nil {
			return m, rm.Source, nil
		}
	}
	// 2. Installed bundle in ~/.local/share/emx/ttx/bundles/<ref>.
	instDir := filepath.Join(ttbundle.BundlesDir(), ref)
	if m, err := ttbundle.LoadDir(instDir); err == nil {
		return m, instDir, nil
	}
	// 3. Direct local directory.
	if st, err := os.Stat(paths.Expand(ref)); err == nil && st.IsDir() {
		m, err := ttbundle.LoadDir(paths.Expand(ref))
		return m, paths.Expand(ref), err
	}
	// 4. Builtin catalog entry.
	if ce, ok := ttbundle.LookupCatalog(ref); ok {
		return ce.ManifestView(), "catalog:" + ce.HFRepo, nil
	}
	return nil, "", errs.New(errs.NotFound, "bundle %q not found locally or in catalog (use 'ttx pull %s' for Hugging Face repos)", ref, ref)
}

func ttPullCmd() *command {
	return &command{
		name:     "pull",
		synopsis: "<model|org/repo|dir> [--name N] [--profile P] [--revision R] [--from-source] [--install] [--no-register] [--force]",
		summary:  "pull a bare-metal or ttnn bundle and register it in emx",
		host:     true,
		build: func(fs *flag.FlagSet) action {
			name := fs.String("name", "", "model name to register in emx (default: bundle name)")
			profile := fs.String("profile", "", "default bundle profile (e.g. performance, lossless)")
			rev := fs.String("revision", "", "Hugging Face revision/branch (default: main)")
			fromSource := fs.Bool("from-source", false, "compile runtime.source locally from git")
			runInstall := fs.Bool("install", false, "run bundle install.sh immediately after pulling")
			runPrepare := fs.Bool("prepare", false, "run lock-free weight preparation (ttx prepare) right after pulling")
			noRegister := fs.Bool("no-register", false, "pull bundle files only; skip registering in emx")
			force := fs.Bool("force", false, "overwrite existing pulled bundle and emx model entry")
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("tt pull", pos, 1, 1); err != nil {
					return err
				}
				a, err := e.app()
				if err != nil {
					return err
				}
				res, err := pullAndRegister(e, a, pullRegOpts{
					Ref: pos[0], Name: *name, Profile: *profile, Revision: *rev,
					FromSource: *fromSource, RunInstall: *runInstall, RunPrepare: *runPrepare,
					NoRegister: *noRegister, Force: *force,
				})
				if err != nil {
					return err
				}
				return e.out(res, func(w io.Writer) {
					fmt.Fprintf(w, "pulled %s (%s, %dx %s) -> %s\n",
						res.Pull.Name, res.Pull.Manifest.Kind, res.Pull.Manifest.Devices, dash(res.Pull.Manifest.Arch), res.Pull.Dir)
					if res.Registered {
						fmt.Fprintf(w, "registered in emx as %q (engine=tt-bundle, devices=%d)\n", res.Pull.Name, res.Pull.Manifest.Devices)
						fmt.Fprintf(w, "run: ttx run %s   or   emx run %s\n", res.Pull.Name, res.Pull.Name)
					}
					for _, wn := range res.Pull.Warnings {
						fmt.Fprintf(w, "warning: %s\n", wn)
					}
				})
			}
		},
	}
}

type pullRegOpts struct {
	Ref, Name, Profile, Revision       string
	FromSource, RunInstall, RunPrepare bool
	NoRegister, Force                  bool
}

type pullRegResult struct {
	Pull       *ttbundle.PullResult    `json:"pull"`
	Prepare    *ttbundle.PrepareResult `json:"prepare,omitempty"`
	Registered bool                    `json:"registered"`
	Engine     string                  `json:"engine,omitempty"`
}

func pullAndRegister(e *env, a *app.App, opts pullRegOpts) (*pullRegResult, error) {
	pr, err := ttbundle.Pull(e.ctx, ttbundle.PullOpts{
		Ref:        opts.Ref,
		Name:       opts.Name,
		Revision:   opts.Revision,
		FromSource: opts.FromSource,
		RunInstall: opts.RunInstall,
		Force:      opts.Force,
		Progress:   e.progress,
	})
	if err != nil {
		return nil, err
	}
	out := &pullRegResult{Pull: pr}
	if opts.RunPrepare {
		prep, perr := ttbundle.Prepare(e.ctx, ttbundle.PrepareOpts{
			Dir:      pr.Dir,
			Name:     pr.Name,
			Profile:  opts.Profile,
			Force:    opts.Force,
			Progress: e.progress,
		})
		if perr != nil {
			return nil, perr
		}
		out.Prepare = prep
	}
	if opts.NoRegister {
		return out, nil
	}
	vars := map[string]string{}
	if opts.Profile != "" {
		vars["profile"] = opts.Profile
	}
	added, res, err := settings.AddModel(a, settings.ModelSpec{
		Name:    pr.Name,
		Source:  pr.Dir,
		Engine:  "tt-bundle",
		Devices: pr.Manifest.Devices,
		Vars:    vars,
		Force:   true,
	})
	if err != nil {
		return nil, err
	}
	e.applied(res)
	_ = a.Refresh()
	out.Registered = true
	out.Engine = added.Engine
	return out, nil
}

func ttPrepareCmd() *command {
	return &command{
		name:     "prepare",
		synopsis: "<model|org/repo|dir> [--cache C] [--weights W] [--profile P] [--force]",
		summary:  "download/convert bundle weights on the host without locking Tenstorrent chips",
		host:     true,
		build: func(fs *flag.FlagSet) action {
			cacheDir := fs.String("cache", "", "output converted weight cache directory (default: ttx cache)")
			weightsDir := fs.String("weights", "", "local raw weights directory override")
			profile := fs.String("profile", "", "bundle profile (e.g. performance, lossless)")
			force := fs.Bool("force", false, "re-run install/prepare steps even if markers exist")
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("tt prepare", pos, 1, 1); err != nil {
					return err
				}
				a, err := e.app()
				if err != nil {
					return err
				}
				ref := pos[0]
				dir := ""
				name := ref
				if rm, ok := a.RegisteredModel(ref); ok {
					dir = paths.Expand(rm.Source)
					name = rm.Name
				} else if st, serr := os.Stat(filepath.Join(ttbundle.BundlesDir(), ref)); serr == nil && st.IsDir() {
					dir = filepath.Join(ttbundle.BundlesDir(), ref)
				} else if st, serr := os.Stat(paths.Expand(ref)); serr == nil && st.IsDir() {
					dir = paths.Expand(ref)
					name = filepath.Base(dir)
				} else {
					pulled, perr := pullAndRegister(e, a, pullRegOpts{Ref: ref})
					if perr != nil {
						return perr
					}
					dir = pulled.Pull.Dir
					name = pulled.Pull.Name
				}
				res, err := ttbundle.Prepare(e.ctx, ttbundle.PrepareOpts{
					Dir:        dir,
					Name:       name,
					CacheDir:   paths.Expand(*cacheDir),
					WeightsDir: paths.Expand(*weightsDir),
					Profile:    *profile,
					Force:      *force,
					Progress:   e.progress,
				})
				if err != nil {
					return err
				}
				return e.out(res, func(w io.Writer) {
					fmt.Fprintf(w, "prepared %s (cache=%s installed=%s prepared=%s)\n",
						res.Name, res.CacheDir, yesno(res.Installed), yesno(res.Prepared))
				})
			}
		},
	}
}

func ttInitCmd() *command {
	return &command{
		name:     "init",
		synopsis: "[dir] [--name N] [--kind baremetal|ttnn-v6] [--arch blackhole|wormhole_b0] [--devices N] [--weights org/repo] [--bin path]",
		summary:  "scaffold a publishable Tenstorrent bare-metal or ttnn bundle (tt-bundle.yaml + tt_kernel_manifest.json + run.sh)",
		build: func(fs *flag.FlagSet) action {
			name := fs.String("name", "", "bundle/model name (default: directory name)")
			kind := fs.String("kind", "baremetal", "bundle kind: baremetal or ttnn-v6")
			arch := fs.String("arch", "blackhole", "target chip arch: blackhole or wormhole_b0")
			devices := fs.Int("devices", 4, "number of Tenstorrent chips required")
			topo := fs.String("topology", "", "mesh topology hint (e.g. P300x2, P150, T3000)")
			weights := fs.String("weights", "", "upstream Hugging Face weights repo id (org/repo)")
			bin := fs.String("bin", "", "relative path or command name of the bare-metal server binary")
			desc := fs.String("description", "", "short bundle description")
			force := fs.Bool("force", false, "overwrite existing tt-bundle.yaml")
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("tt init", pos, 0, 1); err != nil {
					return err
				}
				dir := "."
				if len(pos) == 1 {
					dir = paths.Expand(pos[0])
				}
				m, err := ttbundle.InitBundle(dir, ttbundle.InitOpts{
					Name: *name, Kind: *kind, Arch: *arch, Devices: *devices,
					Topology: *topo, WeightsRepo: *weights, Binary: *bin, Description: *desc, Force: *force,
				})
				if err != nil {
					return err
				}
				return e.out(m, func(w io.Writer) {
					fmt.Fprintf(w, "initialized %s bundle %q in %s\n", m.Kind, m.Name, m.Dir)
					fmt.Fprintf(w, "files: tt-bundle.yaml, tt_kernel_manifest.json (v6 compatible), run.sh\n")
					fmt.Fprintf(w, "next:  ttx validate %s && ttx pull %s\n", m.Dir, m.Dir)
				})
			}
		},
	}
}

func ttValidateCmd() *command {
	return &command{
		name:     "validate",
		synopsis: "[dir]",
		summary:  "validate a Tenstorrent bundle directory's manifests, paths and host compatibility",
		tool:     true,
		build: func(fs *flag.FlagSet) action {
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("tt validate", pos, 0, 1); err != nil {
					return err
				}
				dir := "."
				if len(pos) == 1 {
					dir = paths.Expand(pos[0])
				}
				if _, err := e.app(); err != nil {
					return err
				}
				m, warns, err := ttbundle.Validate(dir)
				if err != nil {
					return errs.Wrap(errs.Usage, err)
				}
				host := tenstorrent.ProbeHost(runtime.TT, paths.Data())
				ok, reasons := m.Compatible(host)
				return e.out(map[string]any{
					"valid":      true,
					"manifest":   m,
					"warnings":   warns,
					"compatible": ok,
					"reasons":    reasons,
				}, func(w io.Writer) {
					fmt.Fprintf(w, "ok: %s (%s, %dx %s, manifest=%s)\n", m.Name, m.Kind, m.Devices, dash(m.Arch), m.ManifestFile)
					for _, wn := range warns {
						fmt.Fprintf(w, "warn: %s\n", wn)
					}
					if ok {
						fmt.Fprintf(w, "host: READY on %s\n", host.Topology)
					} else {
						fmt.Fprintf(w, "host: %s\n", strings.Join(reasons, "; "))
					}
				})
			}
		},
	}
}

func ttExecBundleCmd() *command {
	return &command{
		name:        "exec-bundle",
		synopsis:    "<bundle-dir> [--host H] [--port P] [--name N] [--cache C] [--profile P] [--weights W] [-- extra...]",
		summary:     "foreground launcher invoked by emx's builtin tt-bundle engine",
		host:        true,
		passthrough: true,
		build: func(fs *flag.FlagSet) action {
			host := fs.String("host", "127.0.0.1", "listen host")
			port := fs.String("port", "8000", "listen port")
			name := fs.String("name", "", "served model name")
			cacheDir := fs.String("cache", "", "converted weight/kernel cache directory")
			profile := fs.String("profile", "", "bundle profile (e.g. performance, lossless)")
			weightsDir := fs.String("weights", "", "local weights directory override")
			return func(e *env, pos, extra []string) error {
				if err := wantArgs("tt exec-bundle", pos, 1, 1); err != nil {
					return err
				}
				return ttbundle.ExecBundle(ttbundle.ExecOpts{
					Dir:        paths.Expand(pos[0]),
					Host:       *host,
					Port:       *port,
					Name:       *name,
					CacheDir:   paths.Expand(*cacheDir),
					WeightsDir: paths.Expand(*weightsDir),
					Profile:    *profile,
					ExtraArgs:  extra,
				})
			}
		},
	}
}

// ---- Standalone companion CLI: ttx ----

func setSelfEnv() {
	if os.Getenv("EMX_SELF") != "" {
		return
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		_ = os.Setenv("EMX_SELF", exe)
	}
}

func ttxUsage(w io.Writer) {
	fmt.Fprintf(w, `ttx (Tenstorrent Bare-Metal & TT-NN Companion for EndpointMaxxing / emx)

One-command runner for QuietBox 2, Blackhole P150/P300, and Wormhole bare-metal
and tt-model-manager (v5.1/v6 ttnn) bundles — sharing emx's chip locks, swapper,
and unified OpenAI/Anthropic gateway.

Usage: ttx [--json | --csv] <command> [args]

Bundle & Hardware Commands:
  doctor       check Tenstorrent chips, tt-kmd, BAR4 WC, 1G hugepages, memlock, DDR5 & locks
  list         list curated & installed bare-metal/ttnn bundles compatible with this hardware
  search       search builtin catalog and Hugging Face Hub for Tenstorrent bundles
  info         inspect a bundle's manifest, profiles and compatibility on this box
  pull         pull a catalog alias, Hugging Face org/repo, or local bundle and register in emx
  prepare      download/convert bundle weights lock-free while other models keep serving
  init         scaffold a publishable bundle (tt-bundle.yaml + tt_kernel_manifest.json + run.sh)
  validate     validate a bundle directory's manifests, paths and host readiness

Run & Serve Commands (auto-pulls catalog/HF bundles on first use; backed by emx):
  run          start a bare-metal or ttnn model on its OpenAI endpoint (--dry-run supported)
  chat         ensure a model is running and chat with it in the terminal
  serve        with a model: serve it on --port (default 8000); alone: start emx multi-model gateway
  ps           list running model instances and claimed chips
  stop         stop one or all running model instances
  logs         show engine logs
  health       check engine health
  bench        benchmark a model via LocalMaxxing (lmx)
  version      print version

Examples:
  ttx doctor
  ttx list
  ttx run nemochonk-nano-95b --dry-run
  ttx pull Lottolabs/Qwen4-35B-A3B-TT-Mixed-BFP4-BFP8-P150-tt-model
  ttx serve                           # unified emx gateway on http://127.0.0.1:7777/v1
`)
}

// MainTTX runs the standalone `ttx` companion CLI and returns an exit code.
func MainTTX(args []string) int {
	setSelfEnv()
	var globalFlags []string
	var rest []string
	for i, a := range args {
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		if a == "--json" || a == "-json" || a == "--csv" || a == "-csv" {
			globalFlags = append(globalFlags, a)
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) == 0 || rest[0] == "-h" || rest[0] == "--help" || rest[0] == "help" {
		ttxUsage(os.Stdout)
		return 0
	}

	sub := rest[0]
	tail := rest[1:]
	switch sub {
	case "doctor", "list", "search", "info", "pull", "prepare", "init", "validate", "exec-bundle":
		return Main(append(append(globalFlags, "tt", sub), tail...))
	case "ps", "stop", "logs", "health", "bench", "version":
		return Main(append(append(globalFlags, sub), tail...))
	case "run", "chat":
		target, idx := firstPositional(tail)
		if target != "" {
			resolved, code := maybeAutoPull(target, globalFlags)
			if code != 0 {
				return code
			}
			tail = append([]string(nil), tail...)
			tail[idx] = resolved
		}
		return Main(append(append(globalFlags, sub), tail...))
	case "serve":
		// `ttx serve` with no positional starts the unified emx gateway (`emx serve`).
		// `ttx serve <model> ...` auto-pulls if needed and starts that model (`emx run <model> --port 8000`).
		target, idx := firstPositional(tail)
		if target == "" {
			return Main(append(append(globalFlags, "serve"), tail...))
		}
		resolved, code := maybeAutoPull(target, globalFlags)
		if code != 0 {
			return code
		}
		runArgs := append([]string(nil), tail...)
		runArgs[idx] = resolved
		if !hasFlag(runArgs, "port") {
			runArgs = append([]string{"--port", "8000"}, runArgs...)
		}
		return Main(append(append(globalFlags, "run"), runArgs...))
	default:
		msg := fmt.Sprintf("unknown ttx command %q (run 'ttx help')", sub)
		if slicesContains(globalFlags, "--json") || slicesContains(globalFlags, "-json") {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"error": msg, "code": string(errs.Usage)})
		} else {
			fmt.Fprintln(os.Stderr, "ttx:", msg)
		}
		return errs.Exit[errs.Usage]
	}
}

// maybeAutoPull checks whether target needs to be pulled as a Tenstorrent bundle
// before delegating to `emx run` / `emx chat`.
func maybeAutoPull(target string, globalFlags []string) (string, int) {
	a, err := app.Open()
	if err != nil {
		return target, 0
	}
	defer a.Close()
	if _, ok := a.RegisteredModel(target); ok {
		return target, 0
	}
	if _, err := os.Stat(paths.Expand(target)); err == nil {
		return target, 0
	}
	// Auto-pull if it's a curated catalog alias or an explicit hf:// bundle.
	_, inCatalog := ttbundle.LookupCatalog(target)
	if !inCatalog && !strings.HasPrefix(target, "hf://") {
		return target, 0
	}
	e := &env{ctx: context.Background(), stdout: os.Stdout, stderr: os.Stderr, stdin: os.Stdin, owner: "cli"}
	e.json = slicesContains(globalFlags, "--json") || slicesContains(globalFlags, "-json")
	res, err := pullAndRegister(e, a, pullRegOpts{Ref: target})
	if err != nil {
		code := errs.CodeOf(err)
		if e.json {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"error": err.Error(), "code": string(code)})
		} else {
			fmt.Fprintf(os.Stderr, "ttx: %v\n", err)
		}
		return "", errs.Exit[code]
	}
	return res.Pull.Name, 0
}

func firstPositional(args []string) (string, int) {
	// Skip standard flags; return first non-flag argument before "--".
	skipNext := false
	for i, a := range args {
		if a == "--" {
			return "", -1
		}
		if skipNext {
			skipNext = false
			continue
		}
		if strings.HasPrefix(a, "-") {
			if !strings.Contains(a, "=") && !isBoolFlagName(strings.TrimLeft(a, "-")) {
				skipNext = true
			}
			continue
		}
		return a, i
	}
	return "", -1
}

func isBoolFlagName(name string) bool {
	switch name {
	case "dry-run", "no-wait", "lenient", "force", "flash-attn", "embeddings", "trust-remote-code",
		"no-autostart", "insecure", "help", "h", "json", "csv":
		return true
	}
	return false
}

func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "-"+name || a == "--"+name || strings.HasPrefix(a, "-"+name+"=") || strings.HasPrefix(a, "--"+name+"=") {
			return true
		}
	}
	return false
}

func slicesContains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

// Keep errors import used if needed across platforms.
var _ = errors.Is
