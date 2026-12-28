package ttbundle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/model"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/paths"
	"gopkg.in/yaml.v3"
)

// HFBaseURL is the Hugging Face Hub base URL (overridable in tests).
var HFBaseURL = "https://huggingface.co"

// MaxBundleFileBytes skips giant raw weight blobs (>256 MiB) when pulling a
// bundle manifest repo; weights themselves are fetched/stream-packed on demand.
const MaxBundleFileBytes int64 = 256 << 20

// BundlesDir is where pulled Tenstorrent bundles live.
func BundlesDir() string { return filepath.Join(paths.Data(), "ttx", "bundles") }

// SrcDir is where source repositories for --from-source builds are cloned.
func SrcDir() string { return filepath.Join(paths.Data(), "ttx", "src") }

// CacheDir is the persistent converted weight/kernel cache for a bundle.
func CacheDir(name string) string { return filepath.Join(paths.Data(), "ttx", "cache", name) }

// PullOpts configures Pull.
type PullOpts struct {
	Ref        string
	Name       string // optional alias/directory name override
	Revision   string // optional HF branch/commit (default "main")
	FromSource bool   // build runtime.source from git if declared
	RunInstall bool   // run bundle install.sh after pulling
	Force      bool
	Progress   func(format string, args ...any)
}

// PullResult summarizes an installed/pulled bundle.
type PullResult struct {
	Name         string    `json:"name"`
	Dir          string    `json:"dir"`
	Source       string    `json:"source"`
	Manifest     *Manifest `json:"manifest"`
	BuiltBinary  string    `json:"built_binary,omitempty"`
	Warnings     []string  `json:"warnings,omitempty"`
}

// Pull downloads or imports a Tenstorrent bundle (catalog alias, Hugging Face
// org/repo, or local directory) into BundlesDir().
func Pull(ctx context.Context, opts PullOpts) (*PullResult, error) {
	prog := opts.Progress
	if prog == nil {
		prog = func(string, ...any) {}
	}
	ref := strings.TrimSpace(opts.Ref)
	if ref == "" {
		return nil, fmt.Errorf("pull: bundle name, org/repo, or local path is required")
	}

	var catEntry *CatalogEntry
	if ce, ok := LookupCatalog(ref); ok {
		catEntry = &ce
		ref = ce.HFRepo
	}

	// Case 1: Local directory path.
	expanded := paths.Expand(ref)
	if st, err := os.Stat(expanded); err == nil && st.IsDir() {
		abs, err := filepath.Abs(expanded)
		if err != nil {
			return nil, err
		}
		m, warns, err := Validate(abs)
		if err != nil {
			return nil, err
		}
		name := opts.Name
		if name == "" {
			name = sanitizeSlug(m.Name)
		}
		if name == "" {
			name = sanitizeSlug(filepath.Base(abs))
		}
		dst := filepath.Join(BundlesDir(), name)
		if dst != abs {
			if err := copyBundleDir(abs, dst, opts.Force); err != nil {
				return nil, err
			}
			m, warns, err = Validate(dst)
			if err != nil {
				return nil, err
			}
		}
		res := &PullResult{Name: name, Dir: dst, Source: abs, Manifest: m, Warnings: warns}
		if err := postPullSetup(ctx, res, opts, prog); err != nil {
			return nil, err
		}
		return res, nil
	}

	// Case 2: Hugging Face org/repo.
	repo := strings.TrimPrefix(ref, "hf://")
	if !model.IsRepoID(repo) {
		return nil, fmt.Errorf("pull %q: not a catalog id, local bundle directory, or Hugging Face org/repo", opts.Ref)
	}
	name := opts.Name
	if name == "" && catEntry != nil {
		name = catEntry.ID
	}
	if name == "" {
		_, r, _ := strings.Cut(repo, "/")
		name = sanitizeSlug(r)
	}
	rev := opts.Revision
	if rev == "" {
		rev = "main"
	}

	dst := filepath.Join(BundlesDir(), name)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return nil, err
	}

	prog("fetching bundle %s (%s) -> %s", repo, rev, dst)
	downloaded, err := downloadHFBundle(ctx, repo, rev, dst, prog)
	if err != nil {
		return nil, err
	}
	if downloaded == 0 {
		return nil, fmt.Errorf("pull %s: no bundle files found in repository", repo)
	}

	// If a catalog entry provides a bare-metal overlay and the repo didn't ship tt-bundle.yaml
	// or tt_kernel_manifest.json, write the overlay so it is immediately runnable/validatable.
	if !model.IsTTBundleDir(dst) && catEntry != nil && catEntry.Overlay != nil {
		b, merr := yaml.Marshal(catEntry.Overlay)
		if merr == nil {
			_ = os.WriteFile(filepath.Join(dst, "tt-bundle.yaml"), b, 0o644)
		}
	}

	m, warns, err := Validate(dst)
	if err != nil {
		return nil, fmt.Errorf("pulled %s into %s, but bundle validation failed: %w", repo, dst, err)
	}
	// Merge source build metadata from catalog overlay if the HF manifest omitted it.
	if catEntry != nil && catEntry.Overlay != nil && m.Runtime.Source == nil && catEntry.Overlay.Runtime.Source != nil {
		m.Runtime.Source = catEntry.Overlay.Runtime.Source
		if m.Runtime.Binary == "" {
			m.Runtime.Binary = catEntry.Overlay.Runtime.Binary
		}
	}

	res := &PullResult{Name: name, Dir: dst, Source: "hf://" + repo, Manifest: m, Warnings: warns}
	if err := postPullSetup(ctx, res, opts, prog); err != nil {
		return nil, err
	}
	return res, nil
}

