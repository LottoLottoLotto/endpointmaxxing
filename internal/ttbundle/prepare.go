package ttbundle

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/model"
)

// PrepareOpts configures lock-free host preparation (venv install, weight download,
// and stream-quantize/convert) without acquiring any Tenstorrent chip locks.
type PrepareOpts struct {
	Dir        string
	Name       string
	CacheDir   string
	WeightsDir string
	Profile    string
	Force      bool
	Progress   func(format string, args ...any)
}

// PrepareResult summarizes what Prepare ran.
type PrepareResult struct {
	Name      string   `json:"name"`
	Dir       string   `json:"dir"`
	CacheDir  string   `json:"cache_dir"`
	Installed bool     `json:"installed"`
	Prepared  bool     `json:"prepared"`
	Command   []string `json:"command,omitempty"`
}

// Prepare runs a bundle's one-time install.sh and/or prepare.command on the host
// CPU/network without opening /dev/tenstorrent/* or acquiring chip locks, so an
// already-running model can keep serving on the chips while new weights pack.
func Prepare(ctx context.Context, opts PrepareOpts) (*PrepareResult, error) {
	prog := opts.Progress
	if prog == nil {
		prog = func(string, ...any) {}
	}
	m, _, err := Validate(opts.Dir)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = filepath.Base(m.Dir)
	}
	cacheDir := strings.TrimSpace(opts.CacheDir)
	if cacheDir == "" {
		cacheDir = CacheDir(sanitizeSlug(name))
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return nil, err
	}
	profile := strings.TrimSpace(opts.Profile)
	if profile == "" || profile == "default" {
		profile = m.DefaultProfile
	}
	weightsDir := strings.TrimSpace(opts.WeightsDir)
	if weightsDir == "auto" {
		weightsDir = ""
	}

	res := &PrepareResult{
		Name:     name,
		Dir:      m.Dir,
		CacheDir: cacheDir,
	}

	// 1. Run install.sh once (e.g. ttnn-v6 venv or bare-metal SHA256SUMS check).
	installSh := filepath.Join(m.Dir, "install.sh")
	installMarker := filepath.Join(m.Dir, ".ttx-installed")
	if fileExists(installSh) && (opts.Force || (!fileExists(installMarker) && !dirExists(filepath.Join(m.Dir, ".venv")) && !dirExists(filepath.Join(m.Dir, "venv")))) {
		prog("running %s (lock-free)...", installSh)
		cmd := exec.CommandContext(ctx, "bash", "./install.sh")
		cmd.Dir = m.Dir
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("prepare install.sh: %w", err)
		}
		_ = os.WriteFile(installMarker, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
		res.Installed = true
	}

	// 2. Run prepare.command (e.g. tt-lab convert or ling-pack-stream) if declared.
	if m.Prepare != nil && len(m.Prepare.Command) > 0 {
		prepMarker := ""
		if m.Prepare.Marker != "" {
			p, err := model.ValidateBundleRelativePath(m.Dir, m.Prepare.Marker)
			if err != nil {
				return nil, fmt.Errorf("prepare.marker: %w", err)
			}
			prepMarker = p
		}
		if opts.Force || prepMarker == "" || !fileExists(prepMarker) {
			binPath, _ := resolveRuntimeBinary(m)
			repl := strings.NewReplacer(
				"{bin}", binPath,
				"{bundle_dir}", m.Dir,
				"{cache_dir}", cacheDir,
				"{weights_dir}", weightsDir,
				"{name}", name,
				"{profile}", profile,
			)
			argv := make([]string, len(m.Prepare.Command))
			for i, a := range m.Prepare.Command {
				argv[i] = repl.Replace(a)
			}
			res.Command = argv
			prog("preparing weights (lock-free): %s", strings.Join(argv, " "))
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
			cmd.Dir = m.Dir
			cmd.Stdout = os.Stderr
			cmd.Stderr = os.Stderr
			if err := cmd.Run(); err != nil {
				return nil, fmt.Errorf("prepare command failed: %w", err)
			}
			if prepMarker != "" {
				_ = os.WriteFile(prepMarker, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
			}
			res.Prepared = true
		}
	}

	return res, nil
}
