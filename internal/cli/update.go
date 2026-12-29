package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/errs"
)

const (
	emxReleaseRepo        = "LottoLottoLotto/endpointmaxxing"
	emxReleaseAPIBase     = "https://api.github.com"
	emxReleaseDownloadURL = "https://github.com"
)

func cmdUpdate() *command {
	return &command{
		name:     "update",
		synopsis: "[--dry-run] [--version TAG]",
		summary:  "download and install the latest emx release from GitHub (SHA-256 verified)",
		build: func(fs *flag.FlagSet) action {
			dryRun := fs.Bool("dry-run", false, "show what would be downloaded without replacing the binary")
			targetVer := fs.String("version", "", "install a specific release tag (default: latest)")
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("update", pos, 0, 0); err != nil {
					return err
				}
				exe, err := os.Executable()
				if err != nil {
					return fmt.Errorf("locate running emx executable: %w", err)
				}
				exe, err = filepath.EvalSymlinks(exe)
				if err != nil {
					return fmt.Errorf("resolve emx executable path: %w", err)
				}

				hc := &http.Client{Timeout: 60 * time.Second}
				tag := strings.TrimSpace(*targetVer)
				if tag == "" {
					tag, err = fetchLatestEMXTag(e.ctx, hc, emxReleaseAPIBase, emxReleaseRepo)
					if err != nil {
						return err
					}
				}
				assetName, err := emxAssetName(tag, runtime.GOOS, runtime.GOARCH)
				if err != nil {
					return errs.Wrap(errs.Unsupported, err)
				}
				base := fmt.Sprintf("%s/%s/releases/download/%s", emxReleaseDownloadURL, emxReleaseRepo, tag)
				assetURL := base + "/" + assetName
				checksumURL := base + "/checksums.txt"

				if *dryRun {
					return e.out(map[string]any{
						"current_version": Version,
						"target_version":  tag,
						"asset":           assetURL,
						"checksums":       checksumURL,
						"target":          exe,
					}, func(w io.Writer) {
						fmt.Fprintf(w, "Current:   %s\nTarget:    %s\nAsset:     %s\nChecksums: %s\nBinary:    %s\n",
							Version, tag, assetURL, checksumURL, exe)
					})
				}

				if err := updateEMXFromRelease(e.ctx, hc, assetURL, checksumURL, assetName, exe); err != nil {
					return err
				}
				return e.out(map[string]any{
					"updated":          true,
					"previous_version": Version,
					"version":          tag,
					"target":           exe,
					"asset":            assetName,
				}, func(w io.Writer) {
					fmt.Fprintf(w, "Updated emx (%s -> %s) at %s\n", Version, tag, exe)
				})
			}
		},
	}
}

func emxAssetName(tag, goos, goarch string) (string, error) {
	ver := strings.TrimPrefix(tag, "v")
	switch goos + "/" + goarch {
	case "linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64":
		return fmt.Sprintf("emx_%s_%s_%s.tar.gz", ver, goos, goarch), nil
	case "windows/amd64", "windows/arm64":
		return fmt.Sprintf("emx_%s_%s_%s.zip", ver, goos, goarch), nil
	default:
		return "", fmt.Errorf("no emx release asset published for %s/%s", goos, goarch)
	}
}

func fetchLatestEMXTag(ctx context.Context, hc *http.Client, apiBase, repo string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/releases/latest", strings.TrimRight(apiBase, "/"), repo), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "emx-update/"+Version)
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch latest release: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub releases API returned HTTP %d", resp.StatusCode)
	}
	var rel struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel); err != nil {
		return "", fmt.Errorf("decode latest release: %w", err)
	}
	if strings.TrimSpace(rel.TagName) == "" {
		return "", errors.New("latest GitHub release has no tag_name")
	}
	return strings.TrimSpace(rel.TagName), nil
}

func updateEMXFromRelease(ctx context.Context, hc *http.Client, assetURL, checksumURL, assetName, exePath string) error {
	if runtime.GOOS == "windows" {
		return errs.New(errs.Unsupported, "Windows cannot replace a running executable in place; download %s manually and replace %s", assetURL, exePath)
	}
	checksumData, err := downloadReleaseBytes(ctx, hc, checksumURL, 1<<20)
	if err != nil {
		return fmt.Errorf("download checksums: %w", err)
	}
	archiveData, err := downloadReleaseBytes(ctx, hc, assetURL, 128<<20)
	if err != nil {
		return fmt.Errorf("download release archive: %w", err)
	}
	if err := verifyReleaseSHA256(checksumData, assetName, archiveData); err != nil {
		return err
	}
	binData, err := extractEMXBinary(assetName, archiveData)
	if err != nil {
		return err
	}
	return atomicReplaceFile(exePath, binData)
}

func downloadReleaseBytes(ctx context.Context, hc *http.Client, url string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "emx-update/"+Version)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response from %s exceeded %d bytes", url, maxBytes)
	}
	return data, nil
}

func verifyReleaseSHA256(checksumFile []byte, assetName string, data []byte) error {
	var want string
	for _, line := range strings.Split(string(checksumFile), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := filepath.Base(strings.TrimPrefix(fields[1], "*"))
		if name == assetName {
			want = strings.ToLower(fields[0])
			break
		}
	}
	if want == "" {
		return fmt.Errorf("checksums.txt does not list %s", assetName)
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if got != want {
		return fmt.Errorf("SHA-256 mismatch for %s: expected %s, got %s", assetName, want, got)
	}
	return nil
}

func extractEMXBinary(assetName string, archive []byte) ([]byte, error) {
	switch {
	case strings.HasSuffix(assetName, ".tar.gz"):
		gz, err := gzip.NewReader(bytes.NewReader(archive))
		if err != nil {
			return nil, fmt.Errorf("open gzip archive: %w", err)
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			hdr, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("read tar archive: %w", err)
			}
			if hdr.Typeflag == tar.TypeReg && filepath.Base(hdr.Name) == "emx" {
				return io.ReadAll(io.LimitReader(tr, 128<<20))
			}
		}
		return nil, fmt.Errorf("archive %s does not contain emx", assetName)
	case strings.HasSuffix(assetName, ".zip"):
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, fmt.Errorf("open zip archive: %w", err)
		}
		for _, zf := range zr.File {
			if base := filepath.Base(zf.Name); base == "emx.exe" || base == "emx" {
				rc, err := zf.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(io.LimitReader(rc, 128<<20))
			}
		}
		return nil, fmt.Errorf("archive %s does not contain emx", assetName)
	default:
		return nil, fmt.Errorf("unsupported archive format %s", assetName)
	}
}

func atomicReplaceFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".update-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}
