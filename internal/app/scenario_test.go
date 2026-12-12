package app_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kogriv/replan/internal/app"
	"github.com/kogriv/replan/internal/domain"
	"github.com/kogriv/replan/internal/reports"
	"github.com/kogriv/replan/internal/storage/filestore"
)

func TestScenarioListShowDiffSmallTeamFixture(t *testing.T) {
	store := filestore.New("../../examples/small-team")
	service := app.NewScenarioService(store)

	list, err := service.List(context.Background(), app.ScenarioListRequest{})
	if err != nil {
		t.Fatalf("List returned error: %v", err)
	}
	if len(list.Scenarios) != 6 {
		t.Fatalf("expected 6 scenarios, got %d", len(list.Scenarios))
	}
	if !hasScenarioSummary(list.Scenarios, "scenario.ivan-unavailable-week-28") {
		t.Fatalf("scenario.ivan-unavailable-week-28 not listed: %#v", list.Scenarios)
	}
	if !hasScenarioSummary(list.Scenarios, "scenario.task-op-1234-remaining-5") {
		t.Fatalf("scenario.task-op-1234-remaining-5 not listed: %#v", list.Scenarios)
	}
	if !hasScenarioSummary(list.Scenarios, "scenario.task-op-1234-planned-10") {
		t.Fatalf("scenario.task-op-1234-planned-10 not listed: %#v", list.Scenarios)
	}
	if !hasScenarioSummary(list.Scenarios, "scenario.task-op-1234-reassign-petr") {
		t.Fatalf("scenario.task-op-1234-reassign-petr not listed: %#v", list.Scenarios)
	}
	if !hasScenarioSummary(list.Scenarios, "scenario.ivan-capacity-6") {
		t.Fatalf("scenario.ivan-capacity-6 not listed: %#v", list.Scenarios)
	}
	if !hasScenarioSummary(list.Scenarios, "scenario.openai-quota-300k") {
		t.Fatalf("scenario.openai-quota-300k not listed: %#v", list.Scenarios)
	}

	show, err := service.Show(context.Background(), app.ScenarioShowRequest{ID: "scenario.ivan-unavailable-week-28"})
	if err != nil {
		t.Fatalf("Show returned error: %v", err)
	}
	if show.Scenario.Name != "Ivan unavailable in week 28" {
		t.Fatalf("unexpected scenario name: %s", show.Scenario.Name)
	}

	diff, err := service.Diff(context.Background(), app.ScenarioDiffRequest{
		ID:      "scenario.ivan-unavailable-week-28",
		Against: "current",
		Week:    "2026-W28",
	})
	if err != nil {
		t.Fatalf("Diff returned error: %v", err)
	}
	defaultDiff, err := service.Diff(context.Background(), app.ScenarioDiffRequest{ID: diff.ScenarioID, Week: "2026-W28"})
	if err != nil || diff.Against != "current" || !reflect.DeepEqual(defaultDiff, diff) {
		t.Fatalf("default diff differs from current: err=%v default=%+v current=%+v", err, defaultDiff, diff)
	}
	if len(diff.AffectedResources) != 1 || diff.AffectedResources[0] != "resource.human.ivan" {
		t.Fatalf("unexpected affected resources: %#v", diff.AffectedResources)
	}
	before := findWorkloadRow(t, diff.WorkloadBefore, "resource.human.ivan", "hours")
	after := findWorkloadRow(t, diff.WorkloadAfter, "resource.human.ivan", "hours")
	if before.Capacity != 32 {
		t.Fatalf("expected Ivan capacity before 32, got %g", before.Capacity)
	}
	if after.Capacity != 24 {
		t.Fatalf("expected Ivan capacity after 24, got %g", after.Capacity)
	}
	if after.Overload != 0 {
		t.Fatalf("expected Ivan overload after 0, got %g", after.Overload)
	}
	preview, err := app.NewWorkloadService(store).Calculate(context.Background(), app.WorkloadRequest{Week: "2026-W28", ScenarioID: "scenario.ivan-unavailable-week-28"})
	if err != nil || !reflect.DeepEqual(diff.WorkloadAfter, preview.Resources) {
		t.Fatalf("week 28 diff after-state does not equal workload --scenario: err %v\ndiff %#v\npreview %#v", err, diff.WorkloadAfter, preview.Resources)
	}
	otherDiff, err := service.Diff(context.Background(), app.ScenarioDiffRequest{ID: "scenario.ivan-unavailable-week-28", Against: "current", Week: "2026-W29"})
	if err != nil {
		t.Fatalf("other-week Diff returned error: %v", err)
	}
	otherPreview, err := app.NewWorkloadService(store).Calculate(context.Background(), app.WorkloadRequest{Week: "2026-W29", ScenarioID: "scenario.ivan-unavailable-week-28"})
	if err != nil || !reflect.DeepEqual(otherDiff.WorkloadAfter, otherPreview.Resources) || !reflect.DeepEqual(otherDiff.WorkloadBefore, otherDiff.WorkloadAfter) {
		t.Fatalf("other-week diff changed or differs from workload --scenario: err %v\nbefore %#v\nafter %#v\npreview %#v", err, otherDiff.WorkloadBefore, otherDiff.WorkloadAfter, otherPreview.Resources)
	}
}

