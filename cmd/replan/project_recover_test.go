package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kogriv/replan/internal/app"
	"github.com/kogriv/replan/internal/domain"
	"github.com/kogriv/replan/internal/storage/filestore"
)

func TestProjectRecoverApplyCompletesPendingDataAndAudit(t *testing.T) {
	project := copyCmdProjectFixture(t)
	files := interruptedEvidenceFiles(t, project, "explicit")
	writeTestCommitJournal(t, project, files)

	stdout, stderr := tempOutputFiles(t)
	if exit := run([]string{"validate", project, "--format", "json"}, stdout, stderr); exit != exitSuccess {
		t.Fatalf("validate pending exit=%d stdout=%s stderr=%s", exit, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
	}
	if env := readCLIEnvelope(t, stdout.Name()); !hasDiagnosticCode(env.Warnings, "interrupted_commit_pending") {
		t.Fatalf("warnings = %#v, want interrupted_commit_pending", env.Warnings)
	}

	stdout, stderr = tempOutputFiles(t)
	if exit := run([]string{"project", "recover", "--project", project, "--apply", "--format", "json"}, stdout, stderr); exit != exitSuccess {
		t.Fatalf("project recover exit=%d stdout=%s stderr=%s", exit, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
	}
	env := readCLIEnvelope(t, stdout.Name())
	if !hasDiagnosticCode(env.Warnings, "recovered_commit") {
		t.Fatalf("warnings = %#v, want recovered_commit", env.Warnings)
	}
	var result projectRecoverResult
	if err := json.Unmarshal(env.Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.Applied || len(result.RecoveredFiles) != 2 {
		t.Fatalf("result = %#v", result)
	}
	assertRecoveredProjectValid(t, project, "explicit")
}

func TestNextOrdinaryWriteRecoversPendingCommitFirst(t *testing.T) {
	project := copyCmdProjectFixture(t)
	writeTestCommitJournal(t, project, interruptedEvidenceFiles(t, project, "automatic"))

	stdout, stderr := tempOutputFiles(t)
	exit := run([]string{
		"evidence", "add", "--project", project,
		"--id", "evidence.after-recovery", "--type", "test_result",
		"--actor", "actor.human.operator", "--observed-at", "2031-01-07T10:00:00Z",
		"--summary", "Ordinary write after recovery.", "--target", "task:task.op.1234",
		"--apply", "--format", "json",
	}, stdout, stderr)
	if exit != exitSuccess {
		t.Fatalf("ordinary write exit=%d stdout=%s stderr=%s", exit, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
	}
	env := readCLIEnvelope(t, stdout.Name())
	if !hasDiagnosticCode(env.Warnings, "recovered_commit") {
		t.Fatalf("warnings = %#v, want recovered_commit", env.Warnings)
	}
	assertRecoveredProjectValid(t, project, "automatic")
	workspace, _ := filestore.New(project).Load(context.Background())
	if countCLIRecords(workspace.Evidence, func(id string) bool { return id == "evidence.after-recovery" }) != 1 {
		t.Fatal("ordinary evidence write is not present exactly once")
	}
}

func TestProjectRecoverCorruptJournalRefusesWithoutChanges(t *testing.T) {
	project := copyCmdProjectFixture(t)
	writeTestCommitJournal(t, project, interruptedEvidenceFiles(t, project, "corrupt"))
	blob := filepath.Join(project, ".replan", "commit-pending", "blobs", "000000")
	if err := os.WriteFile(blob, []byte("corrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireProjectWriteLock(project, projectWriteLockTimeout())
	if err != nil {
		t.Fatal(err)
	}
	lock.close()
	before := snapshotProjectFiles(t, project)

	stdout, stderr := tempOutputFiles(t)
	exit := run([]string{"project", "recover", "--project", project, "--apply", "--format", "json"}, stdout, stderr)
	if exit != exitValidationFailed {
		t.Fatalf("exit=%d stdout=%s stderr=%s", exit, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
	}
	env := readCLIEnvelope(t, stdout.Name())
	if !hasDiagnosticCode(env.Errors, "commit_journal_corrupt") || !strings.Contains(env.Errors[0].Message, ".replan/commit-pending/") {
		t.Fatalf("errors = %#v", env.Errors)
	}
	after := snapshotProjectFiles(t, project)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("corrupt recovery changed project or journal files")
	}
}

func TestProjectRecoverNothingPendingAndDryRunCreateNoJournal(t *testing.T) {
	project := copyCmdProjectFixture(t)
	stdout, stderr := tempOutputFiles(t)
	if exit := run([]string{"project", "recover", "--project", project, "--apply", "--format", "json"}, stdout, stderr); exit != exitSuccess {
		t.Fatalf("empty recover exit=%d stdout=%s stderr=%s", exit, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
	}
	var result projectRecoverResult
	if err := json.Unmarshal(readCLIEnvelope(t, stdout.Name()).Result, &result); err != nil {
		t.Fatal(err)
	}
	if result.Pending || result.Applied || len(result.RecoveredFiles) != 0 {
		t.Fatalf("result = %#v", result)
	}

	stdout, stderr = tempOutputFiles(t)
	if exit := run([]string{
		"evidence", "add", "--project", project,
		"--id", "evidence.dry-run-journal", "--type", "test_result",
		"--actor", "actor.human.operator", "--observed-at", "2031-01-07T10:00:00Z",
		"--summary", "Dry run.", "--target", "task:task.op.1234",
		"--dry-run", "--format", "json",
	}, stdout, stderr); exit != exitSuccess {
		t.Fatalf("dry run exit=%d stdout=%s stderr=%s", exit, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
	}
	if _, err := os.Stat(filepath.Join(project, ".replan", "commit-pending")); !os.IsNotExist(err) {
		t.Fatalf("dry run left commit journal: %v", err)
	}
}

func interruptedEvidenceFiles(t *testing.T, project, suffix string) map[string][]byte {
	t.Helper()
	evidenceID := "evidence.interrupted-" + suffix
	evidence := []byte("evidence:\n  - id: " + evidenceID + "\n    type: test_result\n    actor_ref:\n      kind: actor\n      id: actor.human.operator\n    observed_at: 2031-01-06T10:00:00Z\n    summary: Recovered evidence.\n    targets:\n      - kind: task\n        id: task.op.1234\n")
	auditID := "audit.interrupted-" + suffix
	auditRecord := map[string]any{
		"id": auditID, "occurred_at": "2031-01-06T10:00:00Z",
		"actor_ref": map[string]string{"kind": "actor", "id": "actor.human.operator"},
		"operation": "evidence_add", "target_ref": map[string]string{"kind": "evidence", "id": evidenceID}, "result": "success",
	}
	audit, err := json.Marshal(auditRecord)
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{"evidence/evidence.2031-W02.yaml": evidence, "audit/audit.2031-01.jsonl": append(audit, '\n')}
}

func writeTestCommitJournal(t *testing.T, project string, files map[string][]byte) {
	t.Helper()
	type write struct {
		Path   string `json:"path"`
		Blob   string `json:"blob"`
		SHA256 string `json:"sha256"`
	}
	type operation struct {
		Action string `json:"action"`
		Path   string `json:"path"`
	}
	type manifest struct {
		Version  int         `json:"version"`
		Writes   []write     `json:"writes"`
		Removals []string    `json:"removals"`
		Order    []operation `json:"order"`
	}
	journal := filepath.Join(project, ".replan", "commit-pending")
	if err := os.MkdirAll(filepath.Join(journal, "blobs"), 0o700); err != nil {
		t.Fatal(err)
	}
	paths := []string{"evidence/evidence.2031-W02.yaml", "audit/audit.2031-01.jsonl"}
	doc := manifest{Version: 1, Writes: []write{}, Removals: []string{}, Order: []operation{}}
	for i, rel := range paths {
		content := files[rel]
		blob := filepath.ToSlash(filepath.Join("blobs", "00000"+string(rune('0'+i))))
		if err := os.WriteFile(filepath.Join(journal, filepath.FromSlash(blob)), content, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		doc.Writes = append(doc.Writes, write{Path: rel, Blob: blob, SHA256: hex.EncodeToString(sum[:])})
		doc.Order = append(doc.Order, operation{Action: "write", Path: rel})
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(journal, "manifest.json"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertRecoveredProjectValid(t *testing.T, project, suffix string) {
	t.Helper()
	validation, err := app.NewValidateService(filestore.New(project)).Validate(context.Background(), app.ValidateRequest{IncludeObjectScan: true})
	if err != nil || !validation.Valid {
		t.Fatalf("validate valid=%t err=%v errors=%#v", validation.Valid, err, validation.Errors)
	}
	verify, err := app.NewAuditService(filestore.New(project)).Verify(context.Background(), app.AuditVerifyRequest{})
	if err != nil || !verify.Valid {
		t.Fatalf("audit verify valid=%t err=%v errors=%#v", verify.Valid, err, verify.Errors)
	}
	workspace, diags := filestore.New(project).Load(context.Background())
	if len(diags) != 0 {
		t.Fatalf("load diagnostics: %#v", diags)
	}
	if countCLIRecords(workspace.Evidence, func(id string) bool { return id == "evidence.interrupted-"+suffix }) != 1 {
		t.Fatal("recovered evidence is not present exactly once")
	}
	count, recoveryCount := 0, 0
	for _, record := range workspace.AuditRecords {
		if record.Operation == "project_recover" {
			recoveryCount++
			if record.ActorRef.Kind != "system" || record.ActorRef.ID != "replan" || record.Reason != "replayed complete journal" {
				t.Fatalf("bad recovery record: %+v", record)
			}
		}
		if record.ID == "audit.interrupted-"+suffix {
			count++
		}
	}
	if count != 1 || recoveryCount != 1 {
		t.Fatalf("mutation audit count=%d recovery audit count=%d", count, recoveryCount)
	}
}

func countCLIRecords(records []domain.Evidence, match func(string) bool) int {
	count := 0
	for _, record := range records {
		if match(record.ID) {
			count++
		}
	}
	return count
}

func TestPlanningCommandsRefusePartiallyInstalledCommit(t *testing.T) {
	project := copyPlanningFixtureWithoutLock(t)
	files := interruptedEvidenceFiles(t, project, "readers")
	writeTestCommitJournal(t, project, files)
	// Install only the first operation from the real v1 journal.
	rel := "evidence/evidence.2031-W02.yaml"
	if err := os.WriteFile(filepath.Join(project, rel), files[rel], 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshotProjectFiles(t, project)
	outside := t.TempDir()
	insideFile := filepath.Join(project, "refused.json")
	outsideFile := filepath.Join(outside, "refused.tjp")
	for _, tc := range []struct {
		name string
		args []string
		json bool
	}{
		{"workload", []string{"workload", "--resource", "--project", "--raw"}, true},
		{"sync-inputs", []string{"project", "sync-inputs", "--include-plan"}, true},
		{"openproject-preview", []string{"import", "openproject", "--dry-run"}, true},
		{"openproject-snapshot", []string{"import", "openproject", "--from-file", outsideFile}, true},
		{"sync-evidence", []string{"evidence", "add", "--expect-tasks", "old", "--apply"}, true},
		{"sync-dates", []string{"task", "set-dates", "--expect-tasks", "old", "--apply"}, true},
		{"next", []string{"next", "--format", "json"}, true},
		{"report-state", []string{"report", "state", "--format", "json"}, true},
		{"report-weekly", []string{"report", "weekly", "--week", "2026-W28", "--write"}, false},
		{"report-estimates", []string{"report", "estimates", "--baseline", "baseline.initial"}, false},
		{"report-waits", []string{"report", "waits"}, false},
		{"dashboard", []string{"report", "dashboard", "--output", "refused-dashboard"}, false},
		{"tracking-suggest", []string{"tracking", "suggest"}, true},
		{"estimate-backtest", []string{"estimate", "backtest", "--include-review-ready"}, true},
		{"estimate-backtest-markdown", []string{"estimate", "backtest", "--format", "markdown"}, false},
		{"scenario-diff", []string{"scenario", "diff", "scenario.example"}, true},
		{"scenario-diff-text", []string{"scenario", "diff", "--scenario-id", "scenario.example", "--format", "text"}, false},
		{"estimate-list", []string{"estimate", "list"}, true},
		{"estimate-show", []string{"estimate", "show", "calibration.example"}, true},
		{"estimate-calibrate-preview", []string{"estimate", "calibrate", "--dry-run"}, true},
		{"estimate-apply-preview", []string{"estimate", "apply", "--dry-run"}, true},
		{"export-json", []string{"export", "json", "--output", insideFile, "--manifest", insideFile + ".manifest"}, true},
		{"export-csv", []string{"export", "csv", "--output", outsideFile + ".csv", "--manifest", outsideFile + ".manifest"}, false},
		{"export-taskjuggler", []string{"export", "taskjuggler", "--output", outsideFile}, false},
		{"taskjuggler-run", []string{"taskjuggler", "run", "--output-dir", filepath.Join(outside, "run")}, true},
		{"taskjuggler-import-preview", []string{"taskjuggler", "import-result", "--dry-run"}, true},
		{"taskjuggler-import-conflicting-flags", []string{"taskjuggler", "import-result", "--dry-run", "--write-candidate"}, true},
		{"dev-validate-taskjuggler", []string{"dev", "validate-taskjuggler", "--keep-temp"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REPLAN_APPLY", "1")
			commandLen := 2
			if tc.args[0] == "workload" || tc.args[0] == "next" {
				commandLen = 1
			}
			args := append([]string{}, tc.args[:commandLen]...)
			args = append(args, "--project", project)
			args = append(args, tc.args[commandLen:]...)
			stdout, stderr := tempOutputFiles(t)
			exit := run(args, stdout, stderr)
			out, failure := readFileString(t, stdout.Name()), readFileString(t, stderr.Name())
			if exit != exitConflict || !strings.Contains(out+failure, "replan project recover --project") || !strings.Contains(out+failure, "--apply") {
				t.Fatalf("exit=%d stdout=%s stderr=%s", exit, out, failure)
			}
			if tc.json {
				env := readCLIEnvelope(t, stdout.Name())
				if env.OK || string(env.Result) != "null" || !hasDiagnosticCode(env.Errors, "interrupted_commit_pending") {
					t.Fatalf("refusal = %+v", env)
				}
			} else if out != "" {
				t.Fatalf("unexpected stdout: %q", out)
			}
		})
	}
	for _, args := range [][]string{{"audit", "verify"}, {"project", "recover", "--dry-run"}} {
		stdout, stderr := tempOutputFiles(t)
		args = append(args, "--project", project, "--format", "json")
		if code := run(args, stdout, stderr); code != exitSuccess {
			t.Fatalf("%v exit=%d stdout=%s stderr=%s", args, code, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
		}
		if env := readCLIEnvelope(t, stdout.Name()); !hasDiagnosticCode(env.Warnings, "interrupted_commit_pending") {
			t.Fatalf("inspection warnings = %v", env.Warnings)
		}
	}
	if after := snapshotProjectFiles(t, project); !reflect.DeepEqual(before, after) {
		t.Fatal("refusals or inspections changed project files")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("refusals published outside the project: %v, %v", entries, err)
	}
	for _, args := range [][]string{
		{"project", "recover", "--apply"},
		{"project", "recover", "--apply"},
		{"workload"},
		{"export", "json", "--output", insideFile},
	} {
		stdout, stderr := tempOutputFiles(t)
		args = append(args, "--project", project, "--format", "json")
		if code := run(args, stdout, stderr); code != exitSuccess {
			t.Fatalf("%v exit=%d stdout=%s stderr=%s", args, code, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
		}
	}
	assertRecoveredProjectValid(t, project, "readers")
	if _, err := os.Stat(insideFile); err != nil {
		t.Fatalf("export after recovery: %v", err)
	}
}

func TestPlanningReadDoesNotCreateFirstLock(t *testing.T) {
	project := copyPlanningFixtureWithoutLock(t)
	before := snapshotProjectFiles(t, project)
	for _, args := range [][]string{
		{"workload", "--project", project},
		{"project", "sync-inputs", "--include-plan", "-p", project},
		{"import", "openproject", "--dry-run", "-p", project, "--from-file", "../../examples/imports/openproject/work-packages.sample.json"},
		{"scenario", "diff", "-p", project, "scenario.ivan-unavailable-week-28"},
		{"estimate", "backtest", "--all-baselines", "-p", project, "--resource", "resource.human.ivan", "--unit", "hours"},
	} {
		stdout, stderr := tempOutputFiles(t)
		defer stdout.Close()
		defer stderr.Close()
		if code := run(args, stdout, stderr); code != exitSuccess {
			t.Fatalf("%v exit=%d stdout=%s stderr=%s", args, code, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
		}
	}
	if after := snapshotProjectFiles(t, project); !reflect.DeepEqual(before, after) {
		t.Fatal("ordinary read changed project files")
	}
}

func TestPlanningLockSerializesReadersAndWriters(t *testing.T) {
	project := copyPlanningFixtureWithoutLock(t)
	reader, err := acquireProjectReadLock(project, projectWriteLockTimeout())
	if err != nil {
		t.Fatal(err)
	}
	writer, err := acquireProjectWriteLock(project, time.Millisecond)
	writer.close()
	reader.close()
	if !errors.Is(err, errProjectLockTimeout) {
		t.Fatalf("first writer acquired lock during read: %v", err)
	}

	writer, err = acquireProjectWriteLock(project, projectWriteLockTimeout())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.close()
	t.Setenv("REPLAN_LOCK_TIMEOUT_SECONDS", "0.001")
	stdout, stderr := tempOutputFiles(t)
	if code := run([]string{"workload", "--project", project}, stdout, stderr); code != exitConflict {
		t.Fatalf("reader exit=%d, want conflict", code)
	}
	env := readCLIEnvelope(t, stdout.Name())
	if !hasDiagnosticCode(env.Errors, projectLockedCode) || string(env.Result) != "null" {
		t.Fatalf("reader lock refusal = %+v", env)
	}
}

func copyPlanningFixtureWithoutLock(t *testing.T) string {
	t.Helper()
	project := copyCmdProjectFixture(t)
	if err := os.Remove(filepath.Join(project, projectWriteLockRelativePath)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return project
}

func TestScenarioAcceptRecoversPendingCommit(t *testing.T) {
	project := copyCmdProjectFixture(t)
	writeTestCommitJournal(t, project, interruptedEvidenceFiles(t, project, "scenario-approval"))

	before := snapshotProjectFiles(t, project)
	base := []string{"scenario", "accept", "scenario.task-op-1234-remaining-5", "--project", project, "--actor", "actor.human.operator"}
	stdout, stderr := tempOutputFiles(t)
	if code := run(append(base, "--dry-run"), stdout, stderr); code != exitSuccess {
		t.Fatalf("preview exit=%d: %s", code, readFileString(t, stdout.Name()))
	}
	if !reflect.DeepEqual(before, snapshotProjectFiles(t, project)) {
		t.Fatal("approval preview changed project files or recovered the journal")
	}

	stdout, stderr = tempOutputFiles(t)
	if code := run(append(base, "--apply"), stdout, stderr); code != exitSuccess {
		t.Fatalf("approval exit=%d: %s", code, readFileString(t, stdout.Name()))
	}
	env := readCLIEnvelope(t, stdout.Name())
	if !hasDiagnosticCode(env.Warnings, "recovered_commit") {
		t.Fatalf("warnings = %#v, want recovered_commit", env.Warnings)
	}
	assertRecoveredProjectValid(t, project, "scenario-approval")
}

func TestParsedChoicesPreservePendingJournal(t *testing.T) {
	project := copyPlanningFixtureWithoutLock(t)
	writeTestCommitJournal(t, project, interruptedEvidenceFiles(t, project, "parsed"))
	before := snapshotProjectFiles(t, project)
	bindings := writeCLIBindings(t, "task.op.1234", "92")
	for _, tc := range []struct {
		name, apply string
		flags       []string
		want        int
	}{
		{"unknown", "1", []string{"--unknown"}, exitInvalidUsage},
		{"bad boolean", "1", []string{"--clear=perhaps"}, exitInvalidUsage},
		{"missing value", "", []string{"--apply", "--task"}, exitInvalidUsage},
		{"help", "1", []string{"--help"}, exitSuccess},
		{"conflict", "", []string{"--apply", "--clear", "--dry-run"}, exitInvalidUsage},
		{"missing choice", "", []string{"--reason", "--apply"}, exitInvalidUsage},
		{"bindings", "1", []string{"--clear", "--bindings", bindings}, exitInvalidUsage},
		{"preview", "1", []string{"--clear", "--dry-run", "--task", "task.op.1234", "--actor", "actor.human.operator", "--reason", "preview", "--evidence", "evidence.github.pr.45"}, exitSuccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REPLAN_APPLY", tc.apply)
			args := append([]string{"task", "set-description", "-p", project}, tc.flags...)
			stdout, stderr := tempOutputFiles(t)
			defer stdout.Close()
			defer stderr.Close()
			if got := run(args, stdout, stderr); got != tc.want {
				t.Fatalf("exit %d: %s %s", got, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
			}
			if !reflect.DeepEqual(before, snapshotProjectFiles(t, project)) {
				t.Fatal("refusal or preview changed the pending project")
			}
		})
	}
	t.Setenv("REPLAN_APPLY", "1")
	t.Setenv("REPLAN_OPENPROJECT_BINDINGS_LAYER", bindings)
	stdout, stderr := tempOutputFiles(t)
	defer stdout.Close()
	defer stderr.Close()
	args := []string{"task", "set-description", "--clear", "-p", project, "--bindings=", "--task", "task.op.1234", "--actor", "actor.human.operator", "--reason", "--dry-run", "--evidence", "evidence.github.pr.45"}
	if got := run(args, stdout, stderr); got != exitSuccess {
		t.Fatalf("apply exit %d: %s %s", got, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
	}
	if !hasDiagnosticCode(readCLIEnvelope(t, stdout.Name()).Warnings, "recovered_commit") {
		t.Fatal("apply did not recover")
	}
	assertRecoveredProjectValid(t, project, "parsed")
}
