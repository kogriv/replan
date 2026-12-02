package app

import (
	"testing"

	"github.com/kogriv/replan/internal/domain"
)

func TestCalibrationBacktestUsesOnlyFactsBeforeTheCut(t *testing.T) {
	ws, baseline := backtestFixture()
	scope := domain.CalibrationScope{Resources: []string{"resource.agent"}, Unit: "hours", Tag: "wanted"}
	result := scoreCalibrationBacktest(ws, []domain.Baseline{baseline}, scope, nil, []string{"2026-01-12"}, false)
	if result.EligibleCount != 10 || len(result.Windows) != 1 {
		t.Fatalf("eligible=%d windows=%d", result.EligibleCount, len(result.Windows))
	}
	window := result.Windows[0]
	if window.State != "scored" || window.Until != "" || window.TrainingCount != 8 || window.Factor != 0.5 {
		t.Fatalf("window=%#v", window)
	}
	if len(window.Tasks) != 2 || window.Tasks[0] != "task.score1" || window.Tasks[1] != "task.score2" {
		t.Fatalf("tasks=%v", window.Tasks)
	}
	if window.Raw.MeanAbsoluteError != 2 || window.Raw.MedianAbsoluteError != 2 || window.Raw.Bias != 2 || window.Raw.TotalRatio != 0.5 {
		t.Fatalf("raw=%#v", window.Raw)
	}
	if window.Calibrated.MeanAbsoluteError != 0 || window.Calibrated.MedianAbsoluteError != 0 || window.Calibrated.Bias != 0 || window.Calibrated.TotalRatio != 1 {
		t.Fatalf("calibrated=%#v", window.Calibrated)
	}
	if result.Pooled.Count != 2 || result.Pooled.Calibrated.MeanAbsoluteError != 0 {
		t.Fatalf("pooled=%#v", result.Pooled)
	}

	weekly := scoreCalibrationBacktest(ws, []domain.Baseline{baseline}, scope, nil, nil, true)
	if len(weekly.Windows) != 2 {
		t.Fatalf("weekly windows=%#v", weekly.Windows)
	}
	if weekly.Windows[0].Cut != "2026-01-05" || weekly.Windows[0].State != "skipped" || weekly.Windows[0].SkipReason != "sample_too_small" {
		t.Fatalf("first weekly=%#v", weekly.Windows[0])
	}
	if weekly.Windows[1].Cut != "2026-01-12" || weekly.Windows[1].Until != "2026-01-19" || weekly.Windows[1].State != "scored" || weekly.Windows[1].Factor != 0.5 {
		t.Fatalf("second weekly=%#v", weekly.Windows[1])
	}

	empty := scoreCalibrationBacktest(ws, []domain.Baseline{baseline}, scope, nil, []string{"2026-01-20"}, false)
	if empty.Windows[0].State != "skipped" || empty.Windows[0].SkipReason != "window_empty" || empty.Windows[0].TrainingCount != 10 {
		t.Fatalf("empty window=%#v", empty.Windows[0])
	}
}

func backtestFixture() (domain.Workspace, domain.Baseline) {
	planned := 4.0
	baseline := domain.Baseline{ID: "baseline.test", ApprovedAt: "2026-01-01T00:00:00Z"}
	var ws domain.Workspace
	add := func(id, finish string, actual float64, later bool) {
		taskID, demandID := "task."+id, "demand."+id
		ws.Tasks = append(ws.Tasks, domain.Task{ID: taskID, TrackingStatus: "accepted", Tags: []string{"wanted"}})
		ws.ResourceDemands = append(ws.ResourceDemands, domain.ResourceDemand{
			ID: demandID, TaskRef: domain.Ref{ID: taskID}, ResourceRef: domain.Ref{ID: "resource.agent"}, Unit: "hours",
		})
		baseline.IncludedTasks = append(baseline.IncludedTasks, domain.BaselineTaskEntry{Ref: domain.Ref{ID: taskID}})
		baseline.IncludedDemands = append(baseline.IncludedDemands, domain.BaselineDemandEntry{
			Ref: domain.Ref{ID: demandID}, Task: taskID, Resource: "resource.agent", Unit: "hours", PlannedAmount: &planned,
		})
		ws.AuditRecords = append(ws.AuditRecords,
			domain.AuditRecord{ID: "audit." + id + ".start", Operation: "actual_add_status", TargetRef: domain.Ref{ID: taskID}, NewStatus: "in_progress", StatusDate: "2026-01-08", OccurredAt: "2026-01-08T09:00:00Z"},
			domain.AuditRecord{ID: "audit." + id + ".finish", Operation: "actual_add_status", TargetRef: domain.Ref{ID: taskID}, NewStatus: "accepted", StatusDate: finish, OccurredAt: finish + "T18:00:00Z"},
		)
		ws.Actuals = append(ws.Actuals, domain.Actual{
			ID: "actual." + id, Type: "work_consumed", TaskRef: domain.Ref{ID: taskID}, DemandRef: domain.Ref{ID: demandID},
			ResourceRef: domain.Ref{ID: "resource.agent"}, Unit: "hours", Amount: actual, StatusDate: "2026-01-09",
		})
		if later {
			ws.Actuals = append(ws.Actuals, domain.Actual{
				ID: "actual." + id + ".later", Type: "work_consumed", TaskRef: domain.Ref{ID: taskID}, DemandRef: domain.Ref{ID: demandID},
				ResourceRef: domain.Ref{ID: "resource.agent"}, Unit: "hours", Amount: actual, StatusDate: "2026-01-20",
			})
		}
	}
	for i := 0; i < 8; i++ {
		add(string(rune('a'+i)), "2026-01-10", 2, true)
	}
	add("score1", "2026-01-15", 2, false)
	add("score2", "2026-01-15", 2, false)
	return ws, baseline
}
