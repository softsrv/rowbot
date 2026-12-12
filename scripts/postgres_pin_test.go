package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// literalHashInCall returns the first Makefile line holding an unescaped #
// inside a $(...) or ${...} call outside a recipe. Make before 4.3 (macOS
// ships 3.81) starts a comment there and cuts the call off; CI's make 4.3+
// cannot show it, so this check does.
func literalHashInCall(makefile string) (int, string, bool) {
	lines := strings.Split(makefile, "\n")
	for i := 0; i < len(lines); i++ {
		first, logical := i, lines[i]
		for strings.HasSuffix(logical, "\\") && i+1 < len(lines) {
			i++
			logical = logical[:len(logical)-1] + "\n" + lines[i]
		}
		if strings.HasPrefix(logical, "\t") || strings.HasPrefix(strings.TrimSpace(logical), "#") {
			continue // Recipes go to the shell verbatim; comment lines are comments.
		}
		var closers []byte
		for j := 0; j < len(logical); j++ {
			c := logical[j]
			switch {
			case c == '\\' && j+1 < len(logical):
				j++ // An escaped character, \# included, is literal on every make.
			case c == '$' && j+1 < len(logical) && logical[j+1] == '$':
				j++
			case c == '$' && j+1 < len(logical) && (logical[j+1] == '(' || logical[j+1] == '{'):
				closers = append(closers, map[byte]byte{'(': ')', '{': '}'}[logical[j+1]])
				j++
			case len(closers) > 0 && c == closers[len(closers)-1]:
				closers = closers[:len(closers)-1]
			case len(closers) > 0 && (c == '(' && closers[len(closers)-1] == ')' || c == '{' && closers[len(closers)-1] == '}'):
				closers = append(closers, closers[len(closers)-1])
			case len(closers) > 0 && c == '#':
				return first + 1, lines[first], true
			case len(closers) == 0 && c == '#':
				j = len(logical) // The rest is a comment on every make.
			}
		}
	}
	return 0, "", false
}

func TestMakefileCallsHaveNoLiteralHash(t *testing.T) {
	for _, tc := range []struct {
		name, makefile string
		found          bool
	}{
		{"shell call", "X = $(shell awk '/[#]/')\n", true},
		{"brace call", "X = ${shell echo #}\n", true},
		{"nested call", "X = $(or $(shell echo a#b),y)\n", true},
		{"continued call", "X = $(shell awk '\\\n  /[^#]/ ')\n", true},
		{"inside parens in call", "X = $(shell echo (a#))\n", true},
		{"escaped hash", "H := \\#\nX = $(shell echo \\#)\n", false},
		{"hash variable", "X = $(shell awk '/[^$(HASH)]/')\n", false},
		{"trailing comment", "X := $(Y) # note\n", false},
		{"comment line", "# $(shell echo #)\n", false},
		{"recipe", "t:\n\t@echo $(X) '#' $$(echo '#')\n", false},
		{"make-escaped dollar", "X = $$(echo) # comment\n", false},
	} {
		if _, _, got := literalHashInCall(tc.makefile); got != tc.found {
			t.Errorf("%s: literal hash found = %v, want %v", tc.name, got, tc.found)
		}
	}
	if line, text, found := literalHashInCall(readPinFixture(t, "../Makefile")); found {
		t.Fatalf("Makefile:%d has a literal # inside a function call; make before 4.3 reads it as a comment. Use $(HASH):\n%s", line, text)
	}
}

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
