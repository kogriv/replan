package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestCIWorkflowRunsTheHardeningChecks(t *testing.T) {
	root := filepath.Join("..", "..")
	ci := readFileString(t, filepath.Join(root, ".github", "workflows", "ci.yml"))
	pin := strings.TrimSpace(readFileString(t, filepath.Join(root, ".release-go-version")))
	const ciJobs = 4
	if strings.Count(ci, "go-version:") != ciJobs || strings.Count(ci, `go-version: "`+pin+`"`) != ciJobs {
		t.Errorf("ci.yml must pin Go %s in all %d jobs", pin, ciJobs)
	}
	for _, phrase := range []string{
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
	remaining := release
	for _, phrase := range []string{
		`REPLAN_RELEASE_VERSION: ${{ inputs.tag || github.ref_name }}`,
		`REPLAN_RELEASE_VERSION: ${{ inputs.tag || github.ref_name }}`,
		`ref: ${{ inputs.tag && format('refs/tags/{0}', inputs.tag) || github.sha }}`,
		"fetch-depth: 0",
		"id: toolchain",
		`WORKFLOW_SHA: ${{ github.workflow_sha }}`,
		"for file in release_go.py legacy-release-go.tsv; do",
		`git show "$WORKFLOW_SHA:scripts/lib/$file" > "$resolver/$file"`,
		`python3 "$resolver/release_go.py" tag "$REPLAN_RELEASE_VERSION"`,
		`echo "version=$version" >> "$GITHUB_OUTPUT"`,
		`go-version: ${{ steps.toolchain.outputs.version }}`,
		`EXPECTED_GO: ${{ steps.toolchain.outputs.version }}`,
		`python3 "$RUNNER_TEMP/release-go/release_go.py" check "$EXPECTED_GO"`,
		"run: go test ./...",
		"scripts/build-release.sh | tee",
		"id: compare",
		`diff "$RUNNER_TEMP/published/SHA256SUMS" "$RUNNER_TEMP/release/SHA256SUMS"`,
		`echo "matched=true" >> "$GITHUB_OUTPUT"`,
		"if: github.event_name == 'push' || (inputs.attest && steps.compare.outputs.matched == 'true')",
		"uses: actions/attest-build-provenance@v2",
		`${{ runner.temp }}/release/replan_*`,
		`${{ runner.temp }}/release/SHA256SUMS`,
	} {
		_, after, found := strings.Cut(remaining, phrase)
		if !found {
			t.Fatalf("release.yml must contain %q in release workflow order", phrase)
		}
		remaining = after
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