func TestScenarioApplyDryRun(t *testing.T) {
	store := filestore.New(copyScenarioProjectFixture(t))
	service := app.NewScenarioService(store)

	approveScenarioFixture(t, service, "scenario.task-op-1234-remaining-5")
	result, err := service.Apply(context.Background(), app.ScenarioApplyRequest{
		ID:     "scenario.task-op-1234-remaining-5",
		DryRun: true,
		Now:    fixedScenarioApplyTestTime(),
	})

	if err != nil {
		t.Fatalf("Apply dry-run returned error: %v", err)
	}
	if !result.DryRun {
		t.Fatalf("DryRun = false, want true")
	}
	if result.Applied {
		t.Fatalf("Applied = true, want false")
	}
	if len(result.Changes) != 1 {
		t.Fatalf("Changes len = %d, want 1: %#v", len(result.Changes), result.Changes)
	}
	change := result.Changes[0]
	if change.TargetID != "resource_demand.task-op-1234.implementer" || change.Field != "remaining_amount" || change.PreviousValue != float64(8) || change.NewValue != float64(5) {
		t.Fatalf("unexpected change: %#v", change)
	}
	if len(result.PlannedWrites) != 3 {
		t.Fatalf("PlannedWrites len = %d, want 3: %#v", len(result.PlannedWrites), result.PlannedWrites)
	}
	if result.AuditRecordPreview.Result != "dry_run" {
		t.Fatalf("audit result = %q, want dry_run", result.AuditRecordPreview.Result)
	}
}

func TestScenarioApplyWritesCanonicalScenarioAndAudit(t *testing.T) {
	projectPath := copyScenarioProjectFixture(t)
	store := filestore.New(projectPath)
	service := app.NewScenarioService(store)

	approveScenarioFixture(t, service, "scenario.task-op-1234-remaining-5")
	result, err := service.Apply(context.Background(), app.ScenarioApplyRequest{
		ID:      "scenario.task-op-1234-remaining-5",
		ActorID: "actor.human.operator",
		Reason:  "Apply remaining-work scenario in test.",
		Now:     fixedScenarioApplyTestTime(),
	})

	if err != nil {
		t.Fatalf("Apply returned error: %v", err)
	}
	if !result.Applied {
		t.Fatalf("Applied = false, want true")
	}
	if len(result.LinkedProposals) != 0 {
		t.Fatalf("LinkedProposals = %#v, want none", result.LinkedProposals)
	}
	if len(result.WrittenFiles) != 3 {
		t.Fatalf("WrittenFiles len = %d, want 3: %#v", len(result.WrittenFiles), result.WrittenFiles)
	}
	ws, diags := store.Load(context.Background())
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %#v", diags)
	}
	if amount := findDemandRemaining(t, ws.ResourceDemands, "resource_demand.task-op-1234.implementer"); amount != 5 {
		t.Fatalf("remaining amount = %g, want 5", amount)
	}
	if !hasScenarioStatus(ws.Scenarios, "scenario.task-op-1234-remaining-5", "applied") {
		t.Fatalf("scenario was not marked applied")
	}
	if !hasScenarioAudit(ws.AuditRecords, "audit.20260715T090000Z.scenario-apply.scenario-task-op-1234-remaining-5") {
		t.Fatalf("scenario apply audit was not loaded")
	}
}

func TestScenarioApplyWritesTaskPlannedDates(t *testing.T) {
	projectPath := copyScenarioProjectFixture(t)
	writeScenarioFixture(t, projectPath, "scenario.taskjuggler.date-apply", `scenario:
  id: scenario.taskjuggler.date-apply
  name: TaskJuggler date apply
  status: proposed
  base_ref:
    kind: current_plan
    id: current
  created_at: "2026-07-15T09:00:00Z"
  created_by:
    kind: actor
    id: actor.human.operator
  changes:
    - op: set
      path: tasks.task.op.1234.planned_start
      value: "2026-07-06"
    - op: set
      path: tasks.task.op.1234.planned_finish
      value: "2026-07-13"
`)
	store := filestore.New(projectPath)
	service := app.NewScenarioService(store)
	diff, err := service.Diff(context.Background(), app.ScenarioDiffRequest{ID: "scenario.taskjuggler.date-apply", Against: "current"})
	if err != nil {
		t.Fatalf("Diff returned error: %v", err)
	}
	if len(diff.TaskChanges) != 2 || diff.TaskChanges[0].TaskID != "task.op.1234" || diff.TaskChanges[0].Field != "planned_finish" || diff.TaskChanges[0].TaskTitle == "" || diff.TaskChanges[1].Field != "planned_start" {
		t.Fatalf("task changes = %#v", diff.TaskChanges)
	}

	approveScenarioFixture(t, service, "scenario.taskjuggler.date-apply")
	result, err := service.Apply(context.Background(), app.ScenarioApplyRequest{
		ID:      "scenario.taskjuggler.date-apply",
		ActorID: "actor.human.operator",
		Now:     fixedScenarioApplyTestTime(),
	})

	if err != nil {
		t.Fatalf("Apply returned error: %v", err)
	}
	if !result.Applied {
		t.Fatalf("Applied = false, want true")
	}
	if len(result.Changes) != 2 {
		t.Fatalf("Changes len = %d, want 2: %#v", len(result.Changes), result.Changes)
	}
	ws, diags := store.Load(context.Background())
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %#v", diags)
	}
	task := findTask(t, ws.Tasks, "task.op.1234")
	if task.PlannedStart != "2026-07-06" || task.PlannedFinish != "2026-07-13" {
		t.Fatalf("planned dates = %s/%s, want 2026-07-06/2026-07-13", task.PlannedStart, task.PlannedFinish)
	}
	if !hasScenarioStatus(ws.Scenarios, "scenario.taskjuggler.date-apply", "applied") {
		t.Fatalf("scenario was not marked applied")
	}
}

