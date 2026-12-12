package e2e

import (
	"runtime"
	"testing"
)

func TestDoctorReportsWhenBackendHasNoChecks(t *testing.T) {
	got := promptJail(t, "doctor", "--backend", "podman", "--output", "json")
	want := invocation{
		stdout:   `{"error":{"code":"no_checks","message":"this version has no prerequisite checks for podman","details":["See \"prompt-jail doctor --backend podman --help\"."]}}` + "\n",
		exitCode: 1,
	}
	if got != want {
		t.Errorf("doctor = %v, want %v", got, want)
	}
}

func TestSetupDryRunReportsWhenBackendHasNoChecks(t *testing.T) {
	got := promptJail(t, "setup", "--backend", "podman", "--dry-run", "--yes", "--output", "json")
	want := invocation{
		stdout:   `{"error":{"code":"no_checks","message":"this version has no prerequisite checks for podman","details":["See \"prompt-jail setup --backend podman --help\"."]}}` + "\n",
		exitCode: 1,
	}
	if got != want {
		t.Errorf("setup --dry-run = %v, want %v", got, want)
	}
}

func TestSetupDefaultsToTheBackendForTheOperatingSystem(t *testing.T) {
	var name string
	switch runtime.GOOS {
	case "linux":
		name = "podman"
	case "windows":
		name = "wslc"
	default:
		t.Skip("this operating system has no default setup backend")
	}
	got := promptJail(t, "setup", "--dry-run", "--output", "json")
	if want := promptJail(t, "setup", "--dry-run", "--output", "json", "--backend", name); got != want {
		t.Errorf("setup --dry-run = %v, want %v", got, want)
	}
}
