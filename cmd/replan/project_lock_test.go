package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kogriv/replan/internal/storage/filestore"
)

func TestOpenProjectSyncDuringHTTP(t *testing.T) {
	t.Setenv("REPLAN_TEST_TOKEN", "offline")
	for _, change := range []string{"none", "pending", "tasks", "missing"} {
		t.Run(change, func(t *testing.T) {
			project := copyPlanningFixtureWithoutLock(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lock, err := acquireProjectWriteLock(project, time.Second)
				if err != nil {
					t.Errorf("writer blocked during HTTP: %v", err)
					return
				}
				defer lock.close()
				tasks := filepath.Join(project, "canonical", "tasks.yaml")
				switch change {
				case "pending":
					err = os.Mkdir(filepath.Join(project, ".replan", "commit-pending"), 0755)
				case "tasks":
					err = os.WriteFile(tasks, []byte("tasks: []\n"), 0644)
				case "missing":
					err = os.Remove(tasks)
				}
				if err != nil {
					t.Error(err)
				}
				fmt.Fprint(w, `{"_type":"Collection","total":0,"count":0,"_embedded":{"elements":[]}}`)
			}))
			defer server.Close()
			stdout, stderr := tempOutputFiles(t)
			args := []string{"import", "openproject", "-p", project, "--base-url", server.URL, "--project-id", "demo", "--token-env", "REPLAN_TEST_TOKEN"}
			code := run(args, stdout, stderr)
			env := readCLIEnvelope(t, stdout.Name())
			snapshots, err := filepath.Glob(filepath.Join(project, "imports", "openproject", "*", "*"))
			if err != nil || (code == exitSuccess) != (change == "none") || env.OK != (change == "none") || (len(snapshots) > 0) != (change == "none") {
				t.Fatalf("exit %d, snapshots %v, errors %+v", code, snapshots, env.Errors)
			}
			if change == "pending" && !hasDiagnosticCode(env.Errors, "interrupted_commit_pending") {
				t.Fatalf("errors = %+v", env.Errors)
			}
		})
	}
}

func TestConcurrentCLIWritersAreSerialized(t *testing.T) {
	const writers = 24
	project := copyCmdProjectFixture(t)

	type outcome struct {
		id     string
		exit   int
		stdout string
		stderr string
	}
	start := make(chan struct{})
	outcomes := make(chan outcome, writers)
	var group sync.WaitGroup
	for i := 0; i < writers; i++ {
		id := fmt.Sprintf("evidence.concurrent.%02d", i)
		group.Add(1)
		go func() {
			defer group.Done()
			stdout, stderr := tempOutputFiles(t)
			defer stdout.Close()
			defer stderr.Close()
			<-start
			exit := run([]string{
				"evidence", "add",
				"--project", project,
				"--id", id,
				"--type", "test_result",
				"--actor", "actor.human.operator",
				"--observed-at", "2026-10-30T12:00:00+07:00",
				"--summary", "Concurrent project writer regression test.",
				"--target", "task:task.op.1234",
				"--apply",
				"--format", "json",
			}, stdout, stderr)
			outcomes <- outcome{id: id, exit: exit, stdout: readFileString(t, stdout.Name()), stderr: readFileString(t, stderr.Name())}
		}()
	}
	close(start)
	group.Wait()
	close(outcomes)
	for result := range outcomes {
		if result.exit != exitSuccess {
			t.Errorf("writer %s exit = %d; stdout=%s stderr=%s", result.id, result.exit, result.stdout, result.stderr)
		}
	}
	if t.Failed() {
		return
	}

	workspace, diagnostics := filestore.New(project).Load(context.Background())
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == "error" {
			t.Fatalf("load diagnostic: %#v", diagnostic)
		}
	}
	evidenceIDs := make(map[string]bool, len(workspace.Evidence))
	for _, evidence := range workspace.Evidence {
		evidenceIDs[evidence.ID] = true
	}
	auditTargets := make(map[string]int, writers)
	for _, record := range workspace.AuditRecords {
		if record.Operation == "evidence_add" {
			auditTargets[record.TargetRef.ID]++
		}
	}
	for i := 0; i < writers; i++ {
		id := fmt.Sprintf("evidence.concurrent.%02d", i)
		if !evidenceIDs[id] {
			t.Errorf("missing evidence record %s", id)
		}
		if auditTargets[id] != 1 {
			t.Errorf("audit records targeting %s = %d, want 1", id, auditTargets[id])
		}
	}

	stdout, stderr := tempOutputFiles(t)
	defer stdout.Close()
	defer stderr.Close()
	if exit := run([]string{"validate", project, "--format", "json"}, stdout, stderr); exit != exitSuccess {
		t.Fatalf("validate exit = %d; stdout=%s stderr=%s", exit, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
	}
}