func TestScenarioApplyAcceptsLinkedOpenProposalWithDecisionAudit(t *testing.T) {
	projectPath := copyScenarioProjectFixture(t)
	writeTaskJugglerDateScenarioFixture(t, projectPath, "scenario.taskjuggler.linked-open")
	writeScenarioProposalFixture(t, projectPath, "proposal.taskjuggler.linked-open", "scenario.taskjuggler.linked-open", "open")
	store := filestore.New(projectPath)

	ctx := context.Background()
	before, _ := store.Load(ctx)
	req := app.ScenarioAcceptRequest{
		ID: "scenario.taskjuggler.linked-open", ActorID: "actor.human.operator",
		Reason: "Reviewed schedule candidate.", EvidenceID: "evidence.github.pr.45", Now: fixedScenarioApplyTestTime(),
	}
	approval, err := app.NewScenarioService(store).Accept(ctx, req)
	if err != nil || !approval.Accepted || len(approval.WrittenFiles) != 2 {
		t.Fatalf("Accept result = %#v, err = %v", approval, err)
	}
	approved, diags := store.Load(ctx)
	if len(diags) != 0 || !hasScenarioStatus(approved.Scenarios, req.ID, "accepted") {
		t.Fatalf("approval status or load diagnostics: %#v", diags)
	}
	if !reflect.DeepEqual(before.Tasks, approved.Tasks) ||
		!reflect.DeepEqual(before.ResourceDemands, approved.ResourceDemands) ||
		!reflect.DeepEqual(before.Dependencies, approved.Dependencies) ||
		!reflect.DeepEqual(before.Proposals, approved.Proposals) {
		t.Fatal("approval mutated the current plan or proposals")
	}
	if len(approved.AuditRecords) != len(before.AuditRecords)+1 {
		t.Fatal("expected exactly one approval audit")
	}
	var audit domain.AuditRecord
	for _, record := range approved.AuditRecords {
		if record.ID == approval.AuditRecordPreview.ID {
			audit = record
		}
	}
	if audit.Operation != "scenario_accept" || audit.Result != "success" || audit.ActorRef.ID != req.ActorID ||
		audit.TargetRef != (domain.Ref{Kind: "scenario", ID: req.ID}) || audit.OccurredAt != req.Now.Format(time.RFC3339) ||
		audit.Reason != req.Reason || audit.NewStatus != "accepted" ||
		!reflect.DeepEqual(audit.EvidenceRefs, []domain.Ref{{Kind: "evidence", ID: req.EvidenceID}}) ||
		!reflect.DeepEqual(audit.Before, map[string]any{"status": "proposed"}) ||
		!reflect.DeepEqual(audit.After, map[string]any{"status": "accepted"}) {
		t.Fatalf("unexpected approval audit: %#v", audit)
	}

	result, err := app.NewScenarioService(store).Apply(context.Background(), app.ScenarioApplyRequest{
		ID: "scenario.taskjuggler.linked-open", ActorID: "actor.human.operator", Reason: "Approve generated dates.", Now: fixedScenarioApplyTestTime(),
	})
	if err != nil || !result.Applied {
		t.Fatalf("Apply result = %#v, err = %v", result, err)
	}
	if len(result.LinkedProposals) != 1 || result.LinkedProposals[0].ID != "proposal.taskjuggler.linked-open" || result.LinkedProposals[0].PreviousStatus != "open" || result.LinkedProposals[0].NewStatus != "accepted" {
		t.Fatalf("linked proposals = %#v", result.LinkedProposals)
	}
	decisionAudit := result.LinkedProposals[0].DecisionAuditRecordPreview
	if decisionAudit == nil || decisionAudit.ActorRef.ID != "actor.human.operator" || !strings.Contains(decisionAudit.Reason, "Approve generated dates.") || !strings.Contains(decisionAudit.Reason, result.AuditRecordPreview.ID) {
		t.Fatalf("decision audit = %#v", decisionAudit)
	}

	ws, diags := store.Load(context.Background())
	if len(diags) != 0 {
		t.Fatalf("load diagnostics = %#v", diags)
	}
	if !hasScenarioProposalStatus(ws.Proposals, "proposal.taskjuggler.linked-open", "accepted") {
		t.Fatalf("linked proposal was not accepted: %#v", ws.Proposals)
	}
	if !hasProposalDecisionAudit(ws.AuditRecords, "proposal.taskjuggler.linked-open", "proposal_accepted") {
		t.Fatalf("proposal acceptance audit was not loaded: %#v", ws.AuditRecords)
	}
}

