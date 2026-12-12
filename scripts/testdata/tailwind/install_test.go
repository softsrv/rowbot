package tailwind_test

import (
	"os/exec"
	"testing"
)

func runInstallerFixture(t *testing.T, fixture string) {
	t.Helper()
	out, err := exec.Command("sh", "../../test-tailwind-docker.sh", fixture).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", fixture, err, out)
	}
}

func TestTailwindInstall(t *testing.T) {
	runInstallerFixture(t, "success")
}

func TestTailwindLocalFailures(t *testing.T) {
	runInstallerFixture(t, "local-failures")
}

func TestTailwindDockerFailures(t *testing.T) {
	runInstallerFixture(t, "docker-failures")
}

func TestTailwindDockerPins(t *testing.T) {
	runInstallerFixture(t, "docker-pins")
}