func TestProjectWriteLockTimeoutRefusesWithoutChangingProject(t *testing.T) {
	project := copyCmdProjectFixture(t)
	held, err := acquireProjectWriteLock(project, time.Second)
	if err != nil || held == nil {
		t.Fatalf("acquire held lock: lock=%v err=%v", held, err)
	}
	defer held.close()
	before := snapshotProjectFiles(t, project)
	t.Setenv("REPLAN_LOCK_TIMEOUT_SECONDS", "0.1")

	stdout, stderr := tempOutputFiles(t)
	defer stdout.Close()
	defer stderr.Close()
	exit := run([]string{
		"evidence", "add", "--project", project,
		"--id", "evidence.lock-timeout", "--type", "test_result",
		"--actor", "actor.human.operator", "--observed-at", "2026-10-30T12:00:00+07:00",
		"--summary", "Must not be written.", "--target", "task:task.op.1234",
		"--apply", "--format", "json",
	}, stdout, stderr)
	if exit != exitConflict {
		t.Fatalf("exit = %d, want %d; stdout=%s stderr=%s", exit, exitConflict, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
	}
	env := readCLIEnvelope(t, stdout.Name())
	if !hasDiagnosticCode(env.Errors, projectLockedCode) {
		t.Fatalf("errors = %#v, want %s", env.Errors, projectLockedCode)
	}
	if !strings.Contains(env.Errors[0].Message, filepath.FromSlash(projectWriteLockRelativePath)) {
		t.Fatalf("message %q does not name lock file", env.Errors[0].Message)
	}
	after := snapshotProjectFiles(t, project)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("project changed while lock was held")
	}
}

func TestDryRunDoesNotWaitForProjectWriteLock(t *testing.T) {
	project := copyCmdProjectFixture(t)
	held, err := acquireProjectWriteLock(project, time.Second)
	if err != nil || held == nil {
		t.Fatalf("acquire held lock: lock=%v err=%v", held, err)
	}
	defer held.close()
	t.Setenv("REPLAN_LOCK_TIMEOUT_SECONDS", "2")

	stdout, stderr := tempOutputFiles(t)
	defer stdout.Close()
	defer stderr.Close()
	started := time.Now()
	exit := run([]string{
		"evidence", "add", "--project", project,
		"--id", "evidence.dry-run-under-lock", "--type", "test_result",
		"--actor", "actor.human.operator", "--observed-at", "2026-10-30T12:00:00+07:00",
		"--summary", "Dry run must not wait.", "--target", "task:task.op.1234",
		"--dry-run", "--format", "json",
	}, stdout, stderr)
	if exit != exitSuccess {
		t.Fatalf("exit = %d; stdout=%s stderr=%s", exit, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
	}
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("dry run waited %s for held project lock", elapsed)
	}
}

