package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestCIWorkflowRunsTheHardeningChecks(t *testing.T) {
	root := filepath.Join("..", "..")
	ci := readFileString(t, filepath.Join(root, ".github", "workflows", "ci.yml"))
	for _, phrase := range []string{
		`go-version: "1.26.12"`,
		"go test -race ./...",
		"GOOS: windows",
		"go test -c -o",
		"govulncheck@v1.10.0",
		"-run 'WhenTJ3Available$'",
		"TaskJuggler tests skipped",
	} {
		if !strings.Contains(ci, phrase) {
			t.Errorf("ci.yml does not contain %q", phrase)
		}
	}
	if strings.Contains(ci, "go-version-file:") {
		t.Errorf("ci.yml still takes its Go version from go.mod")
	}

	release := readFileString(t, filepath.Join(root, ".github", "workflows", "release.yml"))
	testAt := strings.Index(release, "run: go test ./...")
	buildAt := strings.Index(release, "scripts/build-release.sh | tee")
	if testAt < 0 || buildAt < 0 || testAt > buildAt {
		t.Fatalf("release.yml must run go test ./... before scripts/build-release.sh")
	}
	if !strings.Contains(release, `go-version: "1.24.1"`) {
		t.Fatalf("release.yml must keep building archives with Go 1.24.1")
	}
	if !strings.Contains(release, "GOTOOLCHAIN: local") {
		t.Fatalf("release.yml must keep GOTOOLCHAIN=local")
	}
	if strings.Contains(release, "go test -race") {
		t.Fatalf("the release job must not bill a second race run")
	}

	source := readFileString(t, "main_test.go")
	const marker = "WhenTJ3Available(t *testing.T)"
	if n := strings.Count(source, marker); n != 15 {
		t.Fatalf("TaskJuggler tests = %d, want 15", n)
	}
}