func TestScenarioApplyAfterLinkedProposalAcceptedDoesNotDecideAgain(t *testing.T) {
	projectPath := copyScenarioProjectFixture(t)
	writeTaskJugglerDateScenarioFixture(t, projectPath, "scenario.taskjuggler.already-accepted")
	writeScenarioProposalFixture(t, projectPath, "proposal.taskjuggler.already-accepted", "scenario.taskjuggler.already-accepted", "accepted")
	store := filestore.New(projectPath)

	approveScenarioFixture(t, app.NewScenarioService(store), "scenario.taskjuggler.already-accepted")
	result, err := app.NewScenarioService(store).Apply(context.Background(), app.ScenarioApplyRequest{
		ID: "scenario.taskjuggler.already-accepted", ActorID: "actor.human.operator", Reason: "Apply accepted dates.", Now: fixedScenarioApplyTestTime(),
	})
	if err != nil || !result.Applied {
		t.Fatalf("Apply result = %#v, err = %v", result, err)
	}
	if len(result.LinkedProposals) != 1 || result.LinkedProposals[0].PreviousStatus != "accepted" || result.LinkedProposals[0].NewStatus != "accepted" || result.LinkedProposals[0].DecisionAuditRecordPreview != nil {
		t.Fatalf("linked proposals = %#v", result.LinkedProposals)
	}
	ws, diags := store.Load(context.Background())
	if len(diags) != 0 {
		t.Fatalf("load diagnostics = %#v", diags)
	}
	if hasProposalDecisionAudit(ws.AuditRecords, "proposal.taskjuggler.already-accepted", "proposal_accepted") {
		t.Fatalf("scenario apply created a second proposal decision: %#v", ws.AuditRecords)
	}
}

func TestScenarioApplyRefusesLinkedRejectedProposal(t *testing.T) {
	projectPath := copyScenarioProjectFixture(t)
	writeTaskJugglerDateScenarioFixture(t, projectPath, "scenario.taskjuggler.rejected")
	writeScenarioProposalFixture(t, projectPath, "proposal.taskjuggler.rejected", "scenario.taskjuggler.rejected", "rejected")
	store := filestore.New(projectPath)

	approveScenarioFixture(t, app.NewScenarioService(store), "scenario.taskjuggler.rejected")
	result, err := app.NewScenarioService(store).Apply(context.Background(), app.ScenarioApplyRequest{
		ID: "scenario.taskjuggler.rejected", ActorID: "actor.human.operator", Reason: "Try rejected dates.", Now: fixedScenarioApplyTestTime(),
	})
	if !errors.Is(err, app.ErrValidationFailed) || !hasScenarioDiagnostic(result.Errors, "scenario_linked_proposal_rejected") {
		t.Fatalf("Apply result = %#v, err = %v", result, err)
	}
	ws, diags := store.Load(context.Background())
	if len(diags) != 0 {
		t.Fatalf("load diagnostics = %#v", diags)
	}
	if !hasScenarioStatus(ws.Scenarios, "scenario.taskjuggler.rejected", "accepted") {
		t.Fatalf("rejected scenario was mutated")
	}
}

