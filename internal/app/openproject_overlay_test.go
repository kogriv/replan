package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kogriv/replan/internal/app"
	"github.com/kogriv/replan/internal/domain"
	"github.com/kogriv/replan/internal/reports"
)

// overlayWorkspace is spreadWorkspace on 2026-09-30, linked to OpenProject,
// with the facts a task page shows: task.a is done and booked, task.b waits on it through a
// dependency still recorded as open, and a proposal is open on task.b's
// demand.
func overlayWorkspace() domain.Workspace {
	ws := spreadWorkspace(true)
	ws.Project.DefaultStatusDate = "2026-09-30"
	for i := range ws.Tasks {
		ws.Tasks[i].SourceRefs = []domain.SourceRef{{Source: "openproject", ObjectType: "work_package", ObjectID: "wp-" + ws.Tasks[i].ID}}
		switch ws.Tasks[i].ID {
		case "task.a":
			ws.Tasks[i].TrackingStatus = "accepted"
		case "task.b":
			ws.Tasks[i].TrackingStatus = "review_ready"
		}
	}
	// task.done plans 12 hours in a 10-hour week, all of them already done:
	// planned load above capacity, nothing remaining.
	done, zero := 12.0, 0.0
	ws.Tasks = append(ws.Tasks, domain.Task{ID: "task.done", Title: "task.done", TrackingStatus: "in_progress", PlannedStart: "2026-10-05", PlannedFinish: "2026-10-09",
		ResourceDemands: []domain.Ref{{Kind: "resource_demand", ID: "resource_demand.done"}},
		SourceRefs:      []domain.SourceRef{{Source: "openproject", ObjectType: "work_package", ObjectID: "wp-task.done"}}})
	ws.ResourceDemands = append(ws.ResourceDemands, domain.ResourceDemand{ID: "resource_demand.done", TaskRef: domain.Ref{Kind: "task", ID: "task.done"},
		ResourceRef: domain.Ref{Kind: "resource", ID: "resource.human.person"}, Unit: "hours", PlannedAmount: done, RemainingAmount: &zero,
		Status: "active", Criticality: "required"})
	ws.Dependencies = []domain.Dependency{{
		ID: "dependency.b-after-a", Type: "finish_to_start", Status: "open", Criticality: "required",
		PredecessorRef: domain.Ref{Kind: "task", ID: "task.a"}, SuccessorRef: domain.Ref{Kind: "task", ID: "task.b"},
	}}
	ws.Evidence = []domain.Evidence{
		{ID: "evidence.a.second", Type: "decision", Subtype: "operator_acceptance", ObservedAt: "2026-09-29T18:00:00+07:00", Summary: "Accepted.",
			Targets: []domain.Ref{{Kind: "task", ID: "task.a"}}},
		{ID: "evidence.a.first", Type: "command_result", ObservedAt: "2026-09-28T10:00:00+07:00", Summary: "Built.",
			Targets: []domain.Ref{{Kind: "task", ID: "task.a"}}},
	}
	ws.Actuals = []domain.Actual{
		{ID: "actual.a.2", Type: "work_consumed", TaskRef: domain.Ref{Kind: "task", ID: "task.a"}, DemandRef: domain.Ref{Kind: "resource_demand", ID: "resource_demand.a"},
			ResourceRef: domain.Ref{Kind: "resource", ID: "resource.environment.slot"}, Amount: 1, Unit: "concurrent_slots", Measurement: "measured", StatusDate: "2026-09-29"},
		{ID: "actual.a.1", Type: "work_consumed", DemandRef: domain.Ref{Kind: "resource_demand", ID: "resource_demand.a"},
			Amount: 1, Unit: "concurrent_slots", OccurredAt: "2026-09-28T09:00:00+07:00"},
	}
	ws.Proposals = []domain.Proposal{
		{ID: "proposal.b.remaining", Type: "remaining_update", Status: "open", TargetRef: domain.Ref{Kind: "resource_demand", ID: "resource_demand.b"}, Rationale: "Less left."},
		{ID: "proposal.b.closed", Type: "remaining_update", Status: "accepted", TargetRef: domain.Ref{Kind: "task", ID: "task.b"}},
	}
	return ws
}

