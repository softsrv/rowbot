// Offline unit fixture for make daisyui-install; Go's ./... skips testdata, so
// make test (and CI's check job through it) runs it explicitly:
// go test -v ./scripts/testdata/daisyui -run TestDaisyUI
package daisyui

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const cssDir = "web/static/css"

var assets = [...]string{"daisyui.mjs", "daisyui-theme.mjs"}

// Replace only the GitHub transfer boundary; make, the recipe's shell,
// staging and SHA-256 verification are all real. Log accepted requests so
// a fixture rejection cannot be mistaken for an expected download error.
const fakeCurl = `#!/bin/sh
set -eu
[ "$#" -eq 9 ]
[ "$1 $2 $3 $4 $5 $6 $7" = '-q -fsSL --connect-timeout 10 --max-time 60 --output' ]
out=$8
url=$9
asset=${url##*/}
case "$asset" in daisyui.mjs|daisyui-theme.mjs) ;; *) exit 99 ;; esac
[ "$url" = "https://github.com/saadeghi/daisyui/releases/download/v5.7.4/$asset" ]
stage=${out%/*}
[ "${stage%/*}" = 'web/static/css' ]
[ "$stage" != "$out" ] && [ "$out" = "$stage/$asset" ]
[ -d "$stage" ] && [ ! -L "$stage" ]
# POSIX ls (not GNU stat -c) so stock macOS runs it too: owner rwx, no other bits.
case "$(ls -ld "$stage")" in drwx------*) ;; *) exit 98 ;; esac
printf '%s\n' "$asset" >> requests
if [ "$asset" = "$FAIL_ASSET" ]; then
    case "$FAIL_MODE" in
        partial) printf 'partial body' > "$out"; exit 18 ;;
        http) exit 22 ;;
        timeout) printf 'partial body' > "$out"; exit 28 ;;
        checksum) printf 'tampered body' > "$out"; exit 0 ;;
        *) exit 99 ;;
    esac
fi
cp "authentic/$asset" "$out"
`

func TestDaisyUIInstall(t *testing.T) {
	f := newFixture(t)
	f.refresh(t, "", "")
	f.checkAssets(t, true)
}

func TestDaisyUIRejectsFailedRefresh(t *testing.T) {
	for _, asset := range assets {
		for _, mode := range []string{"partial", "http", "timeout", "checksum"} {
			t.Run(asset+"/"+mode, func(t *testing.T) {
				f := newFixture(t)
				f.refresh(t, asset, mode)
				f.checkAssets(t, false)
			})
		}
	}
}

func TestDaisyUICleansStage(t *testing.T) {
	for _, asset := range assets {
		for _, mode := range []string{"partial", "http", "timeout", "checksum"} {
			t.Run(asset+"/"+mode, func(t *testing.T) {
				f := newFixture(t)
				f.refresh(t, asset, mode)
				f.checkStageClean(t)
			})
		}
	}
	t.Run("success", func(t *testing.T) {
		f := newFixture(t)
		f.refresh(t, "", "")
		f.checkStageClean(t)
	})
}

type fixture string

func newFixture(t *testing.T) fixture {
	t.Helper()
	root := "../../.."
	f := fixture(t.TempDir())
	for _, dir := range []string{cssDir, "bin", "authentic"} {
		if err := os.MkdirAll(f.path(dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, f.path("Makefile"), readFile(t, filepath.Join(root, "Makefile")), 0644)
	writeFile(t, f.path("bin", "curl"), []byte(fakeCurl), 0755)
	for _, asset := range assets {
		writeFile(t, f.path(cssDir, asset), oldBytes(asset), 0644)
		writeFile(t, f.path("authentic", asset), readFile(t, filepath.Join(root, cssDir, asset)), 0644)
	}
	return f
}

func (f fixture) refresh(t *testing.T, failAsset, mode string) {
	t.Helper()
	cmd := exec.Command("make", "daisyui-install")
	cmd.Dir = string(f)
	cmd.Env = append(os.Environ(), "MAKEFLAGS=", "GNUMAKEFLAGS=", "MAKEFILES=",
		"PATH="+f.path("bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FAIL_ASSET="+failAsset, "FAIL_MODE="+mode)
	out, err := cmd.CombinedOutput()
	if mode == "" {
		if err != nil {
			t.Fatalf("refresh failed: %v\n%s", err, out)
		}
	} else {
		if err == nil {
			t.Fatalf("refresh succeeded with %s failure for %s\n%s", mode, failAsset, out)
		}
		cause := "download failed"
		if mode == "checksum" {
			cause = "checksum verification failed"
		}
		if !strings.Contains(string(out), fmt.Sprintf("%s for %s", cause, failAsset)) {
			t.Fatalf("missing diagnostic for %s failure on %s\n%s", mode, failAsset, out)
		}
	}
	want := strings.Join(assets[:], "\n") + "\n"
	if failAsset == assets[0] {
		want = assets[0] + "\n"
	}
	if got := string(readFile(t, f.path("requests"))); got != want {
		t.Fatalf("accepted requests = %q, want %q\n%s", got, want, out)
	}
}

func (f fixture) checkAssets(t *testing.T, installed bool) {
	t.Helper()
	for _, asset := range assets {
		want := oldBytes(asset)
		if installed {
			want = readFile(t, f.path("authentic", asset))
		}
		if !bytes.Equal(readFile(t, f.path(cssDir, asset)), want) {
			t.Errorf("unexpected installed bytes for %s (successful refresh: %v)", asset, installed)
		}
	}
}

func (f fixture) checkStageClean(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(f.path(cssDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != assets[0] && entry.Name() != assets[1] {
			t.Errorf("unexpected entry after refresh: %s", entry.Name())
		}
	}
}

func (f fixture) path(parts ...string) string {
	return filepath.Join(append([]string{string(f)}, parts...)...)
}

func oldBytes(asset string) []byte { return []byte("old installed bytes: " + asset) }

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}