func TestDryRunTextStillTakesTheProjectWriteLock(t *testing.T) {
	project := copyCmdProjectFixture(t)
	held, err := acquireProjectWriteLock(project, time.Second)
	if err != nil || held == nil {
		t.Fatalf("acquire held lock: lock=%v err=%v", held, err)
	}
	defer held.close()
	before := snapshotProjectFiles(t, project)
	t.Setenv("REPLAN_LOCK_TIMEOUT_SECONDS", "0.1")

	stdout, stderr := tempOutputFiles(t)
	defer stdout.Close()
	defer stderr.Close()
	exit := run([]string{
		"evidence", "add", "--project", project,
		"--id", "evidence.dry-run-text", "--type", "test_result",
		"--actor", "actor.human.operator", "--observed-at", "2026-10-30T12:00:00+07:00",
		"--summary", "--dry-run", "--target", "task:task.op.1234",
		"--apply", "--format", "json",
	}, stdout, stderr)
	if exit != exitConflict {
		t.Fatalf("exit = %d, want %d; stdout=%s stderr=%s", exit, exitConflict, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
	}
	env := readCLIEnvelope(t, stdout.Name())
	if !hasDiagnosticCode(env.Errors, projectLockedCode) {
		t.Fatalf("errors = %#v, want %s", env.Errors, projectLockedCode)
	}
	if after := snapshotProjectFiles(t, project); !reflect.DeepEqual(before, after) {
		t.Fatalf("project changed while lock was held")
	}
}

func TestApplyEnvStillWritesWhenDryRunIsOnlyText(t *testing.T) {
	t.Setenv("REPLAN_APPLY", "1")
	project := copyPlanningFixtureWithoutLock(t)
	held, err := acquireProjectWriteLock(project, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer held.close()
	t.Setenv("REPLAN_LOCK_TIMEOUT_SECONDS", "0.001")
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{"--summary", "--dry-run"}, exitConflict},
		{[]string{"--dry-run"}, exitValidationFailed},
	} {
		stdout, stderr := tempOutputFiles(t)
		defer stdout.Close()
		defer stderr.Close()
		args := append([]string{"evidence", "add", "--project", project}, tc.args...)
		if got := run(args, stdout, stderr); got != tc.want {
			t.Fatalf("%v exit %d: %s", args, got, readFileString(t, stdout.Name()))
		}
	}
}