func overlayFor(t *testing.T, ws domain.Workspace) reports.DashboardOpenProjectOverlay {
	t.Helper()
	overview, err := app.NewReportService(stubLoader{ws: ws}).Dashboard(context.Background(), app.DashboardReportRequest{
		ProjectPath: "overlay", GeneratedAt: time.Date(2026, 9, 28, 9, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("Dashboard returned error: %v", err)
	}
	return overview.OpenProjectOverlay
}

func overlayRow(t *testing.T, overlay reports.DashboardOpenProjectOverlay, taskID string) reports.DashboardOpenProjectOverlayWorkPackage {
	t.Helper()
	for _, row := range overlay.WorkPackages {
		if row.RePlanTaskID == taskID {
			return row
		}
	}
	t.Fatalf("no overlay row for %s", taskID)
	return reports.DashboardOpenProjectOverlayWorkPackage{}
}

func TestOverlayVersion2ProjectFields(t *testing.T) {
	overlay := overlayFor(t, overlayWorkspace())
	if overlay.SchemaVersion != 2 {
		t.Fatalf("schema version %d, want 2", overlay.SchemaVersion)
	}
	if overlay.Span.StartDate != "2026-09-28" || overlay.Span.FinishDate != "2026-11-20" || overlay.Span.StatusOffsetDays != 2 || !overlay.Span.StatusInRange {
		t.Errorf("span %+v", overlay.Span)
	}
	if overlay.WarningCount != 1 || overlay.OpenProposalCount != 1 {
		t.Errorf("warnings %d proposals %d, want 1 and 1", overlay.WarningCount, overlay.OpenProposalCount)
	}
	if len(overlay.PersonActions) == 0 {
		t.Fatalf("no person actions; task.b waits on review")
	}
	var reviewAction bool
	for _, action := range overlay.PersonActions {
		if action.TaskID == "task.b" && action.WorkPackageID == "wp-task.b" {
			reviewAction = true
		}
	}
	if !reviewAction {
		t.Errorf("person actions %+v lack task.b with its work package", overlay.PersonActions)
	}

	resources := map[string]reports.DashboardOpenProjectOverlayResource{}
	for _, resource := range overlay.Resources {
		resources[resource.ID] = resource
	}
	person := resources["resource.human.person"]
	if person.Name != "Person" || person.Class != "human" || len(person.WorkingWeekdays) != 5 || person.WorkingWeekdays[0] != "monday" {
		t.Errorf("person %+v", person)
	}
	weeks := map[string]reports.DashboardOpenProjectOverlayWeekBucket{}
	for _, week := range person.Weeks {
		weeks[week.Label] = week
	}
	if weeks["2026-W40"].Capacity != 5 || weeks["2026-W42"].Capacity != 10 || weeks["2026-W42"].Planned != 3 {
		t.Errorf("person weeks W40 %+v W42 %+v", weeks["2026-W40"], weeks["2026-W42"])
	}
	if slot := resources["resource.environment.slot"]; !slot.Concurrent {
		t.Errorf("slot not concurrent: %+v", slot)
	}

	// The slot is double-booked on 2026-10-01 by task.b and task.c. The
	// person's 2026-W41 is over capacity in plan only: task.done has nothing
	// remaining, so, as in `replan workload`, it is not an overloaded week.
	if weeks["2026-W41"].Overload == 0 {
		t.Errorf("person 2026-W41 bucket %+v should show the planned overload", weeks["2026-W41"])
	}
	if len(overlay.OverloadedWeeks) != 1 {
		t.Fatalf("overloaded weeks %+v, want the slot in 2026-W40", overlay.OverloadedWeeks)
	}
	if got := overlay.OverloadedWeeks[0]; got.ResourceID != "resource.environment.slot" || got.Week != "2026-W40" || got.Load != 2 || got.Capacity != 1 || got.Overload != 1 {
		t.Errorf("overloaded week %+v", got)
	}
}

func TestOverlayVersion2TaskFields(t *testing.T) {
	overlay := overlayFor(t, overlayWorkspace())

	a := overlayRow(t, overlay, "task.a")
	if len(a.Evidence) != 2 || a.Evidence[0].ID != "evidence.a.first" || a.Evidence[0].Date != "2026-09-28" || a.Evidence[1].Kind != "operator_acceptance" {
		t.Errorf("evidence not dated and in order: %+v", a.Evidence)
	}
	if len(a.Actuals) != 2 || a.Actuals[0].Date != "2026-09-28" || a.Actuals[0].ResourceName != "Slot" || a.Actuals[1].Date != "2026-09-29" || a.Actuals[1].Measurement != "measured" {
		t.Errorf("actuals: %+v", a.Actuals)
	}
	if a.FirstActualDate != "2026-09-28" || a.LastActualDate != "2026-09-29" {
		t.Errorf("actual window %s..%s", a.FirstActualDate, a.LastActualDate)
	}
	if len(a.Dependencies) != 1 || a.Dependencies[0].Direction != "successor" || a.Dependencies[0].TaskTitle != "task.b" || a.Dependencies[0].WorkPackageID != "wp-task.b" {
		t.Errorf("task.a dependencies %+v", a.Dependencies)
	}
	if len(a.Warnings) != 0 || len(a.OpenProposals) != 0 {
		t.Errorf("task.a warnings %+v proposals %+v", a.Warnings, a.OpenProposals)
	}

	b := overlayRow(t, overlay, "task.b")
	if len(b.Dependencies) != 1 || b.Dependencies[0].Direction != "predecessor" || b.Dependencies[0].TaskStatus != "accepted" || b.Dependencies[0].Status != "open" {
		t.Errorf("task.b dependencies %+v", b.Dependencies)
	}
	// The open dependency on a done predecessor is validate's warning, and
	// it belongs to the task that waits.
	if len(b.Warnings) != 1 || b.Warnings[0].Code != "required_dependency_unresolved" {
		t.Errorf("task.b warnings %+v", b.Warnings)
	}
	if len(b.OpenProposals) != 1 || b.OpenProposals[0].ID != "proposal.b.remaining" || b.OpenProposals[0].TargetID != "resource_demand.b" {
		t.Errorf("task.b proposals %+v", b.OpenProposals)
	}
	if len(b.Evidence) != 0 || len(b.Actuals) != 0 || b.FirstActualDate != "" {
		t.Errorf("task.b has facts it should not: %+v %+v", b.Evidence, b.Actuals)
	}
}

func TestOverlayVersion2LaneCapacity(t *testing.T) {
	overlay := overlayFor(t, overlayWorkspace())
	lane := func(taskID string) reports.DashboardOpenProjectOverlayResourceDemand {
		t.Helper()
		row := overlayRow(t, overlay, taskID)
		if len(row.ResourceDemands) != 1 {
			t.Fatalf("%s lanes %+v", taskID, row.ResourceDemands)
		}
		return row.ResourceDemands[0]
	}
	// 8 hours over ten working days at 10 hours a week of five days.
	if got := lane("task.long"); got.ResourceName != "Person" || got.AmountPerDay != 0.8 || got.DailyCapacity != 2 || got.Concurrent {
		t.Errorf("task.long lane %+v", got)
	}
	// The window opens on a Saturday; the capacity is Monday's.
	if got := lane("task.wkend"); got.DailyCapacity != 2 || got.AmountPerDay != 3 {
		t.Errorf("task.wkend lane %+v", got)
	}
	// A slot demand holds its slot every day against one slot.
	if got := lane("task.b"); !got.Concurrent || got.DailyCapacity != 1 || got.AmountPerDay != 1 || got.ResourceName != "Slot" {
		t.Errorf("task.b lane %+v", got)
	}
}

func TestOverlayClosedDemandLaneStaysVisibleWithoutLoad(t *testing.T) {
	ws := overlayWorkspace()
	for i := range ws.ResourceDemands {
		if ws.ResourceDemands[i].ID == "resource_demand.b" {
			ws.ResourceDemands[i].Status = "superseded"
			ws.ResourceDemands[i].PlannedAmount = 3
			ws.ResourceDemands[i].RemainingAmount = domain.Amount(2)
			ws.ResourceDemands[i].ReservedAmount = 1
		}
	}
	row := overlayRow(t, overlayFor(t, ws), "task.b")
	if len(row.ResourceDemands) != 1 {
		t.Fatalf("task.b demands = %#v", row.ResourceDemands)
	}
	demand := row.ResourceDemands[0]
	if demand.PlannedAmount != 0 || demand.RemainingAmount != 0 || demand.AmountPerDay != 0 || demand.IntensityRatio != 0 || demand.IntensityPercent != 0 || demand.OverCapacity || demand.Overloaded {
		t.Fatalf("superseded demand still loads its lane: %#v", demand)
	}
	if len(demand.Flags) == 0 || demand.Flags[len(demand.Flags)-1] != "superseded" {
		t.Fatalf("superseded demand lost its status history: %#v", demand.Flags)
	}
}

func workloadDashboard(t *testing.T, ws domain.Workspace) reports.DashboardOverview {
	t.Helper()
	got, err := app.NewReportService(stubLoader{ws: ws}).Dashboard(context.Background(), app.DashboardReportRequest{Raw: true})
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the JSON boundary, including non-finite amounts and omitted fields.
	var decoded reports.DashboardOverview
	roundTrip := func(artifact, target any) {
		raw, err := json.Marshal(artifact)
		if err != nil || !bytes.Contains(raw, []byte(`"capacity_known":`)) {
			t.Fatalf("raw workload contract: %v, %s", err, raw)
		}
		if err := json.Unmarshal(raw, target); err != nil {
			t.Fatal(err)
		}
	}
	roundTrip(got.Gantt, &decoded.Gantt)
	roundTrip(got.OpenProjectOverlay, &decoded.OpenProjectOverlay)
	return decoded
}

func TestOverlayExactUnitsAndWeeklyHighlights(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		ws := availabilityExceptionWorkspace("unavailable", "2026-07-18")
		ws.Availabilities = nil
		ws.Resources[0].Class = "ai_agent"
		task := &ws.Tasks[0]
		task.PlannedStart, task.PlannedFinish = "2026-07-08", "2026-07-08"
		task.SourceRefs = []domain.SourceRef{{Source: "openproject", ObjectType: "work_package", ObjectID: "1234"}}
		ws.Capacities = nil
		ws.ResourceDemands = nil
		task.ResourceDemands = nil
		for _, item := range []struct {
			unit             string
			amount, capacity float64
		}{
			{"agent_hours", 2, 1}, {"tokens", 500000, 7000000},
		} {
			ref := domain.Ref{Kind: "resource", ID: ws.Resources[0].ID}
			ws.Capacities = append(ws.Capacities, domain.Capacity{ID: "capacity." + item.unit, ResourceRef: ref, Unit: item.unit, Amount: item.capacity, Period: "week", Type: "periodic_capacity"})
			id := "demand." + item.unit
			task.ResourceDemands = append(task.ResourceDemands, domain.Ref{Kind: "resource_demand", ID: id})
			ws.ResourceDemands = append(ws.ResourceDemands, domain.ResourceDemand{ID: id, TaskRef: domain.Ref{Kind: "task", ID: task.ID}, ResourceRef: ref, ResourceClass: "ai_agent", Unit: item.unit, PlannedAmount: item.amount, RemainingAmount: domain.Amount(item.amount), Status: "active"})
		}
		if reverse {
			slices.Reverse(ws.Capacities)
			slices.Reverse(ws.ResourceDemands)
			slices.Reverse(task.ResourceDemands)
		}
		got := workloadDashboard(t, ws)
		loads, overlay := got.Gantt.ResourceLoads, got.OpenProjectOverlay
		if len(loads) != 2 || len(overlay.Resources) != 2 || len(overlay.OverloadedWeeks) != 1 || overlay.OverloadedWeeks[0].Unit != "agent_hours" {
			t.Fatalf("loads %+v, weeks %+v", loads, overlay.OverloadedWeeks)
		}
		for i, want := range []struct {
			unit                                 string
			planned, capacity, overload, partial float64
		}{
			{"agent_hours", 2, 1, 1, 0.1429}, {"tokens", 500000, 7000000, 0, 1000000},
		} {
			load, resource := loads[i], overlay.Resources[i]
			if load.Unit != want.unit || load.Planned != want.planned || load.Capacity != want.capacity || load.Overload != want.overload || load.DailyAmounts[0] != want.planned || !load.CapacityKnown {
				t.Errorf("load %+v", load)
			}
			bucket := resource.Weeks[0]
			if resource.Unit != want.unit || bucket.Label != "2026-W28" || bucket.Planned != want.planned || bucket.Capacity != want.partial || !bucket.CapacityKnown || (bucket.Overload > 0) != (i == 0) {
				t.Errorf("resource %+v", resource)
			}
		}
		for _, lane := range overlayRow(t, overlay, task.ID).ResourceDemands {
			if lane.Overloaded != (lane.Unit == "agent_hours") {
				t.Errorf("lane %+v", lane)
			}
		}
		var html strings.Builder
		if err := reports.WriteDashboardGanttHTML(&html, got); err != nil {
			t.Fatal(err)
		}
		if strings.Count(html.String(), `class="gantt-allocation-bar overloaded"`) != 1 || !strings.Contains(html.String(), "planned 500000 tokens") || !strings.Contains(html.String(), "planned 2 agent_hours") {
			t.Error("incorrect HTML units or highlights")
		}
	}
}

func TestOverlayDemandOnlyWeekAndUnavailableDay(t *testing.T) {
	ws := availabilityExceptionWorkspace("unavailable", "2026-07-08")
	ws.Tasks[0].PlannedStart, ws.Tasks[0].PlannedFinish = "2026-07-08", "2026-07-08"
	ws.ResourceDemands[0].PlannedAmount, ws.ResourceDemands[0].RemainingAmount = 8, domain.Amount(8)
	operator := domain.Ref{Kind: "resource", ID: "resource.operator"}
	ws.Resources = append(ws.Resources, domain.Resource{ID: operator.ID, Class: "human"})
	ws.Capacities = append(ws.Capacities, domain.Capacity{ID: "capacity.operator", ResourceRef: operator, Unit: "hours", Amount: 24, Period: "week", Type: "periodic_capacity"})
	ws.Tasks = append(ws.Tasks, domain.Task{ID: "task.repair", ResourceDemands: []domain.Ref{{Kind: "resource_demand", ID: "demand.repair"}}, SourceRefs: []domain.SourceRef{{Source: "openproject", ObjectType: "work_package", ObjectID: "1234"}}})
	ws.ResourceDemands = append(ws.ResourceDemands, domain.ResourceDemand{ID: "demand.repair", TaskRef: domain.Ref{Kind: "task", ID: "task.repair"}, ResourceRef: operator, Unit: "hours", PlannedAmount: 42, RemainingAmount: domain.Amount(40), Status: "active", Timing: domain.Timing{PreferredStart: "2026-07-13", PreferredFinish: "2026-07-13"}})
	got := workloadDashboard(t, ws)
	g, overlay := got.Gantt, got.OpenProjectOverlay
	if len(g.ResourceLoads) != 2 || len(overlay.Resources) != 2 || g.DayCount != 6 || len(g.Unscheduled) != 1 || len(g.Tasks) != 1 || g.FinishDate != "2026-07-13" {
		t.Fatalf("gantt %+v", g)
	}
	row := overlayRow(t, overlay, "task.repair")
	if row.PlannedStart != "" || row.PlannedFinish != "" || row.DurationDays != 0 || len(row.ResourceDemands) != 1 || row.ResourceDemands[0].StartOffsetDays != 5 {
		t.Fatalf("undated task %+v", row)
	}
	if len(overlay.OverloadedWeeks) != 1 {
		t.Fatalf("weeks %+v", overlay.OverloadedWeeks)
	}
	if week := overlay.OverloadedWeeks[0]; week.Week != "2026-W29" || week.Capacity != 24 || week.Load != 40 || week.Overload != 16 {
		t.Errorf("week %+v", week)
	}
	for _, load := range g.ResourceLoads {
		if load.ResourceID == operator.ID {
			if b := load.Buckets[1]; b.Planned != 42 || b.Capacity != 3.4286 || b.Overload != 38.5714 || load.DailyAmounts[5] != 42 {
				t.Errorf("partial week %+v", load)
			}
		} else if load.DailyAmounts[0] != 8 || load.Buckets[0].Planned != 8 || load.Buckets[0].Capacity != 16 {
			t.Errorf("Wednesday %+v", load)
		}
	}
	// Removing the only dated task leaves the demand as the entire axis.
	ws.Tasks, ws.ResourceDemands = ws.Tasks[1:], ws.ResourceDemands[1:]
	got = workloadDashboard(t, ws)
	if got.Gantt.DayCount != 1 || len(got.Gantt.Tasks) != 0 || got.Gantt.ResourceLoads[0].DailyAmounts[0] != 42 || len(got.OpenProjectOverlay.OverloadedWeeks) != 1 {
		t.Errorf("demand-only axis %+v", got.Gantt)
	}
}

func TestOverlayKnownZeroAndUnsupportedCapacity(t *testing.T) {
	for _, mode := range []string{"zero", "unavailable", "missing", "monthly", "expired"} {
		t.Run(mode, func(t *testing.T) {
			ws := availabilityExceptionWorkspace("unavailable", "2026-07-08")
			ws.Tasks[0].SourceRefs = []domain.SourceRef{{Source: "openproject", ObjectType: "work_package", ObjectID: "1234"}}
			d := &ws.ResourceDemands[0]
			d.Unit, d.PlannedAmount, d.RemainingAmount = "agent_hours", 2, domain.Amount(2)
			d.Timing = domain.Timing{PreferredStart: "2026-07-08", PreferredFinish: "2026-07-08"}
			ws.Resources[0].Class = "ai_agent"
			ws.Capacities[0].Unit = d.Unit
			ws.Availabilities[0].Exceptions = nil
			switch mode {
			case "zero":
				ws.Capacities[0].Amount = 0
			case "missing":
				ws.Capacities = nil
			case "monthly":
				ws.Capacities[0].Period = "month"
			case "expired":
				ws.Capacities[0].EffectiveTo = "2026-07-05"
			case "unavailable":
				d.Timing = domain.Timing{}
				for _, date := range []string{"2026-07-06", "2026-07-07", "2026-07-08", "2026-07-09", "2026-07-10"} {
					ws.Availabilities[0].Exceptions = append(ws.Availabilities[0].Exceptions, domain.AvailabilityException{Type: "unavailable", Date: date})
				}
			}
			got := workloadDashboard(t, ws)
			load, overlay := got.Gantt.ResourceLoads[0], got.OpenProjectOverlay
			known := mode == "zero" || mode == "unavailable"
			want := 0.0
			if known {
				want = 2
			}
			b := overlay.Resources[0].Weeks[0]
			if b.CapacityKnown != known || b.Capacity != 0 || b.Planned != 2 || b.Overload != want || load.Buckets[0].OverCapacity != known || load.Overload != want {
				t.Errorf("bucket %+v, load %+v", b, load)
			}
			if mode == "unavailable" && !slices.Equal(load.DailyAmounts, []float64{0.4, 0.4, 0.4, 0.4, 0.4}) {
				t.Errorf("daily %+v", load.DailyAmounts)
			}
			lane := overlay.WorkPackages[0].ResourceDemands[0]
			if lane.DailyCapacityKnown != known || lane.CapacityKnown != known || lane.OverCapacity != known || lane.IntensityRatio != 0 {
				t.Errorf("lane %+v", lane)
			}
			var rendered strings.Builder
			if err := reports.WriteDashboardGanttHTML(&rendered, got); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(rendered.String(), "zero capacity") != known || strings.Contains(rendered.String(), "capacity unknown") == known {
				t.Error("zero and unknown capacity must render distinctly")
			}
			if (len(overlay.OverloadedWeeks) == 1) != known || (known && overlay.OverloadedWeeks[0].Overload != 2) {
				t.Errorf("weeks %+v", overlay.OverloadedWeeks)
			}
		})
	}
}

func TestOverlayDemandOutsideDatedTaskAndPartialStatusWeek(t *testing.T) {
	ws := availabilityExceptionWorkspace("unavailable", "2026-07-18")
	ws.Project.DefaultStatusDate = "2026-07-10"
	ws.Tasks[0].PlannedStart, ws.Tasks[0].PlannedFinish = "2026-07-08", "2026-07-08"
	ws.Capacities[0].Amount = 5
	earlier := ws.ResourceDemands[0]
	earlier.ID = "demand.earlier"
	earlier.Timing = domain.Timing{EarliestStart: "2026-07-01", LatestFinish: "2026-07-01"}
	ws.ResourceDemands = append(ws.ResourceDemands, earlier)
	ws.Tasks[0].ResourceDemands = append(ws.Tasks[0].ResourceDemands, domain.Ref{Kind: "resource_demand", ID: earlier.ID})
	got := workloadDashboard(t, ws)
	task := got.Gantt.Tasks[0]
	if task.StartOffsetDays != 7 || task.PlannedStart != "2026-07-08" || task.DurationDays != 1 || len(task.Allocations) != 2 || task.Allocations[0].Overloaded || !task.Allocations[1].Overloaded {
		t.Fatalf("task %+v", task)
	}
	weeks := got.OpenProjectOverlay.OverloadedWeeks
	if len(weeks) != 1 || weeks[0].Week != "2026-W28" || weeks[0].Overload != 5 {
		t.Fatalf("status week %+v", weeks)
	}
}

func TestOverlayWeeklyCalculationErrorIsReported(t *testing.T) {
	// The dashboard looks eight weeks ahead. A five-digit ISO year cannot
	// be passed to workload, even though the status week itself is valid.
	ws := domain.Workspace{Project: domain.Project{ID: "project.edge", DefaultStatusDate: "9999-12-20"}}
	got, err := app.NewReportService(stubLoader{ws: ws}).Dashboard(context.Background(), app.DashboardReportRequest{})
	if !errors.Is(err, app.ErrInvalidPlanInputs) || len(got.Errors) == 0 || !strings.Contains(got.Errors[len(got.Errors)-1].Message, "10000-W") {
		t.Fatalf("dashboard error %v, issues %+v", err, got.Errors)
	}
}
