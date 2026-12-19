package scripts_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestLegacyReleaseTargetsAbsent(t *testing.T) {
	root := "."
	if _, err := os.Stat("Makefile"); os.IsNotExist(err) {
		root = ".." // `go test ./...` runs from scripts/.
	}
	data, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	// Fail before invoking make if either former rule is restored.
	legacyRule := regexp.MustCompile(`(?m)^[ \t]*(release|v%)[ \t]*:`)
	if rule := legacyRule.Find(data); rule != nil {
		t.Fatalf("root Makefile still declares legacy rule %q", rule)
	}

	for _, target := range []string{"release", "v1.2.3"} {
		t.Run(target, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			// Dry-run the real target resolution. Block the shell as well: make
			// can execute recipes marked recursive even with --just-print.
			cmd := exec.CommandContext(ctx, "make", "--just-print", "--file=Makefile", "SHELL=/bin/false", "--", target)
			cmd.Dir = root
			cmd.Env = append(cmd.Environ(), "LC_ALL=C", "MAKEFLAGS=", "MFLAGS=", "GNUMAKEFLAGS=", "MAKEFILES=")
			out, err := cmd.CombinedOutput()
			// GNU make 3.81 uses a backtick for the opening quote.
			diagnostic := strings.ReplaceAll(string(out), "`", "'")
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 ||
				!strings.Contains(diagnostic, "No rule to make target '"+target+"'.") {
				t.Fatalf("make must reject %q as an unknown target; got %v\n%s", target, err, out)
			}
		})
	}
}

func TestReleaseWorkflow(t *testing.T) {
	t.Run("MainPushCI", func(t *testing.T) {
		ci := readReleaseWorkflow(t, "ci.yml")
		wantWorkflowBlock(t, ci, "name", "CI")
		wantWorkflowBlock(t, workflowBlock(t, ci, "on"), "push", "\nbranches:\n  - main")
	})

	release := readReleaseWorkflow(t, "release.yml")
	t.Run("Trigger", func(t *testing.T) {
		wantWorkflowBlock(t, release, "on", "\nworkflow_run:\n  workflows: [CI]\n  types: [completed]\n  branches: [main]")
	})

	jobs := workflowBlock(t, release, "jobs")
	job := workflowBlock(t, jobs, "build-and-deploy")
	if jobs != "\nbuild-and-deploy:"+strings.ReplaceAll(job, "\n", "\n  ") {
		t.Fatal("Release must have only the guarded build-and-deploy job")
	}
	steps := releaseWorkflowSteps(t, job)
	const (
		sha      = "${{ steps.commit.outputs.sha }}"
		image    = "${{ secrets.DOCKER_USERNAME }}/${{ env.IMAGE_NAME }}"
		shaImage = image + ":" + sha
		// Cloud Run pulls the pushed tag through the Artifact Registry
		// remote repository that proxies Docker Hub, not via mirror.gcr.io.
		deployImage = "us-central1-docker.pkg.dev/softsrv-206519/dockerhub/" + shaImage
	)

	t.Run("CommitImage", func(t *testing.T) {
		wantWorkflowBlock(t, job, "if", `>-
github.event.workflow_run.conclusion == 'success' &&
github.event.workflow_run.event == 'push' &&
github.event.workflow_run.head_repository.full_name == github.repository`)
		wantWorkflowBlock(t, workflowBlock(t, release, "env"), "IMAGE_NAME", "rowbot")

		commit := steps[0]
		wantWorkflowBlock(t, commit, "id", "commit")
		wantWorkflowBlock(t, workflowBlock(t, commit, "env"), "HEAD_SHA", "${{ github.event.workflow_run.head_sha }}")
		wantWorkflowBlock(t, commit, "run", `echo "sha=$HEAD_SHA" >> "$GITHUB_OUTPUT"`)

		checkout := steps[1]
		wantWorkflowAction(t, checkout, "actions/checkout")
		wantWorkflowBlock(t, workflowBlock(t, checkout, "with"), "ref", sha)

		build, remaining := takeReleaseStep(t, steps[3:], "Build and push")
		wantWorkflowAction(t, build, "docker/build-push-action")
		buildInputs := workflowBlock(t, build, "with")
		wantWorkflowBlock(t, buildInputs, "context", ".")
		wantWorkflowBlock(t, buildInputs, "push", "true")
		wantWorkflowBlock(t, buildInputs, "tags", "|\n"+shaImage+"\n"+image+":latest")

		render, remaining := takeReleaseStep(t, remaining, "Render Cloud Run service YAML")
		wantWorkflowBlock(t, workflowBlock(t, render, "env"), "IMAGE", deployImage)
		wantWorkflowBlock(t, render, "run", `sed "s|__IMAGE__|${IMAGE}|" deploy/service.yaml > /tmp/service.yaml`)
		deploy, _ := takeReleaseStep(t, remaining, "Deploy to Cloud Run")
		wantWorkflowBlock(t, deploy, "run", "gcloud run services replace /tmp/service.yaml --region us-central1")
	})

	t.Run("StaleTip", func(t *testing.T) {
		wantWorkflowBlock(t, job, "concurrency", "\ngroup: release\ncancel-in-progress: false\nqueue: max")
		guard := steps[2]
		wantWorkflowBlock(t, guard, "id", "main-tip")
		wantWorkflowBlock(t, guard, "shell", "bash")
		wantWorkflowBlock(t, workflowBlock(t, guard, "env"), "HEAD_SHA", sha)
		wantWorkflowBlock(t, guard, "run", `|
main_ref=$(git ls-remote --exit-code origin refs/heads/main)
if [[ "${main_ref%%$'\t'*}" == "$HEAD_SHA" ]]; then
  echo "current=true" >> "$GITHUB_OUTPUT"
else
  echo "Skipping release: $HEAD_SHA is no longer the main tip."
  echo "current=false" >> "$GITHUB_OUTPUT"
fi`)
		// Check every subsequent step so that new steps cannot bypass the guard.
		for _, step := range steps[3:] {
			t.Run(workflowBlock(t, step, "name"), func(t *testing.T) {
				wantWorkflowBlock(t, step, "if", "steps.main-tip.outputs.current == 'true'")
			})
		}
	})
}

