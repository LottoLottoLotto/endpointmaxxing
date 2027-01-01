package runtime

import (
	"os"
	"path/filepath"
	"strings"
)

// MissingPaths returns the local files and directories that the plan's command names and that do not exist: bind
// mounts of a container (docker would silently create an empty directory in their place), arguments otherwise.
// Directories that the plan's own mkdir creates before the launch do not count, nor does "/x": more likely a
// URL prefix than a path.
func (p *Plan) MissingPaths() []string {
	if len(p.Argv) == 0 {
		return nil
	}
	created := map[string]bool{}
	for _, c := range p.Prepare {
		if len(c) > 0 && filepath.Base(c[0]) == "mkdir" {
			for _, a := range c[1:] {
				created[filepath.Clean(a)] = true
			}
		}
	}
	var missing []string
	seen := map[string]bool{}
	check := func(path string) {
		if !filepath.IsAbs(path) {
			return
		}
		path = filepath.Clean(path)
		if filepath.Dir(path) == filepath.Dir(filepath.Dir(path)) || created[path] || seen[path] {
			return
		}
		seen[path] = true
		if _, err := os.Stat(path); os.IsNotExist(err) {
			missing = append(missing, path)
		}
	}
	bin := filepath.Base(p.Argv[0])
	container := bin == "docker" || bin == "podman"
	for i, a := range p.Argv[1:] {
		if !container {
			if name, value, ok := strings.Cut(a, "="); ok && strings.HasPrefix(name, "-") {
				a = value
			}
			check(a)
			continue
		}
		flag := p.Argv[i] // the argument before a
		if name, value, ok := strings.Cut(a, "="); ok && (name == "-v" || name == "--volume" || name == "--mount") {
			flag, a = name, value
		}
		switch flag {
		case "-v", "--volume":
			drive := filepath.VolumeName(a) // C: on Windows
			if host, _, ok := strings.Cut(a[len(drive):], ":"); ok {
				check(drive + host)
			}
		case "--mount":
			for _, field := range strings.Split(a, ",") {
				if k, v, _ := strings.Cut(field, "="); k == "source" || k == "src" {
					check(v)
				}
			}
		}
	}
	return missing
}
