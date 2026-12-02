package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPathInsideProjectResolvesSymlinks(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	if err := os.MkdirAll(filepath.Join(project, "reports"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	into := filepath.Join(root, "into-project")
	if err := os.Symlink(filepath.Join(project, "reports"), into); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(root, "dangling-into-project")
	if err := os.Symlink(filepath.Join(project, "reports", "not-yet"), dangling); err != nil {
		t.Fatal(err)
	}
	relativeInto := filepath.Join(root, "relative-into-project")
	if err := os.Symlink(filepath.Join("project", "reports"), relativeInto); err != nil {
		t.Fatal(err)
	}
	projectLink := filepath.Join(root, "project-link")
	if err := os.Symlink(project, projectLink); err != nil {
		t.Fatal(err)
	}
	outLink := filepath.Join(root, "to-outside")
	if err := os.Symlink(outside, outLink); err != nil {
		t.Fatal(err)
	}
	insideEscape := filepath.Join(project, "escape")
	if err := os.Symlink(outside, insideEscape); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		project string
		output  string
		inside  bool
	}{
		{name: "output symlink into the project", project: project, output: filepath.Join(into, "dashboard"), inside: true},
		{name: "dangling output symlink into the project", project: project, output: filepath.Join(dangling, "index.html"), inside: true},
		{name: "relative output symlink into the project", project: project, output: filepath.Join(relativeInto, "dashboard"), inside: true},
		{name: "symlinked project and real output", project: projectLink, output: filepath.Join(project, "reports", "dashboard"), inside: true},
		{name: "relative output under a symlinked project", project: projectLink, output: filepath.Join("reports", "dashboard"), inside: true},
		{name: "symlink leaving the project", project: project, output: filepath.Join(outLink, "dashboard"), inside: false},
		{name: "symlink inside the project pointing out", project: project, output: filepath.Join(insideEscape, "dashboard"), inside: false},
		{name: "ordinary path inside", project: project, output: filepath.Join(project, "reports", "dashboard"), inside: true},
		{name: "ordinary path outside", project: project, output: outside, inside: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := pathInsideProject(tc.project, tc.output); got != tc.inside {
				t.Fatalf("pathInsideProject(%q, %q) = %t, want %t", tc.project, tc.output, got, tc.inside)
			}
		})
	}
}

func TestOutputGuardFollowsSymlinks(t *testing.T) {
	project := copyCmdProjectFixture(t)
	const scenarioID = "scenario.task-op-1234-reassign-petr"

	t.Run("scenario output symlink into the project", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "reports-link")
		if err := os.Symlink(filepath.Join(project, "reports"), link); err != nil {
			t.Fatal(err)
		}
		stdout, stderr := tempOutputFiles(t)
		code := runReportDashboard([]string{
			"--project", project,
			"--week", "2026-W28",
			"--scenario", scenarioID,
			"--output", filepath.Join(link, "what-if"),
			"--format", "html",
		}, stdout, stderr)
		if code != exitInvalidUsage {
			t.Fatalf("exit = %d; stdout=%s stderr=%s", code, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
		}
		env := readCLIEnvelope(t, stdout.Name())
		if !hasDiagnosticCode(env.Errors, "scenario_report_write") {
			t.Fatalf("errors = %#v", env.Errors)
		}
		if _, err := os.Stat(filepath.Join(project, "reports", "what-if")); !os.IsNotExist(err) {
			t.Fatalf("what-if report was written through the symlink: %v", err)
		}
	})

	t.Run("scenario output with a symlinked project", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "project-link")
		if err := os.Symlink(project, link); err != nil {
			t.Fatal(err)
		}
		output := filepath.Join(project, "reports", "what-if")
		stdout, stderr := tempOutputFiles(t)
		code := runReportDashboard([]string{
			"--project", link,
			"--week", "2026-W28",
			"--scenario", scenarioID,
			"--output", output,
			"--format", "html",
		}, stdout, stderr)
		if code != exitInvalidUsage {
			t.Fatalf("exit = %d; stdout=%s stderr=%s", code, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
		}
		env := readCLIEnvelope(t, stdout.Name())
		if !hasDiagnosticCode(env.Errors, "scenario_report_write") {
			t.Fatalf("errors = %#v", env.Errors)
		}
		if _, err := os.Stat(output); !os.IsNotExist(err) {
			t.Fatalf("what-if report was written through the symlinked project: %v", err)
		}
	})

	t.Run("bindings output symlink into the project", func(t *testing.T) {
		bindings := writeCLIBindings(t, "task.op.1234", "92")
		link := filepath.Join(t.TempDir(), "reports-link")
		if err := os.Symlink(filepath.Join(project, "reports"), link); err != nil {
			t.Fatal(err)
		}
		stdout, stderr := tempOutputFiles(t)
		code := run([]string{
			"report", "dashboard",
			"--project", project,
			"--bindings", bindings,
			"--output", filepath.Join(link, "private"),
			"--format", "json",
		}, stdout, stderr)
		if code != exitInvalidUsage {
			t.Fatalf("exit = %d; stdout=%s stderr=%s", code, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
		}
		env := readCLIEnvelope(t, stdout.Name())
		if !hasDiagnosticCode(env.Errors, bindingsOutputCode) {
			t.Fatalf("errors = %#v", env.Errors)
		}
		if _, err := os.Stat(filepath.Join(project, "reports", "private")); !os.IsNotExist(err) {
			t.Fatalf("bindings report was written through the symlink: %v", err)
		}
	})
}
