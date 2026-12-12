package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDemandRefusalsReturnJSONWithoutWrites(t *testing.T) {
	const id = "resource_demand.task-op-1234.implementer"
	const add = "demand add --task task.op.1234 --suffix extra --resource resource.human.petr --unit hours "
	const set = "demand set " + id + " "
	const batchSet = "demands:\n  - {id: resource_demand.repair-pump.operator, remaining: 1}\n  - {id: " + id + ", "
	project := copyCmdProjectFixture(t)
	before := projectFileContents(t, project)
	for _, tc := range []struct{ command, batch, code string }{
		{set + "--status consumed", "", "consumed_demand_has_remaining"},
		{set + "--status unknown", "", "invalid_demand_status"},
		{set + "--criticality unknown", "", "invalid_demand_criticality"},
		{set + "--amount NaN", "", "invalid_demand_amount"},
		{set + "--remaining -Inf", "", "invalid_remaining_amount"},
		{add + "--amount Inf", "", "invalid_demand_amount"},
		{add + "--amount 1 --status consumed", "", "consumed_demand_has_remaining"},
		{"demand move " + id + " --to-resource resource.human.petr --suffix extra --amount NaN", "", "invalid_demand_amount"},
		{"demand set", batchSet + "status: consumed}", "consumed_demand_has_remaining"},
		{"demand set", batchSet + "amount: .nan}", "invalid_demand_amount"},
		{"demand set", batchSet + "remaining: .inf}", "invalid_remaining_amount"},
		{"demand set", batchSet + "status: bogus}", "invalid_demand_status"},
		{"demand add", "demands:\n  - {task: task.op.1234, suffix: extra, resource: resource.human.petr, unit: hours, amount: -.inf}", "invalid_demand_amount"},
		{"actual set-remaining --demand " + id + " --amount NaN", "", "invalid_amount"},
		{"actual set-remaining", "demands:\n  - {demand: " + id + ", amount: .inf}", "invalid_amount"},
		{"actual reopen-demand --demand " + id + " --remaining NaN", "", "invalid_remaining"},
	} {
		t.Run(tc.command+"/"+tc.code, func(t *testing.T) {
			args := strings.Fields(tc.command)
			if tc.batch != "" {
				path := filepath.Join(t.TempDir(), "batch.yaml")
				if err := os.WriteFile(path, []byte(tc.batch), 0600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--from-file", path)
			}
			args = append(args, "--project", project, "--actor", "actor.human.operator", "--reason", "test", "--evidence", "evidence.github.pr.45", "--format", "json")
			for _, mode := range []string{"--dry-run", "--apply"} {
				stdout, stderr := tempOutputFiles(t)
				exit := run(append(args, mode), stdout, stderr)
				raw := readFileString(t, stdout.Name())
				var env cliTestEnvelope
				if exit != exitValidationFailed || json.Unmarshal([]byte(raw), &env) != nil || env.OK || firstDiagnostic(env.Errors, tc.code) == nil {
					t.Fatalf("%s exit=%d stdout=%s stderr=%s", mode, exit, raw, readFileString(t, stderr.Name()))
				}
				diag := firstDiagnostic(env.Errors, tc.code)
				if diag.Severity != "error" || diag.Target.Kind != "resource_demand" || diag.Target.ID == "" {
					t.Fatalf("%s diagnostic = %+v", mode, diag)
				}
				if tc.command == set+"--status consumed" && (diag.Target.ID != id || diag.Message != "consumed resource demand must have a zero remaining amount") {
					t.Fatalf("%s diagnostic = %+v", mode, diag)
				}
				if !maps.Equal(before, projectFileContents(t, project)) {
					t.Fatalf("%s changed project files", mode)
				}
			}
		})
	}
}

func TestDemandCommandsApplyBatchDryRunAndRefusal(t *testing.T) {
	project := copyCmdProjectFixture(t)
	common := []string{"--project", project, "--reason", "Reviewed change", "--actor", "actor.human.operator", "--evidence", "evidence.github.pr.45", "--occurred-at", "2026-07-08T10:00:00+07:00", "--format", "json"}
	add := append([]string{"demand", "add"}, common...)
	add = append(add, "--task", "task.op.1234", "--suffix", "docs", "--resource", "resource.human.petr", "--role", "writer", "--unit", "hours", "--amount", "3", "--apply")
	stdout, stderr := tempOutputFiles(t)
	if code := run(add, stdout, stderr); code != exitSuccess {
		t.Fatalf("add exit=%d stdout=%s stderr=%s", code, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
	}
	for _, check := range []struct{ path, text string }{
		{"canonical/resource_demands.yaml", "  - id: resource_demand.1234.docs\n"},
		{"canonical/tasks.yaml", "id: resource_demand.1234.docs\n"},
		{"audit/audit.2026-07.jsonl", `"operation":"demand_add"`},
	} {
		if got := readFileString(t, filepath.Join(project, check.path)); !strings.Contains(got, check.text) {
			t.Fatalf("%s lacks %q:\n%s", check.path, check.text, got)
		}
	}

	batch := filepath.Join(t.TempDir(), "set.yaml")
	if err := os.WriteFile(batch, []byte("demands:\n  - id: resource_demand.1234.docs\n    amount: 4\n    remaining: 2\n  - id: resource_demand.missing\n    amount: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := readFileString(t, filepath.Join(project, "canonical/resource_demands.yaml"))
	set := append([]string{"demand", "set"}, common...)
	set = append(set, "--from-file", batch, "--apply")
	stdout, stderr = tempOutputFiles(t)
	if code := run(set, stdout, stderr); code != exitNotFound {
		t.Fatalf("batch refusal exit=%d stdout=%s stderr=%s", code, readFileString(t, stdout.Name()), readFileString(t, stderr.Name()))
	}
	if got := readFileString(t, filepath.Join(project, "canonical/resource_demands.yaml")); got != before {
		t.Fatal("failed batch wrote demand file")
	}

	move := append([]string{"demand", "move", "resource_demand.1234.docs"}, common...)
	move = append(move, "--suffix", "docs-ivan", "--to-resource", "resource.human.ivan", "--dry-run")
	stdout, stderr = tempOutputFiles(t)
	if code := run(move, stdout, stderr); code != exitSuccess {
		t.Fatalf("move dry-run exit=%d stdout=%s", code, readFileString(t, stdout.Name()))
	}
	if got := readFileString(t, filepath.Join(project, "canonical/resource_demands.yaml")); got != before {
		t.Fatal("move dry run wrote demand file")
	}

	set = append([]string{"demand", "set", "resource_demand.1234.docs"}, common...)
	set = append(set, "--status", "unknown", "--dry-run")
	stdout, stderr = tempOutputFiles(t)
	if code := run(set, stdout, stderr); code != exitValidationFailed {
		t.Fatalf("invalid status exit=%d stdout=%s", code, readFileString(t, stdout.Name()))
	}
	var env cliTestEnvelope
	if err := json.Unmarshal([]byte(readFileString(t, stdout.Name())), &env); err != nil {
		t.Fatal(err)
	}
	if firstDiagnostic(env.Errors, "invalid_demand_status") == nil {
		t.Fatalf("errors=%#v", env.Errors)
	}
}
