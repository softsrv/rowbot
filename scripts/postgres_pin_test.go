package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSharedPostgresImagePin(t *testing.T) {
	const workflowPath = ".github/workflows/ci.yml"
	workflow := readPinFixture(t, "../"+workflowPath)
	makefile := readPinFixture(t, "../Makefile")
	pin := regexp.MustCompile(`^postgres:16\.[0-9]+-alpine[0-9]+\.[0-9]+@sha256:[0-9a-f]{64}$`)

	// Read the service field independently of the Makefile reader. This is
	// the checked-in block form, not a general-purpose YAML parser.
	start, end := 0, len(workflow)
	for i, key := range []string{"jobs", "check", "services", "postgres"} {
		indent := strings.Repeat("  ", i)
		headers := regexp.MustCompile(`(?m)^`+indent+key+`:\n`).FindAllStringIndex(workflow[start:end], -1)
		if len(headers) != 1 {
			t.Fatalf("CI workflow must have one %s mapping at its expected nesting", key)
		}
		start += headers[0][1]
		next := regexp.MustCompile(`(?m)^` + indent + `[^ \t\n#]`).FindStringIndex(workflow[start:end])
		if next != nil {
			end = start + next[0]
		}
	}
	fields := regexp.MustCompile(`(?m)^ {8}image: (\S+)$`).FindAllStringSubmatchIndex(workflow[start:end], -1)
	if len(fields) != 1 {
		t.Fatal("CI workflow must have one check.services.postgres.image field")
	}
	field := fields[0]
	line, image := workflow[start+field[0]:start+field[1]], workflow[start+field[2]:start+field[3]]
	if !pin.MatchString(image) {
		t.Fatalf("CI check.services.postgres.image must be an exact PostgreSQL 16 Alpine digest pin, got %q", image)
	}
	updated := strings.Repeat("0", 64)
	if strings.HasSuffix(image, updated) {
		updated = strings.Repeat("1", 64)
	}
	updated = image[:len(image)-64] + updated

	const diagnostic = "test-db-up: expected one literal digest-pinned check.services.postgres.image"
	for _, tc := range []struct {
		name, replacement, want string
	}{
		{"checked-in pin", line, image},
		{"follows changed CI pin", "        image: " + updated, updated},
		{"missing image", "", ""},
		{"duplicate image", line + "\n" + line, ""},
		{"nonliteral image", "        image: ${{ vars.POSTGRES_IMAGE }}", ""},
		{"floating image", "        image: postgres:16-alpine", ""},
		{"short digest", line[:len(line)-1], ""},
		{"nonhex digest", line[:len(line)-1] + "g", ""},
		{"wrong major", strings.Replace(line, "postgres:16.", "postgres:17.", 1), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, workflowPath)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			writePinFixture(t, path, workflow[:start+field[0]]+tc.replacement+workflow[start+field[1]:], 0600)
			writePinFixture(t, filepath.Join(dir, "Makefile"), makefile, 0600)
			cmd := exec.CommandContext(t.Context(), "make", "-n", "test-db-up")
			cmd.Dir = dir
			// The default is under test, not inherited make flags or overrides.
			cmd.Env = append(cmd.Environ(), "MAKEFLAGS=", "MFLAGS=", "GNUMAKEFLAGS=", "MAKEFILES=")
			out, err := cmd.CombinedOutput()
			if tc.want == "" {
				if _, ok := err.(*exec.ExitError); !ok || !strings.Contains(string(out), diagnostic) || strings.Contains(string(out), "docker run") {
					t.Fatalf("expected dry run to fail closed with %q; got %v\n%s", diagnostic, err, out)
				}
				return
			}
			if err != nil {
				t.Fatalf("make dry run failed: %v\n%s", err, out)
			}
			run := regexp.MustCompile(`(?m)^\s*docker run ((?:[^\n]*\\\n)*[^\n]*)`).FindStringSubmatch(string(out))
			if run == nil {
				t.Fatalf("dry run did not expand a docker run command:\n%s", out)
			}
			command, _, redirected := strings.Cut(run[1], ">/dev/null;")
			args := strings.Fields(command)
			if !redirected || len(args) == 0 || args[len(args)-1] != tc.want {
				t.Fatalf("expected docker run to select %q, got:\n%s", tc.want, run[0])
			}
		})
	}
}
