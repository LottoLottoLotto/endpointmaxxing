package runtime

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestMissingPaths(t *testing.T) {
	dir := t.TempDir()
	here, gone, cache := filepath.Join(dir, "here"), filepath.Join(dir, "gone"), filepath.Join(dir, "cache")
	if err := os.Mkdir(here, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		argv []string
		want []string
	}{
		"arguments":        {[]string{"/bin/bash", here, "--model-dir", gone, "--again=" + gone, "--cache", cache}, []string{gone}},
		"not paths":        {[]string{"/bin/bash", "--prefix", "/v1", "--name", "org/model", "--url=http://x/y"}, nil},
		"container mounts": {[]string{"/usr/bin/docker", "run", "-v", here + ":/a:ro", "-v", gone + ":/b", "-v", cache + ":/c", "-v", "volume:/d"}, []string{gone}},
		"container inside": {[]string{"docker", "run", "--entrypoint", "/opt/no/python", "image", "--model", "/model/no/such"}, nil},
		"other mounts":     {[]string{"podman", "run", "--volume=" + gone + ":/b", "--mount", "type=bind,source=" + filepath.Join(gone, "x") + ",target=/y"}, []string{gone, filepath.Join(gone, "x")}},
		"empty":            {nil, nil},
	} {
		p := &Plan{Argv: c.argv, Prepare: [][]string{{"mkdir", "-p", cache}}}
		if got := p.MissingPaths(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
