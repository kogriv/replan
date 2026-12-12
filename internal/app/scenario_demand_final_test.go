package app_test

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"testing"

	"github.com/kogriv/replan/internal/app"
	"github.com/kogriv/replan/internal/domain"
	"github.com/kogriv/replan/internal/storage/filestore"
)

func TestScenarioFinalDemandParity(t *testing.T) {
	const id = "scenario.final-demand"
	const five = "    - {op: set, path: resource_demands.resource_demand.task-op-1234.implementer.remaining_amount, value: 5}\n"
	const zero = "    - {op: set, path: resource_demands.resource_demand.task-op-1234.implementer.remaining_amount, value: 0}\n"
	const early = "    - {op: set, path: tasks.task.op.1234.planned_finish, value: \"2026-07-10\"}\n"
	const late = "    - {op: set, path: tasks.task.op.1234.planned_finish, value: \"2026-07-17\"}\n"
	for _, tc := range []struct {
		name, changes, code string
		consumed            bool
	}{
		{"corrected amount", five + zero, "", true},
		{"consumed", zero + five, "consumed_demand_has_remaining", true},
		{"date only", early, "invalid_demand_window", false},
		{"date and amount", five + early, "invalid_demand_window", false},
		{"corrected finish", early + late, "", false},
		{"corrected finish and amount", early + five + late, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := copyScenarioProjectFixture(t)
			path := filepath.Join(dir, "canonical", "resource_demands.yaml")
			if tc.consumed {
				replaceInFile(t, path, "remaining_amount: 8\n    criticality: required\n    status: active", "remaining_amount: 0\n    criticality: required\n    status: consumed")
			} else {
				replaceInFile(t, path, "remaining_amount: 8", "remaining_amount: 8\n    timing:\n      earliest_start: \"2026-07-14\"")
			}
			writeScenarioFixture(t, dir, id, `scenario:
  id: scenario.final-demand
  name: Final demand
  status: accepted
  base_ref: {kind: current_plan, id: current}
  changes:
`+tc.changes)
			check := func(op string, diags []app.Diagnostic, err error) {
				t.Helper()
				if tc.code == "" {
					if err != nil || len(diags) != 0 {
						t.Errorf("%s failed: %v %v", op, err, diags)
					}
				} else if len(diags) != 1 || diags[0].Code != tc.code || diags[0].Target.ID != "resource_demand.task-op-1234.implementer" || (op != "overlay" && err == nil) {
					t.Errorf("%s got %v %v, want %s on implementer", op, err, diags, tc.code)
				}
			}
			store := filestore.New(dir)
			service := app.NewScenarioService(store)
			ws, _ := store.Load(ctx)
			check("overlay", app.ApplyScenarioOverlay(ws, id).Errors, nil)
			diff, err := service.Diff(ctx, app.ScenarioDiffRequest{ID: id, Week: "2026-W28"})
			check("diff", diff.Errors, err)
			if _, err := service.Show(ctx, app.ScenarioShowRequest{ID: id}); err != nil {
				t.Errorf("show: %v", err)
			}
			for i := range ws.Scenarios {
				if ws.Scenarios[i].ID == id {
					ws.Scenarios[i].Status = "proposed"
				}
			}
			accept, err := app.NewScenarioService(scenarioStaticLoader{ws}).Accept(ctx, app.ScenarioAcceptRequest{ID: id, DryRun: true})
			check("accept", accept.Errors, err)
			req := app.ScenarioApplyRequest{ID: id, ActorID: "actor.human.operator", DryRun: true, Now: fixedScenarioApplyTestTime()}
			preview, err := service.Apply(ctx, req)
			check("preview", preview.Errors, err)
			req.DryRun = false
			applied, err := service.Apply(ctx, req)
			check("apply", applied.Errors, err)
			if applied.Applied != (tc.code == "") {
				t.Errorf("applied = %v, expected diagnostic %q", applied.Applied, tc.code)
			}
			if len(preview.WrittenFiles) != 0 || (tc.code != "" && (len(applied.WrittenFiles) != 0 || len(preview.PlannedWrites) != 0)) {
				t.Fatal("unexpected writes")
			}
		})
	}
}

func TestScenarioDemandProjectionScope(t *testing.T) {
	ws := domain.Workspace{
		Tasks: []domain.Task{{ID: "a"}, {ID: "b"}},
		ResourceDemands: []domain.ResourceDemand{{
			ID: "d", TaskRef: domain.Ref{ID: "b"}, Status: "consumed", RemainingAmount: domain.Amount(1),
		}},
		Scenarios: []domain.Scenario{{ID: "s", Status: "accepted", Changes: []domain.ScenarioChange{
			{Op: "replace", Path: "tasks.a.planned_finish", Value: "2026-07-10"},
		}}},
	}
	service := app.NewScenarioService(scenarioStaticLoader{ws})
	req := app.ScenarioApplyRequest{ID: "s", DryRun: true}
	if result, err := service.Apply(t.Context(), req); err != nil {
		t.Fatalf("unrelated demand blocked preview: %v %v", err, result.Errors)
	}
	if result := app.ApplyScenarioOverlay(ws, "s"); len(result.Errors) != 0 || ws.Tasks[0].PlannedFinish != "" {
		t.Fatalf("unexpected overlay errors or input mutation: %v %v", result.Errors, ws.Tasks)
	}
	ws.Scenarios[0].Changes[0] = domain.ScenarioChange{Op: "add", Path: "resource_demands.d.remaining_amount", Value: 5}
	result, _ := service.Apply(t.Context(), req)
	if len(result.Errors) != 1 || result.Errors[0].Code != "unsupported_scenario_apply_change" {
		t.Fatalf("unsupported apply: %v", result.Errors)
	}
	overlay := app.ApplyScenarioOverlay(ws, "s")
	if len(overlay.Errors) != 1 || overlay.Errors[0].Code != "unsupported_scenario_change" {
		t.Fatalf("unsupported overlay: %v", overlay.Errors)
	}
}

func TestScenarioNonFiniteDemandBeforeCorrection(t *testing.T) {
	const path = "resource_demands.d.remaining_amount"
	ws := domain.Workspace{ResourceDemands: []domain.ResourceDemand{{ID: "d"}}, Scenarios: []domain.Scenario{{
		ID: "s", Status: "accepted", Changes: []domain.ScenarioChange{
			{Op: "set", Path: path, Value: math.Inf(1)}, {Op: "set", Path: path, Value: 0},
		},
	}}}
	s := app.NewScenarioService(scenarioStaticLoader{ws})
	ctx := context.Background()
	show, _ := s.Show(ctx, app.ScenarioShowRequest{ID: "s"})
	diff, _ := s.Diff(ctx, app.ScenarioDiffRequest{ID: "s"})
	apply, _ := s.Apply(ctx, app.ScenarioApplyRequest{ID: "s", DryRun: true})
	for _, diags := range [][]app.Diagnostic{show.Errors, diff.Errors, apply.Errors, app.ApplyScenarioOverlay(ws, "s").Errors} {
		if !hasScenarioDiagnostic(diags, "invalid_scenario_change_value") {
			t.Errorf("expected non-finite value rejection: %v", diags)
		}
	}
	if _, err := json.Marshal([]any{show, diff, apply}); err != nil {
		t.Fatal(err)
	}
}
