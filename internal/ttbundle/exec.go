package ttbundle

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/model"
)

// ExecOpts configures launching a bundle in the foreground.
type ExecOpts struct {
	Dir        string
	Host       string
	Port       string
	Name       string
	CacheDir   string
	WeightsDir string
	Profile    string
	ExtraArgs  []string
}

// ExecPlan is the resolved foreground command to run for a bundle.
type ExecPlan struct {
	Binary string
	Argv   []string
	Env    []string
	Cwd    string
}

// PlanExec resolves the exact foreground executable and arguments for a bundle.
// It validates every bundle-relative path before returning.
func PlanExec(opts ExecOpts) (*ExecPlan, *Manifest, error) {
	m, _, err := Validate(opts.Dir)
	if err != nil {
		return nil, nil, err
	}
	host := opts.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := opts.Port
	if port == "" {
		port = "8000"
	}
	name := opts.Name
	if name == "" {
		name = m.Name
	}
	cacheDir := opts.CacheDir
	if cacheDir == "" {
		cacheDir = CacheDir(sanitizeSlug(name))
	}
	profileName := strings.TrimSpace(opts.Profile)
	if profileName == "" || profileName == "default" {
		profileName = strings.TrimSpace(os.Getenv("TTX_PROFILE"))
	}
	if profileName == "" || profileName == "default" {
		profileName = m.DefaultProfile
	}
	weightsDir := strings.TrimSpace(opts.WeightsDir)
	if weightsDir == "auto" {
		weightsDir = ""
	}

	envMap := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	if cacheDir != "" {
		envMap["TTX_CACHE_DIR"] = cacheDir
		if envMap["TT_NC_TTQ_CACHE"] == "" {
			envMap["TT_NC_TTQ_CACHE"] = cacheDir
		}
	}
	for k, v := range m.Env {
		envMap[k] = v
	}
	for k, v := range m.Serve.Env {
		envMap[k] = v
	}
	var profileArgs []string
	if profileName != "" {
		if prof, ok := m.Profiles[profileName]; ok {
			profileArgs = append(profileArgs, prof.Args...)
			for k, v := range prof.Env {
				envMap[k] = v
			}
		}
	}

	// Path 1: Direct bare-metal serve.command declared in manifest.
	if len(m.Serve.Command) > 0 {
		binPath, err := resolveRuntimeBinary(m)
		if err != nil {
			return nil, m, err
		}
		repl := strings.NewReplacer(
			"{bin}", binPath,
			"{bundle_dir}", m.Dir,
			"{host}", host,
			"{port}", port,
			"{name}", name,
			"{cache_dir}", cacheDir,
			"{weights_dir}", weightsDir,
		)
		argv := make([]string, 0, len(m.Serve.Command)+len(profileArgs)+len(opts.ExtraArgs)+4)
		for _, a := range m.Serve.Command {
			argv = append(argv, repl.Replace(a))
		}
		if ctxVal := strings.TrimSpace(os.Getenv("TTX_CTX")); ctxVal != "" && m.Serve.CtxFlag != "" {
			argv = append(argv, m.Serve.CtxFlag, ctxVal)
		}
		if usersVal := strings.TrimSpace(os.Getenv("TTX_PARALLEL")); usersVal != "" && m.Serve.UsersFlag != "" {
			argv = append(argv, m.Serve.UsersFlag, usersVal)
		}
		argv = append(argv, profileArgs...)
		argv = append(argv, opts.ExtraArgs...)
		return &ExecPlan{Binary: argv[0], Argv: argv, Env: flattenEnv(envMap), Cwd: m.Dir}, m, nil
	}

	// Path 2: Standard tt-model-manager v6 run.sh (works for both ttnn-v6 and NemoChonk baremetal shims).
	runSh := filepath.Join(m.Dir, "run.sh")
	if fileExists(runSh) {
		if _, err := model.ValidateBundleRelativePath(m.Dir, "run.sh"); err != nil {
			return nil, m, err
		}
		bashPath, err := exec.LookPath("bash")
		if err != nil {
			bashPath = "/bin/bash"
		}
		argv := []string{bashPath, "./run.sh", "--host", host, "--port", port, "--served-model-name", name}
		if weightsDir != "" {
			argv = append(argv, "--model-dir", weightsDir)
		}
		argv = append(argv, profileArgs...)
		argv = append(argv, opts.ExtraArgs...)
		envMap["HOST"] = host
		envMap["PORT"] = port
		return &ExecPlan{Binary: bashPath, Argv: argv, Env: flattenEnv(envMap), Cwd: m.Dir}, m, nil
	}

	// Path 3: v5.1 container bundle.
	if m.Runtime.Image != "" {
		dockerPath, err := exec.LookPath("docker")
		if err != nil {
			return nil, m, fmt.Errorf("container bundle requires docker in PATH: %w", err)
		}
		argv := []string{
			dockerPath, "run", "--rm", "--init",
			"--publish", fmt.Sprintf("%s:%s:8000", host, port),
			"--device", "/dev/tenstorrent:/dev/tenstorrent",
			"-v", "/dev/hugepages-1G:/dev/hugepages-1G",
			"-v", fmt.Sprintf("%s:/cache", cacheDir),
			m.Runtime.Image,
		}
		argv = append(argv, opts.ExtraArgs...)
		return &ExecPlan{Binary: dockerPath, Argv: argv, Env: flattenEnv(envMap), Cwd: m.Dir}, m, nil
	}

	return nil, m, fmt.Errorf("bundle %s has no serve.command, run.sh, or container image", m.Dir)
}