func TestProjectWriteIntentInventory(t *testing.T) {
	t.Setenv("REPLAN_APPLY", "")
	t.Setenv("REPLAN_LOCK_TIMEOUT_SECONDS", "0.001")
	project := copyPlanningFixtureWithoutLock(t)
	// An existing shared reader admits planning reads but excludes all writers,
	// including the very first writer creating write.lock.
	reader, err := acquireProjectReadLock(project, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.close()
	inside := filepath.Join(project, "exports", "result.json")
	outside := filepath.Join(t.TempDir(), "result.json")
	decoy := t.TempDir()
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{"bool before alias", []string{"task", "set-description", "--clear", "-p", project, "--apply"}, true},
		{"last alias", []string{"task", "set-description", "--project", decoy, "-clear=true", "-p=" + project, "--apply=1"}, true},
		{"last long name", []string{"task", "set-description", "-p", decoy, "--clear=false", "--project=" + project, "--apply"}, true},
		{"last bool false", []string{"task", "set-description", "-p", project, "--apply", "-apply=false", "--dry-run"}, false},
		{"scheduling", []string{"task", "set-scheduling", "--clear-priority", "--project", project, "--apply"}, true},
		{"import bool", []string{"import", "github", "--include-closed", "--project", project, "--from-file", outside}, true},
		{"project recovery", []string{"project", "recover", "--project", project, "--apply"}, true},
		{"manifest inside", []string{"export", "json", "--project", decoy, "-p", project, "--output", outside, "--manifest", inside}, true},
		{"trimmed output", []string{"taskjuggler", "run", "--project", project, "--output-dir", " " + inside + " "}, true},
		{"canonical apply", []string{"evidence", "add", "--project", project, "--apply"}, true},
		{"canonical dry run", []string{"evidence", "add", "--project", project, "--dry-run"}, false},
		{"dry-run text is still a write", []string{"evidence", "add", "--project", project, "--summary", "--dry-run", "--apply"}, true},
		{"explicit dry-run wins over a later apply", []string{"evidence", "add", "--project", project, "--dry-run", "--apply"}, false},
		{"inline dry-run false still writes", []string{"evidence", "add", "--project", project, "--dry-run=false", "--apply"}, true},
		{"scenario accept apply", []string{"scenario", "accept", "scenario.test", "--project", project, "--apply"}, true},
		{"scenario accept preview", []string{"scenario", "accept", "scenario.test", "--project", project, "--dry-run"}, false},
		{"openproject snapshot", []string{"import", "openproject", "--project", project, "--from-file", outside}, true},
		{"openproject dry run", []string{"import", "openproject", "--project", project, "--from-file", outside, "--dry-run"}, false},
		{"github snapshot", []string{"import", "github", "--project", project, "--from-file", outside}, true},
		{"tracking candidates", []string{"tracking", "suggest", "--project", project, "--write-candidates"}, true},
		{"dependency candidates", []string{"proposal", "suggest-dependencies", "--project", project, "--write-candidates"}, true},
		{"taskjuggler candidate", []string{"taskjuggler", "import-result", "--project", project, "--write-candidate"}, true},
		{"weekly report", []string{"report", "weekly", "--project", project, "--write"}, true},
		{"dashboard inside", []string{"report", "dashboard", "--project", project, "--output", inside}, true},
		{"dashboard outside", []string{"report", "dashboard", "--project", project, "--output", outside}, false},
		{"export inside", []string{"export", "json", "--project", project, "--output", inside}, true},
		{"export outside", []string{"export", "json", "--project", project, "--output", outside}, false},
		{"taskjuggler default run", []string{"taskjuggler", "run", "--project", project}, true},
		{"taskjuggler outside run", []string{"taskjuggler", "run", "--project", project, "--output-dir", outside, "--taskjuggler-bin", filepath.Join(t.TempDir(), "missing")}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stdout, stderr := tempOutputFiles(t)
			defer stdout.Close()
			defer stderr.Close()
			code := run(test.args, stdout, stderr)
			out := readFileString(t, stdout.Name()) + readFileString(t, stderr.Name())
			locked := code == exitConflict && strings.Contains(out, "project write lock")
			if locked != test.want {
				t.Fatalf("locked = %t, want %t, exit %d: %s", locked, test.want, code, out)
			}
		})
	}
}

func TestCanonicalAppliesAndPlanningReadsRespectExclusiveLock(t *testing.T) {
	project := copyPlanningFixtureWithoutLock(t)
	writer, err := acquireProjectWriteLock(project, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.close()
	t.Setenv("REPLAN_LOCK_TIMEOUT_SECONDS", "0.001")
	t.Setenv("REPLAN_APPLY", "1")
	before := snapshotProjectFiles(t, project)
	commands := append([]string{"estimate backtest", "scenario diff", "project sync-inputs", "import openproject"}, canonicalWriteCommands...)
	for _, command := range commands {
		if command == "init" {
			continue
		} // init arbitrates ownership by creating .replan.
		t.Run(command, func(t *testing.T) {
			args := strings.Fields(command)
			if id := canonicalWriterTestPositional(command); id != "" {
				args = append(args, id)
			}
			if command == "scenario diff" {
				args = append(args, "--scenario-id", "scenario.test")
			}
			args = append(args, "--project", project, "--format", "json")
			stdout, stderr := tempOutputFiles(t)
			defer stdout.Close()
			defer stderr.Close()
			if got := run(args, stdout, stderr); got != exitConflict {
				t.Fatalf("exit %d: %s %s", got, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
			}
			env := readCLIEnvelope(t, stdout.Name())
			if !hasDiagnosticCode(env.Errors, projectLockedCode) || string(env.Result) != "null" || env.Command != command {
				t.Fatalf("lock refusal = %+v", env)
			}
		})
	}
	if !reflect.DeepEqual(before, snapshotProjectFiles(t, project)) {
		t.Fatal("project changed under exclusive lock")
	}
}
