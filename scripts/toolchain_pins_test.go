package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestDockerGoToolchainGuard(t *testing.T) {
	dockerfile := readPinFixture(t, "../Dockerfile")
	stages := regexp.MustCompile(`(?mi)^FROM [^\n]+\n`).FindAllStringIndex(dockerfile, -1)
	if len(stages) < 2 || !strings.HasSuffix(dockerfile[stages[0][0]:stages[0][1]], " AS builder\n") {
		t.Fatal("Dockerfile is missing the initial builder stage")
	}
	builder := dockerfile[stages[0][1]:stages[1][0]]
	// Extract the actual shell-form RUN immediately before the module download.
	guard := regexp.MustCompile(`(?m)^RUN ((?:[^\n]*\\\n)*[^\n]*)\nRUN go mod download$`).FindStringSubmatchIndex(builder)
	if guard == nil {
		t.Fatal("Dockerfile is missing a guard RUN before go mod download")
	}
	builderEnv := regexp.MustCompile(`(?m)^ENV GOTOOLCHAIN=(\S+)$`).FindAllStringSubmatch(builder[:guard[0]], -1)
	if len(builderEnv) != 1 || builderEnv[0][1] != "local" {
		t.Fatal("Docker builder must set GOTOOLCHAIN=local before running the guard")
	}

	module := readPinFixture(t, "../go.mod")
	directive := regexp.MustCompile(`(?m)^toolchain (go[0-9]+\.[0-9]+\.[0-9]+)$`).FindStringSubmatch(module)
	if directive == nil {
		t.Fatal("go.mod is missing an exact toolchain patch")
	}
	expected := directive[1]
	series := expected[:strings.LastIndexByte(expected, '.')]
	wrong := series + ".0"
	if wrong == expected {
		wrong = series + ".1"
	}
	const invalidDirective = "Docker Go version: go.mod must declare one exact toolchain patch"
	for _, tc := range []struct {
		name, module, bundled, diagnostic string
	}{
		{"matching patch", module, expected, ""},
		{"wrong bundled patch", module, wrong, "Docker Go version: builder bundles " + wrong + ", but go.mod requires " + expected},
		{"missing directive", strings.Replace(module, directive[0], "", 1), expected, invalidDirective},
		{"duplicate directive", module + "\n" + directive[0] + "\n", expected, invalidDirective},
		{"minor without patch", strings.Replace(module, directive[0], "toolchain "+series, 1), expected, invalidDirective},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writePinFixture(t, filepath.Join(dir, "go.mod"), tc.module, 0600)
			// Control what the builder's Go reports. Host tools such as mise can
			// pick a different binary in response to the fixture's go.mod.
			writePinFixture(t, filepath.Join(dir, "go"), `#!/bin/sh
[ "$GOTOOLCHAIN" = local ] && [ "$#" -eq 2 ] && [ "$1" = env ] && [ "$2" = GOVERSION ] || exit 99
printf '%s\n' "$BUNDLED_GO_VERSION"
`, 0700)
			cmd := exec.CommandContext(t.Context(), "sh", "-c", builder[guard[2]:guard[3]])
			cmd.Dir = dir
			cmd.Env = append(cmd.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"GOTOOLCHAIN="+builderEnv[0][1], "BUNDLED_GO_VERSION="+tc.bundled)
			out, err := cmd.CombinedOutput()
			if tc.diagnostic == "" {
				if err != nil {
					t.Fatalf("guard rejected matching Go patch: %v\n%s", err, out)
				}
			} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 || !strings.Contains(string(out), tc.diagnostic) {
				t.Fatalf("guard should exit 1 with %q; got %v\n%s", tc.diagnostic, err, out)
			}
		})
	}
}

func readPinFixture(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writePinFixture(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}