func postPullSetup(ctx context.Context, res *PullResult, opts PullOpts, prog func(string, ...any)) error {
	m := res.Manifest
	// Fetch prebuilt verified binary if runtime.url is declared.
	if m.Runtime.URL != "" {
		if strings.TrimSpace(m.Runtime.SHA256) == "" {
			return fmt.Errorf("bundle %s: runtime.url set without runtime.sha256", res.Name)
		}
		targetRel := m.Runtime.Binary
		if targetRel == "" {
			targetRel = filepath.Join("bin", sanitizeSlug(res.Name))
		}
		target, err := model.ValidateBundleRelativePath(res.Dir, targetRel)
		if err != nil {
			return err
		}
		if opts.Force || !fileExists(target) {
			prog("downloading verified runtime binary -> %s", target)
			if err := downloadVerifiedFile(ctx, m.Runtime.URL, target, m.Runtime.SHA256, 0o755); err != nil {
				return err
			}
			res.BuiltBinary = target
		}
	}

	// Build from source if requested (or if binary missing & no run.sh/URL).
	if m.Runtime.Source != nil && (opts.FromSource || (m.Runtime.Binary != "" && !fileExists(filepath.Join(res.Dir, m.Runtime.Binary)) && !fileExists(filepath.Join(res.Dir, "run.sh")) && m.Runtime.URL == "")) {
		built, err := buildFromSource(ctx, res.Dir, m.Runtime.Binary, m.Runtime.Source, prog)
		if err != nil {
			return err
		}
		res.BuiltBinary = built
	}

	// Run install.sh for ttnn-v6 bundles when requested.
	installSh := filepath.Join(res.Dir, "install.sh")
	if opts.RunInstall && fileExists(installSh) {
		prog("running %s", installSh)
		cmd := exec.CommandContext(ctx, "bash", "./install.sh")
		cmd.Dir = res.Dir
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("install.sh failed: %w", err)
		}
		_ = os.WriteFile(filepath.Join(res.Dir, ".ttx-installed"), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
	}
	return nil
}

type hfTreeEntry struct {
	Type string `json:"type"` // "file" | "directory"
	Path string `json:"path"`
	Size int64  `json:"size"`
	LFS  *struct {
		OID  string `json:"oid"` // sha256 hex
		Size int64  `json:"size"`
	} `json:"lfs"`
}

func downloadHFBundle(ctx context.Context, repo, rev, dst string, prog func(string, ...any)) (int, error) {
	token := hfToken()
	client := &http.Client{Timeout: 5 * time.Minute}

	entries, err := listHFTree(ctx, client, token, repo, rev, "")
	if err != nil {
		return 0, err
	}
	type dlJob struct {
		path     string
		target   string
		url      string
		wantHash string
		mode     os.FileMode
	}
	var jobs []dlJob
	for _, e := range entries {
		if e.Type != "file" || e.Path == "" || strings.HasPrefix(e.Path, ".git") {
			continue
		}
		target, err := model.ValidateBundleRelativePath(dst, e.Path)
		if err != nil {
			continue
		}
		size := e.Size
		if e.LFS != nil && e.LFS.Size > 0 {
			size = e.LFS.Size
		}
		if size > MaxBundleFileBytes {
			prog("skipping large blob %s (%.1f MiB; fetched on demand)", e.Path, float64(size)/(1<<20))
			continue
		}
		fileURL := fmt.Sprintf("%s/%s/resolve/%s/%s", strings.TrimRight(HFBaseURL, "/"), repo, url.PathEscape(rev), escapePathSegments(e.Path))
		wantHash := ""
		if e.LFS != nil && len(e.LFS.OID) == 64 {
			wantHash = e.LFS.OID
		}
		lower := strings.ToLower(e.Path)
		mode := os.FileMode(0o644)
		if strings.HasSuffix(lower, ".sh") || strings.HasPrefix(e.Path, "bin/") || strings.HasPrefix(e.Path, "runtime/") || strings.Contains(lower, ".so") {
			mode = 0o755
		}
		jobs = append(jobs, dlJob{path: e.Path, target: target, url: fileURL, wantHash: wantHash, mode: mode})
	}

	const workers = 6
	ch := make(chan dlJob, len(jobs))
	for _, j := range jobs {
		ch <- j
	}
	close(ch)

	dlCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var count atomic.Int64
	var firstErr error
	var errOnce sync.Once
	var wg sync.WaitGroup
	for w := 0; w < min(workers, max(1, len(jobs))); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range ch {
				if dlCtx.Err() != nil {
					return
				}
				if err := downloadFile(dlCtx, client, token, j.url, j.target, j.wantHash, j.mode); err != nil {
					errOnce.Do(func() {
						firstErr = fmt.Errorf("download %s: %w", j.path, err)
						cancel()
					})
					return
				}
				count.Add(1)
			}
		}()
	}
	wg.Wait()
	return int(count.Load()), firstErr
}