func TestMovedTaskDateScenarioPreviewMatchesApply(t *testing.T) {
	projectPath := copyScenarioProjectFixture(t)
	configureMovedTaskDateFixture(t, projectPath)
	store := filestore.New(projectPath)
	ctx := context.Background()

	currentWeek28, err := app.NewWorkloadService(store).Calculate(ctx, app.WorkloadRequest{Week: "2026-W28"})
	if err != nil {
		t.Fatal(err)
	}
	previewWeek28, err := app.NewWorkloadService(store).Calculate(ctx, app.WorkloadRequest{Week: "2026-W28", ScenarioID: "scenario.move-validation-to-week-29"})
	if err != nil {
		t.Fatal(err)
	}
	if got := findWorkloadRow(t, currentWeek28.Resources, "resource.human.ivan", "hours").Remaining; got != 8 {
		t.Fatalf("current W28 remaining = %v, want 8", got)
	}
	if got := findWorkloadRow(t, previewWeek28.Resources, "resource.human.ivan", "hours").Remaining; got != 0 {
		t.Fatalf("scenario W28 remaining = %v, want 0", got)
	}

	preview, err := app.NewWorkloadService(store).Calculate(ctx, app.WorkloadRequest{Week: "2026-W29", ScenarioID: "scenario.move-validation-to-week-29"})
	if err != nil {
		t.Fatal(err)
	}
	previewIvan := findWorkloadRow(t, preview.Resources, "resource.human.ivan", "hours")
	if previewIvan.Remaining != 36 || previewIvan.Capacity != 32 || previewIvan.Overload != 4 {
		t.Fatalf("preview Ivan row = %#v, want remaining/capacity/overload 36/32/4", previewIvan)
	}

	currentDashboard, err := app.NewReportService(store).Dashboard(ctx, app.DashboardReportRequest{
		ProjectPath: projectPath, Week: "2026-W29", GeneratedAt: fixedScenarioApplyTestTime(),
	})
	if err != nil {
		t.Fatal(err)
	}
	dashboard, err := app.NewReportService(store).Dashboard(ctx, app.DashboardReportRequest{
		ProjectPath: projectPath, Week: "2026-W29", ScenarioID: "scenario.move-validation-to-week-29", GeneratedAt: fixedScenarioApplyTestTime(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if dashboard.ScenarioID != "scenario.move-validation-to-week-29" || dashboard.OpenProjectOverlay.ScenarioID != dashboard.ScenarioID {
		t.Fatalf("scenario markers = overview %q overlay %q", dashboard.ScenarioID, dashboard.OpenProjectOverlay.ScenarioID)
	}
	var moved reports.DashboardGanttTask
	for _, task := range dashboard.Gantt.Tasks {
		if task.ID == "task.op.1234" {
			moved = task
			break
		}
	}
	if moved.PlannedStart != "2026-07-13" || moved.PlannedFinish != "2026-07-17" {
		t.Fatalf("scenario Gantt task = %#v", moved)
	}
	if len(moved.Allocations) == 0 || moved.Allocations[0].ParticipationWindowSource != "task_window" || moved.Allocations[0].StartDate != "2026-07-13" {
		t.Fatalf("scenario Gantt allocations = %#v", moved.Allocations)
	}
	if !hasReportIssue(currentDashboard.Warnings, "dependency_successor_starts_before_predecessor_finish") || hasReportIssue(dashboard.Warnings, "dependency_successor_starts_before_predecessor_finish") {
		t.Fatalf("dependency warning did not follow moved dates: current=%#v scenario=%#v", currentDashboard.Warnings, dashboard.Warnings)
	}
	forecastFound := false
	for _, row := range dashboard.Tracking {
		if row.TaskID != "task.op.1234" {
			continue
		}
		for _, demand := range row.Demands {
			if demand.DemandID == "resource_demand.task-op-1234.implementer" && demand.Forecast == 8 {
				forecastFound = true
			}
		}
	}
	if !forecastFound {
		t.Fatalf("scenario dashboard forecast did not include moved task: %#v", dashboard.Tracking)
	}

	diff, err := app.NewScenarioService(store).Diff(ctx, app.ScenarioDiffRequest{ID: "scenario.move-validation-to-week-29", Against: "current", Week: "2026-W29"})
	if err != nil {
		t.Fatal(err)
	}
	if got := findWorkloadRow(t, diff.WorkloadBefore, "resource.human.ivan", "hours").Remaining; got != 28 {
		t.Fatalf("diff before remaining = %v, want 28", got)
	}
	if got := findWorkloadRow(t, diff.WorkloadAfter, "resource.human.ivan", "hours"); got.Remaining != 36 || got.Overload != 4 {
		t.Fatalf("diff after Ivan row = %#v", got)
	}

	approveScenarioFixture(t, app.NewScenarioService(store), "scenario.move-validation-to-week-29")
	apply, err := app.NewScenarioService(store).Apply(ctx, app.ScenarioApplyRequest{
		ID: "scenario.move-validation-to-week-29", ActorID: "actor.human.operator", Now: fixedScenarioApplyTestTime(),
	})
	if err != nil || !apply.Applied {
		t.Fatalf("apply result = %#v, err = %v", apply, err)
	}
	after, err := app.NewWorkloadService(store).Calculate(ctx, app.WorkloadRequest{Week: "2026-W29"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(preview.Resources, after.Resources) {
		t.Fatalf("preview resources = %#v\nafter apply = %#v", preview.Resources, after.Resources)
	}
}

func configureMovedTaskDateFixture(t *testing.T, projectPath string) {
	t.Helper()
	tasksPath := filepath.Join(projectPath, "canonical", "tasks.yaml")
	tasks, err := os.ReadFile(tasksPath)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(tasks), "    tracking_status: in_progress\n", "    tracking_status: in_progress\n    planned_start: \"2026-07-08\"\n    planned_finish: \"2026-07-12\"\n", 1)
	text = strings.Replace(text, "    tracking_status: ready\n", "    tracking_status: ready\n    planned_start: \"2026-07-06\"\n    planned_finish: \"2026-07-10\"\n", 1)
	text += `  - id: task.existing-week-29-load
    title: Existing week 29 load
    tracking_status: ready
    planned_start: "2026-07-13"
    planned_finish: "2026-07-17"
    resource_demands:
      - kind: resource_demand
        id: resource_demand.existing-week-29-load.ivan
`
	if err := os.WriteFile(tasksPath, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	demandsPath := filepath.Join(projectPath, "canonical", "resource_demands.yaml")
	demands, err := os.ReadFile(demandsPath)
	if err != nil {
		t.Fatal(err)
	}
	demandText := string(demands) + `  - id: resource_demand.existing-week-29-load.ivan
    task_ref:
      kind: task
      id: task.existing-week-29-load
    resource_ref:
      kind: resource
      id: resource.human.ivan
    resource_class: human
    role: implementer
    unit: hours
    planned_amount: 28
    remaining_amount: 28
    criticality: required
    status: active
`
	if err := os.WriteFile(demandsPath, []byte(demandText), 0o644); err != nil {
		t.Fatal(err)
	}
	writeScenarioFixture(t, projectPath, "scenario.move-validation-to-week-29", `scenario:
  id: scenario.move-validation-to-week-29
  name: Move validation into loaded week
  status: proposed
  base_ref:
    kind: current_plan
    id: current
  changes:
    - op: set
      path: tasks.task.op.1234.planned_start
      value: "2026-07-13"
    - op: set
      path: tasks.task.op.1234.planned_finish
      value: "2026-07-17"
`)
}

func hasReportIssue(issues []reports.ReportIssue, code string) bool {
	for _, issue := range issues {
		if issue.Code == code {
			return true
		}
	}
	return false
}

func TestScenarioApplyRejectsInvalidTaskDate(t *testing.T) {
	projectPath := copyScenarioProjectFixture(t)
	writeScenarioFixture(t, projectPath, "scenario.taskjuggler.invalid-date", `scenario:
  id: scenario.taskjuggler.invalid-date
  name: Invalid TaskJuggler date
  status: proposed
  base_ref:
    kind: current_plan
    id: current
  changes:
    - op: set
      path: tasks.task.op.1234.planned_start
      value: "not-a-date"
`)
	store := filestore.New(projectPath)
	service := app.NewScenarioService(store)

	approveScenarioFixture(t, service, "scenario.taskjuggler.invalid-date")
	result, err := service.Apply(context.Background(), app.ScenarioApplyRequest{
		ID:     "scenario.taskjuggler.invalid-date",
		DryRun: true,
		Now:    fixedScenarioApplyTestTime(),
	})

	if !errors.Is(err, app.ErrValidationFailed) {
		t.Fatalf("error = %v, want ErrValidationFailed", err)
	}
	if !hasScenarioDiagnostic(result.Errors, "unsupported_scenario_apply_change") {
		t.Fatalf("expected unsupported_scenario_apply_change, got %#v", result.Errors)
	}
}

func TestScenarioApplyReportsUnsupportedChange(t *testing.T) {
	store := filestore.New(copyScenarioProjectFixture(t))
	service := app.NewScenarioService(store)

	approveScenarioFixture(t, service, "scenario.ivan-unavailable-week-28")
	result, err := service.Apply(context.Background(), app.ScenarioApplyRequest{
		ID:     "scenario.ivan-unavailable-week-28",
		DryRun: true,
		Now:    fixedScenarioApplyTestTime(),
	})

	if !errors.Is(err, app.ErrValidationFailed) {
		t.Fatalf("error = %v, want ErrValidationFailed", err)
	}
	if !hasScenarioDiagnostic(result.Errors, "unsupported_scenario_apply_change") {
		t.Fatalf("expected unsupported_scenario_apply_change, got %#v", result.Errors)
	}
}

func TestScenarioApplyRefusesSchedulingOverlayFieldsForNow(t *testing.T) {
	projectPath := copyScenarioProjectFixture(t)
	writeScenarioFixture(t, projectPath, "scenario.scheduling", `scenario:
  id: scenario.scheduling
  name: Scheduling metadata
  status: proposed
  base_ref: {kind: current_plan, id: current}
  changes:
    - op: set
      path: tasks.task.op.1234.priority
      value: 800
`)
	approveScenarioFixture(t, app.NewScenarioService(filestore.New(projectPath)), "scenario.scheduling")
	result, err := app.NewScenarioService(filestore.New(projectPath)).Apply(context.Background(), app.ScenarioApplyRequest{ID: "scenario.scheduling", DryRun: true, Now: fixedScenarioApplyTestTime()})
	if !errors.Is(err, app.ErrValidationFailed) || !hasScenarioDiagnostic(result.Errors, "unsupported_scenario_apply_change") {
		t.Fatalf("want unsupported_scenario_apply_change, got %v %#v", err, result.Errors)
	}
}

func writeScenarioFixture(t *testing.T, projectPath, scenarioID, content string) {
	t.Helper()
	path := filepath.Join(projectPath, "scenarios", scenarioID+".yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write scenario fixture: %v", err)
	}
}

func writeTaskJugglerDateScenarioFixture(t *testing.T, projectPath, scenarioID string) {
	t.Helper()
	writeScenarioFixture(t, projectPath, scenarioID, `scenario:
  id: `+scenarioID+`
  name: TaskJuggler linked candidate
  status: proposed
  base_ref: {kind: current_plan, id: current}
  changes:
    - op: set
      path: tasks.task.op.1234.planned_start
      value: "2026-07-06"
    - op: set
      path: tasks.task.op.1234.planned_finish
      value: "2026-07-13"
`)
}

func writeScenarioProposalFixture(t *testing.T, projectPath, proposalID, scenarioID, status string) {
	t.Helper()
	dir := filepath.Join(projectPath, "proposals", status)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := `proposal:
  id: ` + proposalID + `
  type: taskjuggler_schedule_candidate
  status: ` + status + `
  created_at: "2026-07-15T08:00:00Z"
  created_by: {kind: actor, id: actor.ai.codex.local}
  target_ref: {kind: scenario, id: ` + scenarioID + `}
  suggested_change:
    op: create
    path: scenarios/` + scenarioID + `.yaml
    value: ` + scenarioID + `
  rationale: Generated schedule candidate.
  requires_confirmation: true
`
	if err := os.WriteFile(filepath.Join(dir, proposalID+".yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func hasScenarioSummary(scenarios []app.ScenarioSummary, id string) bool {
	for _, scenario := range scenarios {
		if scenario.ID == id {
			return true
		}
	}
	return false
}

func fixedScenarioApplyTestTime() time.Time {
	return time.Date(2026, 7, 15, 9, 0, 0, 0, time.UTC)
}

func copyScenarioProjectFixture(t *testing.T) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "small-team")
	if err := copyScenarioDir("../../examples/small-team", dst); err != nil {
		t.Fatalf("copy fixture: %v", err)
	}
	return dst
}

func copyScenarioDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

func findDemandRemaining(t *testing.T, demands []domain.ResourceDemand, id string) float64 {
	t.Helper()
	for _, demand := range demands {
		if demand.ID == id {
			return demand.Remaining()
		}
	}
	t.Fatalf("resource demand %s not found", id)
	return 0
}

func findTask(t *testing.T, tasks []domain.Task, id string) domain.Task {
	t.Helper()
	for _, task := range tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("task %s not found", id)
	return domain.Task{}
}

func hasScenarioStatus(scenarios []domain.Scenario, id, status string) bool {
	for _, scenario := range scenarios {
		if scenario.ID == id && scenario.Status == status {
			return true
		}
	}
	return false
}

func hasScenarioProposalStatus(proposals []domain.Proposal, id, status string) bool {
	for _, proposal := range proposals {
		if proposal.ID == id && proposal.Status == status {
			return true
		}
	}
	return false
}

func hasProposalDecisionAudit(records []domain.AuditRecord, proposalID, operation string) bool {
	for _, record := range records {
		if record.TargetRef.Kind == "proposal" && record.TargetRef.ID == proposalID && record.Operation == operation {
			return true
		}
	}
	return false
}

func hasScenarioAudit(records []domain.AuditRecord, id string) bool {
	for _, record := range records {
		if record.ID == id {
			return true
		}
	}
	return false
}

func hasScenarioDiagnostic(diags []app.Diagnostic, code string) bool {
	for _, diag := range diags {
		if diag.Code == code {
			return true
		}
	}
	return false
}

func findWorkloadRow(t *testing.T, rows []app.ResourceWorkload, resourceID, unit string) app.ResourceWorkload {
	t.Helper()
	for _, row := range rows {
		if row.ResourceID == resourceID && row.Unit == unit {
			return row
		}
	}
	t.Fatalf("workload row not found for %s/%s", resourceID, unit)
	return app.ResourceWorkload{}
}

const cancelDependencyScenario = `scenario:
  id: scenario.cancel-repair-pump-dependency
  name: Validation goes ahead of the pump repair
  status: proposed
  base_ref:
    kind: current_plan
    id: current
  created_at: "2026-07-15T09:00:00Z"
  created_by:
    kind: actor
    id: actor.human.operator
  changes:
    - op: set
      path: dependencies.dependency.repair-pump-before-validation.status
      value: cancelled
`

// GAP-032: the operator lets a successor go ahead of its predecessor; a
// scenario cancels the dependency and the audit record names the decision.
func TestScenarioApplyCancelsDependencyWithEvidence(t *testing.T) {
	projectPath := copyScenarioProjectFixture(t)
	writeScenarioFixture(t, projectPath, "scenario.cancel-repair-pump-dependency", cancelDependencyScenario)
	store := filestore.New(projectPath)

	approveScenarioFixture(t, app.NewScenarioService(store), "scenario.cancel-repair-pump-dependency")
	result, err := app.NewScenarioService(store).Apply(context.Background(), app.ScenarioApplyRequest{
		ID:         "scenario.cancel-repair-pump-dependency",
		ActorID:    "actor.human.operator",
		EvidenceID: "evidence.github.pr.45",
		Now:        fixedScenarioApplyTestTime(),
	})
	if err != nil {
		t.Fatalf("Apply returned error: %v %#v", err, result.Errors)
	}
	if len(result.Changes) != 1 || result.Changes[0].TargetKind != "dependency" || result.Changes[0].PreviousValue != "open" || result.Changes[0].NewValue != "cancelled" {
		t.Fatalf("unexpected changes: %#v", result.Changes)
	}
	if !hasPlannedWrite(result.PlannedWrites, "canonical/dependencies.yaml") {
		t.Fatalf("dependencies file not planned: %#v", result.PlannedWrites)
	}
	ws, diags := store.Load(context.Background())
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %#v", diags)
	}
	for _, dependency := range ws.Dependencies {
		if dependency.ID == "dependency.repair-pump-before-validation" && dependency.Status != "cancelled" {
			t.Fatalf("dependency status = %s, want cancelled", dependency.Status)
		}
	}
	var audit *domain.AuditRecord
	for i := range ws.AuditRecords {
		if ws.AuditRecords[i].TargetRef.ID == "scenario.cancel-repair-pump-dependency" {
			audit = &ws.AuditRecords[i]
		}
	}
	if audit == nil || len(audit.EvidenceRefs) != 1 || audit.EvidenceRefs[0].ID != "evidence.github.pr.45" {
		t.Fatalf("audit record does not name the decision evidence: %#v", audit)
	}
}

func TestScenarioApplyCancelDependencyRequiresEvidence(t *testing.T) {
	projectPath := copyScenarioProjectFixture(t)
	writeScenarioFixture(t, projectPath, "scenario.cancel-repair-pump-dependency", cancelDependencyScenario)
	service := app.NewScenarioService(filestore.New(projectPath))

	approveScenarioFixture(t, service, "scenario.cancel-repair-pump-dependency")
	result, err := service.Apply(context.Background(), app.ScenarioApplyRequest{
		ID:      "scenario.cancel-repair-pump-dependency",
		ActorID: "actor.human.operator",
		Now:     fixedScenarioApplyTestTime(),
	})
	if !errors.Is(err, app.ErrValidationFailed) || !hasDiagnostic(result.Errors, "evidence_required") {
		t.Fatalf("want evidence_required, got %v %#v", err, result.Errors)
	}

	result, err = service.Apply(context.Background(), app.ScenarioApplyRequest{
		ID:         "scenario.cancel-repair-pump-dependency",
		ActorID:    "actor.human.operator",
		EvidenceID: "evidence.missing",
		Now:        fixedScenarioApplyTestTime(),
	})
	if !errors.Is(err, app.ErrValidationFailed) || !hasDiagnostic(result.Errors, "evidence_not_found") {
		t.Fatalf("want evidence_not_found, got %v %#v", err, result.Errors)
	}
}

func TestScenarioApplyRefusesOtherDependencyStatuses(t *testing.T) {
	projectPath := copyScenarioProjectFixture(t)
	writeScenarioFixture(t, projectPath, "scenario.cancel-repair-pump-dependency",
		strings.Replace(cancelDependencyScenario, "value: cancelled", "value: resolved", 1))

	approveScenarioFixture(t, app.NewScenarioService(filestore.New(projectPath)), "scenario.cancel-repair-pump-dependency")
	result, err := app.NewScenarioService(filestore.New(projectPath)).Apply(context.Background(), app.ScenarioApplyRequest{
		ID:         "scenario.cancel-repair-pump-dependency",
		ActorID:    "actor.human.operator",
		EvidenceID: "evidence.github.pr.45",
		Now:        fixedScenarioApplyTestTime(),
	})
	if !errors.Is(err, app.ErrValidationFailed) || !hasDiagnostic(result.Errors, "unsupported_scenario_apply_change") {
		t.Fatalf("want unsupported_scenario_apply_change, got %v %#v", err, result.Errors)
	}
}

func approveScenarioFixture(t *testing.T, service app.ScenarioService, id string) {
	t.Helper()
	result, err := service.Accept(context.Background(), app.ScenarioAcceptRequest{
		ID: id, ActorID: "actor.human.operator", Now: fixedScenarioApplyTestTime(),
	})
	if err != nil || !result.Accepted {
		t.Fatalf("accept %s: %v, diagnostics: %#v", id, err, result.Errors)
	}
}

type singlePlanningLoad struct {
	filestore.Store
	calls int
	fail  bool
}

func (l *singlePlanningLoad) Load(context.Context) (domain.Workspace, []app.Diagnostic) {
	panic("unexpected diagnostic load")
}

func (l *singlePlanningLoad) LoadPlanning(ctx context.Context) (domain.Workspace, []app.Diagnostic) {
	l.calls++
	if l.fail || l.calls > 1 {
		return domain.Workspace{}, []app.Diagnostic{{Code: "read_failed", Severity: "error"}}
	}
	return l.Store.LoadPlanning(ctx)
}

func TestScenarioDiffRejectsUnsupportedBase(t *testing.T) {
	loader := &singlePlanningLoad{fail: true}
	service := app.NewScenarioService(loader)
	for _, base := range []string{" ", "current ", "curent", "baseline.2026-07-06.initial"} {
		diff, err := service.Diff(context.Background(), app.ScenarioDiffRequest{ID: "scenario.ivan-unavailable-week-28", Against: base})
		if !errors.Is(err, app.ErrValidationFailed) || len(diff.Errors) != 1 || diff.Errors[0].Code != "unsupported_scenario_diff_base" {
			t.Fatalf("base %q: diff=%+v err=%v", base, diff, err)
		}
		if loader.calls != 0 || diff.Against != "" || len(diff.Changes)+len(diff.TaskChanges)+len(diff.WorkloadBefore)+len(diff.WorkloadAfter) != 0 {
			t.Fatalf("base %q: loads=%d diff=%+v", base, loader.calls, diff)
		}
	}
}

func TestScenarioDiffUsesOnePlanningWorkspace(t *testing.T) {
	loader := &singlePlanningLoad{Store: filestore.New(copyScenarioProjectFixture(t))}
	diff, err := app.NewScenarioService(loader).Diff(context.Background(), app.ScenarioDiffRequest{ID: "scenario.ivan-unavailable-week-28", Week: "2026-W28"})
	if err != nil || loader.calls != 1 {
		t.Fatalf("loads=%d err=%v errors=%v", loader.calls, err, diff.Errors)
	}
	before := findWorkloadRow(t, diff.WorkloadBefore, "resource.human.ivan", "hours")
	after := findWorkloadRow(t, diff.WorkloadAfter, "resource.human.ivan", "hours")
	if before.Capacity != 32 || after.Capacity != 24 {
		t.Fatalf("capacity %g -> %g", before.Capacity, after.Capacity)
	}
}

func TestPlanningLoadFailureStopsDiffAndBacktest(t *testing.T) {
	loader := &singlePlanningLoad{fail: true}
	diff, err := app.NewScenarioService(loader).Diff(context.Background(), app.ScenarioDiffRequest{ID: "missing"})
	if err == nil || len(diff.Errors) != 1 || diff.Errors[0].Code != "read_failed" || len(diff.WorkloadBefore)+len(diff.WorkloadAfter) != 0 {
		t.Fatalf("diff=%+v err=%v", diff, err)
	}
	backtest, err := app.NewCalibrationService(loader).Backtest(context.Background(), app.CalibrationBacktestRequest{})
	if err == nil || len(backtest.Errors) != 1 || backtest.Errors[0].Code != "read_failed" || len(backtest.Windows) != 0 {
		t.Fatalf("backtest=%+v err=%v", backtest, err)
	}
}