// ExecBundle runs one-time prepare/install hooks if needed and then replaces the
// process with the resolved bundle server (single foreground process tree).
func ExecBundle(opts ExecOpts) error {
	plan, m, err := PlanExec(opts)
	if err != nil {
		return err
	}
	if opts.CacheDir != "" {
		_ = os.MkdirAll(opts.CacheDir, 0o755)
	}
	// Run one-time install.sh for ttnn-v6 bundles if not installed yet.
	installSh := filepath.Join(m.Dir, "install.sh")
	marker := filepath.Join(m.Dir, ".ttx-installed")
	if fileExists(installSh) && !fileExists(marker) && !dirExists(filepath.Join(m.Dir, ".venv")) && len(m.Serve.Command) == 0 {
		cmd := exec.Command("bash", "./install.sh")
		cmd.Dir = m.Dir
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("bundle install.sh: %w", err)
		}
		_ = os.WriteFile(marker, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
	}
	// Run one-time prepare.command if declared and marker missing.
	if m.Prepare != nil && len(m.Prepare.Command) > 0 {
		prepMarker := ""
		if m.Prepare.Marker != "" {
			if p, err := model.ValidateBundleRelativePath(m.Dir, m.Prepare.Marker); err == nil {
				prepMarker = p
			}
		}
		if prepMarker == "" || !fileExists(prepMarker) {
			binPath, _ := resolveRuntimeBinary(m)
			wdir := strings.TrimSpace(opts.WeightsDir)
			if wdir == "auto" {
				wdir = ""
			}
			repl := strings.NewReplacer("{bin}", binPath, "{bundle_dir}", m.Dir, "{cache_dir}", opts.CacheDir, "{weights_dir}", wdir)
			pargs := make([]string, len(m.Prepare.Command))
			for i, a := range m.Prepare.Command {
				pargs[i] = repl.Replace(a)
			}
			cmd := exec.Command(pargs[0], pargs[1:]...)
			cmd.Dir = m.Dir
			cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("bundle prepare: %w", err)
			}
			if prepMarker != "" {
				_ = os.WriteFile(prepMarker, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
			}
		}
	}
	return execReplace(plan)
}

func resolveRuntimeBinary(m *Manifest) (string, error) {
	b := strings.TrimSpace(m.Runtime.Binary)
	if b == "" {
		if len(m.Serve.Command) > 0 && m.Serve.Command[0] != "{bin}" {
			return exec.LookPath(m.Serve.Command[0])
		}
		return "", fmt.Errorf("bundle %s: runtime.binary is empty", m.Name)
	}
	if strings.Contains(b, "/") || strings.Contains(b, string(filepath.Separator)) {
		p, err := model.ValidateBundleRelativePath(m.Dir, b)
		if err != nil {
			return "", err
		}
		if !fileExists(p) {
			return "", fmt.Errorf("bundle binary %s not found (run 'ttx pull %s --from-source')", p, m.Name)
		}
		return p, nil
	}
	return exec.LookPath(b)
}

func flattenEnv(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}