func listHFTree(ctx context.Context, client *http.Client, token, repo, rev, sub string) ([]hfTreeEntry, error) {
	u := fmt.Sprintf("%s/api/models/%s/tree/%s", strings.TrimRight(HFBaseURL, "/"), repo, url.PathEscape(rev))
	if sub != "" {
		u += "/" + escapePathSegments(sub)
	}
	u += "?recursive=true"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Hugging Face API %s: HTTP %d", repo, resp.StatusCode)
	}
	var entries []hfTreeEntry
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func downloadVerifiedFile(ctx context.Context, rawURL, dst, wantSHA256 string, mode os.FileMode) error {
	client := &http.Client{Timeout: 10 * time.Minute}
	return downloadFile(ctx, client, "", rawURL, dst, wantSHA256, mode)
}

func downloadFile(ctx context.Context, client *http.Client, token, rawURL, dst, wantSHA256 string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	tmp := dst + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(f, h), resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	if wantSHA256 != "" {
		got := hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(got, strings.TrimSpace(wantSHA256)) {
			_ = os.Remove(tmp)
			return fmt.Errorf("sha256 mismatch: got %s, want %s", got, wantSHA256)
		}
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return paths.Replace(tmp, dst)
}

func buildFromSource(ctx context.Context, bundleDir, targetRel string, src *SourceBuildSpec, prog func(string, ...any)) (string, error) {
	if src == nil || src.Repo == "" || len(src.Build) == 0 || src.Artifact == "" {
		return "", fmt.Errorf("incomplete runtime.source specification")
	}
	repoSlug := sanitizeSlug(strings.TrimSuffix(filepath.Base(src.Repo), ".git"))
	srcDir := filepath.Join(SrcDir(), repoSlug)
	if err := os.MkdirAll(SrcDir(), 0o755); err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(srcDir, ".git")); err != nil {
		prog("cloning %s -> %s", src.Repo, srcDir)
		cmd := exec.CommandContext(ctx, "git", "clone", "--depth", "1", src.Repo, srcDir)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("git clone %s: %w", src.Repo, err)
		}
	}
	if src.Ref != "" {
		prog("checking out %s", src.Ref)
		fetch := exec.CommandContext(ctx, "git", "-C", srcDir, "fetch", "--depth", "1", "origin", src.Ref)
		_ = fetch.Run()
		co := exec.CommandContext(ctx, "git", "-C", srcDir, "checkout", "FETCH_HEAD")
		if err := co.Run(); err != nil {
			_ = exec.CommandContext(ctx, "git", "-C", srcDir, "checkout", src.Ref).Run()
		}
	}
	prog("building from source: %s", strings.Join(src.Build, " "))
	build := exec.CommandContext(ctx, src.Build[0], src.Build[1:]...)
	build.Dir = srcDir
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		return "", fmt.Errorf("source build failed: %w", err)
	}
	artPath, err := model.ValidateBundleRelativePath(srcDir, src.Artifact)
	if err != nil {
		return "", fmt.Errorf("runtime.source.artifact: %w", err)
	}
	if targetRel == "" {
		targetRel = filepath.Join("bin", filepath.Base(artPath))
	}
	dstPath, err := model.ValidateBundleRelativePath(bundleDir, targetRel)
	if err != nil {
		return "", err
	}
	if err := copyFile(artPath, dstPath, 0o755); err != nil {
		return "", err
	}
	return dstPath, nil
}

// ListInstalled returns all valid bundles currently pulled in BundlesDir().
func ListInstalled() []*Manifest {
	ents, err := os.ReadDir(BundlesDir())
	if err != nil {
		return nil
	}
	var out []*Manifest
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if m, err := LoadDir(filepath.Join(BundlesDir(), e.Name())); err == nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func hfToken() string {
	if t := strings.TrimSpace(os.Getenv("HF_TOKEN")); t != "" {
		return t
	}
	p := os.Getenv("HF_TOKEN_PATH")
	if p == "" {
		hfHome := os.Getenv("HF_HOME")
		if hfHome == "" {
			hfHome = filepath.Join(paths.Home(), ".cache", "huggingface")
		}
		p = filepath.Join(hfHome, "token")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func copyBundleDir(src, dst string, force bool) error {
	if _, err := os.Stat(dst); err == nil {
		if !force {
			return fmt.Errorf("bundle %s already exists (pass --force to overwrite)", dst)
		}
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
	}
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil // never copy symlinks across bundle boundaries
		}
		return copyFile(p, target, info.Mode().Perm())
	})
}

func copyFile(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return paths.Replace(tmp, dst)
}

func sanitizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
		case r == '/' || r == ' ':
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-.")
}

func escapePathSegments(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}