func readReleaseWorkflow(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(".github", "workflows", name)
	if _, err := os.Stat(".github"); os.IsNotExist(err) {
		path = filepath.Join("..", path) // `go test ./...` runs from scripts/.
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// workflowBlock reads a direct key in the checked-in two-space block form.
// Children are dedented by one level; blank lines and YAML comments are ignored.
// This is a configuration guard, not a general-purpose YAML parser.
func workflowBlock(t *testing.T, scope, key string) string {
	t.Helper()
	var body []string
	found, inBlock := false, false
	for line := range strings.SplitSeq(scope, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(line, key+":") {
			if found {
				t.Fatalf("duplicate direct key %q", key)
			}
			found, inBlock = true, true
			body = append(body, strings.TrimSpace(strings.TrimPrefix(line, key+":")))
		} else if inBlock {
			if child, ok := strings.CutPrefix(line, "  "); ok {
				body = append(body, child)
			} else {
				inBlock = false
			}
		}
	}
	if !found {
		t.Fatalf("missing direct key %q", key)
	}
	return strings.Join(body, "\n")
}

func wantWorkflowBlock(t *testing.T, scope, key, want string) {
	t.Helper()
	if got := workflowBlock(t, scope, key); got != want {
		t.Errorf("%s = %q, want %q", key, got, want)
	}
}

func releaseWorkflowSteps(t *testing.T, job string) []string {
	t.Helper()
	block := workflowBlock(t, job, "steps")
	entries := regexp.MustCompile(`(?m)^- `).Split(block, -1)
	if len(entries) < 5 || entries[0] != "\n" {
		t.Fatal("expected a steps sequence with commit, checkout, guard and release steps")
	}
	steps := entries[1:]
	for i, entry := range steps {
		steps[i] = strings.ReplaceAll(entry, "\n  ", "\n")
	}
	return steps
}

func takeReleaseStep(t *testing.T, steps []string, name string) (string, []string) {
	t.Helper()
	for i, step := range steps {
		if workflowBlock(t, step, "name") == name {
			return step, steps[i+1:]
		}
	}
	t.Fatalf("missing step %q in expected order", name)
	return "", nil
}

func wantWorkflowAction(t *testing.T, step, action string) {
	t.Helper()
	uses := workflowBlock(t, step, "uses")
	pattern := `^` + regexp.QuoteMeta(action) + `@[a-f0-9]{40}( # .*)?$`
	if !regexp.MustCompile(pattern).MatchString(uses) {
		t.Errorf("uses = %q, want SHA-pinned %s", uses, action)
	}
}
