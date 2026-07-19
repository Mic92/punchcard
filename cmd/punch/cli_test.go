package main

import (
	"strings"
	"testing"
)

func TestUnknownCommandFailsWithUsageError(t *testing.T) {
	t.Parallel()

	var stdout, stderr strings.Builder

	code := run([]string{"frobnicate"}, &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("exit code = %d, want %d", code, exitUsage)
	}

	if !strings.Contains(stderr.String(), "unknown command") {
		t.Errorf("expected unknown command error, got:\n%s", stderr.String())
	}
}

func TestStartRequiresDescription(t *testing.T) {
	t.Parallel()

	var stdout, stderr strings.Builder

	code := run([]string{"start"}, &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("exit code = %d, want %d", code, exitUsage)
	}

	if !strings.Contains(stderr.String(), "description is required") {
		t.Errorf("expected description error, got:\n%s", stderr.String())
	}
}

func TestCommandsFailWithoutConfiguration(t *testing.T) {
	t.Setenv("PUNCHCARD_URL", "")
	t.Setenv("PUNCHCARD_TOKEN", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	var stdout, stderr strings.Builder

	code := run([]string{"status"}, &stdout, &stderr)
	if code != exitError {
		t.Fatalf("exit code = %d, want %d", code, exitError)
	}

	if !strings.Contains(stderr.String(), "punch setup") {
		t.Errorf("expected setup hint, got:\n%s", stderr.String())
	}
}
