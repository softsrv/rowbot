// Offline unit fixture for make vulncheck; Go's ./... skips testdata, so make
// test (and CI's check job through it) runs it explicitly:
// go test ./scripts/testdata/vulncheck -run '^TestVulncheck$'.
// It needs GNU timeout, as the recipe does, and skips on hosts without it.
package vulncheck

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestVulncheck(t *testing.T) {
	// The recipe uses GNU timeout's --verbose and --kill-after (claim 4.4 is
	// scoped to hosts that have it); stock macOS does not. CI must not skip.
	if out, err := exec.Command("timeout", "--version").Output(); err != nil || !strings.Contains(string(out), "GNU coreutils") {
		if os.Getenv("CI") != "" {
			t.Fatalf("GNU timeout is required on CI and was not found on PATH: %v", err)
		}
		t.Skip("make vulncheck needs GNU timeout (coreutils), not found on PATH; skipping")
	}
	makefile, err := os.ReadFile("../../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	pin := regexp.MustCompile(`(?m)^GOVULNCHECK_VERSION[ \t]*:=[ \t]*(v[^\s]+)[ \t]*$`)
	matches := pin.FindAllStringSubmatch(string(makefile), -1)
	if len(matches) != 1 {
		t.Fatal("expected one literal GOVULNCHECK_VERSION pin in Makefile")
	}

	const fakeGo = `#!/bin/sh
if [ "$#" -ne 5 ] || [ "$1" != run ] ||
   [ "$2" != "golang.org/x/vuln/cmd/govulncheck@$WANT_VERSION" ] ||
   [ "$3" != -db ] || [ "$4" != https://vuln.go.dev ] || [ "$5" != ./... ]; then
    printf 'unexpected go arguments: %s\n' "$*" >&2
    exit 99
fi
if [ "$SCAN_EXIT" -eq 0 ]; then
    printf '%s\n' "$SCAN_RESULT"
else
    printf '%s\n' "$SCAN_RESULT" >&2
fi
exit "$SCAN_EXIT"
`
	for _, tc := range []struct {
		name, scanExit, diagnostic string
		repin                      bool
	}{
		{"clean", "0", "No vulnerabilities found", false},
		{"finding", "3", "Vulnerability found in a called function", false},
		{"database-error", "1", "Vulnerability database unavailable", false},
		{"updated-pin", "0", "No vulnerabilities found", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			version, contents := matches[0][1], makefile
			if tc.repin {
				version = "v99.98.97"
				contents = pin.ReplaceAll(makefile, []byte("GOVULNCHECK_VERSION := "+version))
			}
			write := func(name string, data []byte, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), data, mode); err != nil {
					t.Fatal(err)
				}
			}
			write("Makefile", contents, 0644)
			write("go", []byte(fakeGo), 0755)
			write("vulncheck", nil, 0644) // A file with the target name must not skip the scan.

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "make", "vulncheck")
			cmd.Dir = dir
			cmd.Env = append(cmd.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"WANT_VERSION="+version, "SCAN_EXIT="+tc.scanExit, "SCAN_RESULT="+tc.diagnostic)
			out, err := cmd.CombinedOutput()
			if tc.scanExit == "0" {
				if err != nil {
					t.Fatalf("clean scan failed: %v\n%s", err, out)
				}
			} else {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 2 {
					t.Fatalf("want make recipe failure (exit 2), got %v\n%s", err, out)
				}
			}
			if !strings.Contains(string(out), "\n"+tc.diagnostic+"\n") {
				t.Fatalf("missing scan diagnostic %q:\n%s", tc.diagnostic, out)
			}
		})
	}
}
