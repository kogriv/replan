package app

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"testing"

	"github.com/kogriv/replan/internal/domain"
)

// everyDiagnosticWorkspace is a workspace in which every diagnostic code of
// validateWorkspace and its helpers fires at least once. Its diagnostics,
// in order, are the golden file testdata/validate-every-diagnostic.json.
func everyDiagnosticWorkspace() domain.Workspace {
	nan := math.NaN()
	ref := func(kind, id string) domain.Ref { return domain.Ref{Kind: kind, ID: id} }
	return domain.Workspace{
		Project: domain.Project{
			DefaultStatusDate: "2026-10-10",
			Timezone:          "Asia/Novosibirsk",
			OpenProjectIDs:    "elsewhere",
			Calibration:       &domain.ProjectCalibrationSettings{RequireMeasurement: []string{"resource.missing", "resource.missing"}},
			SourceProfiles: []domain.SourceProfile{
				{Source: "openproject", BaseURL: "https://user:pw@op.example.internal", TokenEnv: "abc-123"},
				{ID: "op.dup", Source: "openproject", BaseURL: "ftp://op.example.internal", ProjectID: "p"},
				{ID: "op.dup", Source: "openproject", ProjectID: "p", TokenEnv: "OPENPROJECT_TOKEN", StatusMap: map[string]string{"Quality gate": "unknown"}},
				{ID: "jira"},
				{ID: "jira.other", Source: "jira"},
				{ID: "github.missing-map", Source: "github", Repository: "owner/repo"},
				{ID: "github.invalid", Source: "github", Repository: "bad", TokenEnv: "bad-token", StatusMap: map[string]string{"open": "unknown"}},
			},
		},
		Policy: domain.Policy{ID: "policy.bad", AIAgents: domain.AIAgentPolicy{DefaultMutationMode: "unbounded"}},
		Actors: []domain.Actor{
			{ID: "actor.ok", Kind: "human", TrustLevel: "high"},
			{ID: "actor.bare"},
			{ID: "actor.multiline\nid", Kind: "human", TrustLevel: "high"},
			{},
			{ID: "actor.ok", Kind: "human", TrustLevel: "high"},
		},
		Resources: []domain.Resource{
			{ID: "resource.ok", Class: "human", Name: "OK", ActorRef: ref("actor", "actor.ok")},
			{ID: "resource.bare", ActorRef: ref("actor", "actor.missing")},
		},
		ResourcePools: []domain.ResourcePool{
			{ID: "pool.bare", Members: []domain.Ref{ref("resource", "resource.missing")}},
		},
		Tasks: []domain.Task{
			{ID: "task.a", Title: "A", TrackingStatus: "accepted", PlannedStart: "2026-10-01", PlannedFinish: "2026-10-20",
				ResourceDemands: []domain.Ref{ref("resource_demand", "demand.a"), ref("resource_demand", "demand.missing")},
				Dependencies:    []domain.Ref{ref("dependency", "dependency.missing")}},
			{ID: "task.b", TrackingStatus: "nonsense", PlannedStart: "10/01/2026", PlannedFinish: "soon", LeadTime: &domain.LeadTime{WorkingDays: 1, CalendarDays: 1}},
			{ID: "task.c", Title: "C", TrackingStatus: "in_progress", PlannedStart: "2026-10-05", PlannedFinish: "2026-10-06",
				Priority: 1001, LeadTime: &domain.LeadTime{WorkingDays: 3},
				ResourceDemands: []domain.Ref{ref("resource_demand", "demand.b"), ref("resource_demand", "demand.c")}},
			{ID: "task.d", Title: "D", TrackingStatus: "not_started",
				ResourceDemands: []domain.Ref{ref("resource_demand", "demand.c")}},
			{ID: "task.e", Title: "E", TrackingStatus: "not_started", PlannedStart: "2026-10-20", PlannedFinish: "2026-10-21"},
		},
		ResourceDemands: []domain.ResourceDemand{
			{ID: "demand.a", TaskRef: ref("task", "task.a"), ResourceRef: ref("resource", "resource.ok"), ResourceClass: "human", Unit: "hours", PlannedAmount: 2,
				OverrunReview: &domain.OverrunReview{AcknowledgedForecast: -1, Unit: "days", ReviewedBy: ref("actor", "actor.missing"),
					EvidenceRefs: []domain.Ref{ref("evidence", "evidence.missing")}}},
			{ID: "demand.b", TaskRef: ref("task", "task.missing"), Status: "weird", Unit: "tokens", Levelled: func() *bool { value := false; return &value }(), PlannedAmount: nan, RemainingAmount: &nan},
			{ID: "demand.c", TaskRef: ref("task", "task.d"), ResourceRef: ref("resource", "resource.missing"), ResourcePoolRef: ref("resource_pool", "pool.missing"), ResourceClass: "human", Unit: "hours"},
			{ID: "demand.orphan", TaskRef: ref("task", "task.a"), ResourceRef: ref("resource", "resource.ok"), ResourceClass: "human", Unit: "hours", PlannedAmount: 1,
				Timing: domain.Timing{EarliestStart: "2026-11-10", LatestFinish: "2026-11-01"}},
			{ID: "demand.bad-timing", TaskRef: ref("task", "task.d"), ResourceRef: ref("resource", "resource.ok"), ResourceClass: "human", Unit: "hours", PlannedAmount: 1,
				Timing: domain.Timing{EarliestStart: "soon", LatestFinish: "later"}},
			{ID: "demand.consumed-remaining", TaskRef: ref("task", "task.a"), ResourceRef: ref("resource", "resource.ok"), ResourceClass: "human", Unit: "hours", Status: "consumed", PlannedAmount: 1, RemainingAmount: domain.Amount(1)},
		},
		Dependencies: []domain.Dependency{
			{ID: "dependency.bad", Type: "sideways", Status: "maybe", Criticality: "kinda", OwnerRef: ref("actor", "actor.missing"), ExpectedResolutionDate: "next week",
				SourceRefs: []domain.SourceRef{{Source: "openproject"}}},
			{ID: "dependency.external", Type: "external_dependency", Status: "open", Criticality: "required", SuccessorRef: ref("task", "task.missing")},
			{ID: "dependency.self", Type: "finish_to_start", Status: "open", Criticality: "required", PredecessorRef: ref("task", "task.c"), SuccessorRef: ref("task", "task.c"),
				SourceRefs: []domain.SourceRef{{Source: "openproject", ObjectType: "relation", ObjectID: "1"}}},
			{ID: "dependency.fs", Type: "finish_to_start", Status: "open", Criticality: "required", PredecessorRef: ref("task", "task.c"), SuccessorRef: ref("task", "task.a"),
				SourceRefs: []domain.SourceRef{{Source: "openproject", ObjectType: "relation", ObjectID: "1"}}},
			{ID: "dependency.fs2", Type: "finish_to_start", Status: "open", Criticality: "optional", PredecessorRef: ref("task", "task.c"), SuccessorRef: ref("task", "task.a")},
			{ID: "dependency.unknown-dates", Type: "finish_to_start", Status: "open", Criticality: "optional", PredecessorRef: ref("task", "task.d"), SuccessorRef: ref("task", "task.d")},
			{ID: "dependency.blocks", Type: "blocks", Status: "open", Criticality: "optional", PredecessorRef: ref("task", "task.a"), SuccessorRef: ref("task", "task.c")},
			{ID: "dependency.no-pred", Type: "finish_to_start", Status: "open", Criticality: "optional", PredecessorRef: ref("task", "task.missing")},
			{ID: "dependency.no-pred-id", Type: "finish_to_start", Status: "open", Criticality: "optional", SuccessorRef: ref("task", "task.c")},
			{ID: "dependency.ahead", Type: "requires_input_from", Status: "open", Criticality: "required", PredecessorRef: ref("task", "task.c"), SuccessorRef: ref("task", "task.e")},
			{ID: "dependency.undated", Type: "requires_input_from", Status: "open", Criticality: "required", PredecessorRef: ref("task", "task.c"), SuccessorRef: ref("task", "task.d")},
		},
		Deadlines: []domain.Deadline{
			{ID: "deadline.bad-target", TargetRef: ref("resource", "resource.ok"), Type: "due_date", DueDate: "2026-10-10", Criticality: "hard"},
			{ID: "deadline.bad-type", TargetRef: ref("task", "task.a"), Type: "sideways", DueDate: "2026-10-10", Criticality: "hard"},
			{ID: "deadline.bad-criticality", TargetRef: ref("task", "task.a"), Type: "due_date", DueDate: "2026-10-10", Criticality: "required"},
			{ID: "deadline.bad-date", TargetRef: ref("task", "task.a"), Type: "due_date", DueDate: "tomorrow", Criticality: "hard"},
			{ID: "deadline.bad-timestamp", TargetRef: ref("task", "task.a"), Type: "due_timestamp", DueTimestamp: "soon", Criticality: "hard"},
		},
		Capacities: []domain.Capacity{
			{ID: "capacity.bad", ResourceRef: ref("resource", "resource.missing"), EffectiveFrom: "2026-10-10", EffectiveTo: "2026-10-01"},
			{ID: "capacity.date", ResourceRef: ref("resource", "resource.ok"), Unit: "hours", Type: "weekly", EffectiveFrom: "tomorrow"},
		},
		Availabilities: []domain.Availability{{ID: "availability.bad", ResourceRef: ref("resource", "resource.missing")}},
		Baselines: []domain.Baseline{
			{ID: "baseline.bad", Scope: "everything",
				IncludedTasks: []domain.BaselineTaskEntry{
					{Ref: ref("task", "task.a"), PlannedStart: "soon"},
					{Ref: ref("task", "task.c"), PlannedStart: "2026-10-10", PlannedFinish: "2026-10-01"},
				},
				IncludedDemands: []domain.BaselineDemandEntry{
					{Ref: ref("resource_demand", "demand.a"), Resource: "resource.ok"},
					{Ref: ref("resource_demand", "demand.b"), Task: "task.b", PlannedAmount: &nan},
				},
				Seal: &domain.BaselineSeal{Algorithm: "md5", Digest: "bad"},
			},
			{ID: "baseline.modified", ApprovedBy: ref("actor", "actor.ok"), Seal: &domain.BaselineSeal{Algorithm: "sha256", Digest: "bad"}},
			{ID: "baseline/invalid", ApprovedBy: ref("actor", "actor.ok")},
		},
		Calibrations: []domain.Calibration{
			{ID: "calibration.unsealed", ApprovedBy: ref("actor", "actor.ok"), Scope: domain.CalibrationScope{Since: "yesterday", RequireMeasurement: []string{"resource.outside"}}, Result: domain.CalibrationResult{Count: 1}},
			{ID: "calibration.modified", ApprovedBy: ref("actor", "actor.ok"), SourceBaselines: []domain.CalibrationSourceBaseline{{ID: "baseline.modified", SealSHA256: "other"}}, SealSHA256: "bad"},
			{ID: "calibration.unknown-method", ApprovedBy: ref("actor", "actor.ok"), Result: domain.CalibrationResult{Method: "mystery"}},
			{ID: "calibration.missing-band-factor", ApprovedBy: ref("actor", "actor.ok"), Result: domain.CalibrationResult{Method: "size_bands", SizeBands: []domain.CalibrationSizeBand{{Count: 1}}}},
			{ID: "calibration.prior-without-source", ApprovedBy: ref("actor", "actor.ok"), Result: domain.CalibrationResult{Method: "prior", Factor: .2}},
		},
		Actuals: []domain.Actual{
			{ID: "actual.bad", Amount: 1, Measurement: "guessed"},
			{ID: "actual.original", Type: "work_consumed", DemandRef: ref("resource_demand", "demand.a"), Unit: "hours", AcceptedBy: ref("actor", "actor.ok")},
			{ID: "actual.status", Type: "status", AcceptedBy: ref("actor", "actor.ok")},
			{ID: "actual.correction.invalid-ref", Type: "correction", CorrectedAmount: domain.Amount(1), AcceptedBy: ref("actor", "actor.ok")},
			{ID: "actual.correction.dangling", Type: "correction", CorrectsRef: ref("actual", "actual.missing"), CorrectedAmount: domain.Amount(1), AcceptedBy: ref("actor", "actor.ok")},
			{ID: "actual.correction.status", Type: "correction", CorrectsRef: ref("actual", "actual.status"), CorrectedAmount: domain.Amount(1), AcceptedBy: ref("actor", "actor.ok")},
			{ID: "actual.correction.bad", Type: "correction", CorrectsRef: ref("actual", "actual.original"), CorrectedAmount: &nan, CorrectedStatusDate: "soon", DemandRef: ref("resource_demand", "demand.b"), Unit: "days", AcceptedBy: ref("actor", "actor.ok")},
			{ID: "actual.wrong-date", Type: "work_consumed", OccurredAt: "2026-01-01T23:30:00Z", StatusDate: "2026-01-01", AcceptedBy: ref("actor", "actor.ok")},
		},
		Evidence:  []domain.Evidence{{ID: "evidence.bad"}},
		Proposals: []domain.Proposal{{ID: "proposal.bad", Status: "pending"}},
		Scenarios: []domain.Scenario{{ID: "scenario.bad", Status: "pending"}},
		AuditRecords: []domain.AuditRecord{
			{ID: "audit.bad"},
			{ID: "audit.status", OccurredAt: "2026-01-01T23:30:00Z", ActorRef: ref("actor", "actor.ok"), Operation: "actual_add_status", TargetRef: ref("task", "task.a"), NewStatus: "accepted", StatusDate: "2026-01-01"},
			{ID: "audit.correction.invalid", ActorRef: ref("actor", "actor.ok"), Operation: "actual_correct_status", StatusDate: "soon"},
			{ID: "audit.correction.nonstatus", ActorRef: ref("actor", "actor.ok"), Operation: "actual_correct_status", CorrectsRef: func() *domain.Ref { value := ref("audit_record", "audit.bad"); return &value }(), StatusDate: "2026-01-02"},
		},
	}
}

func validateForGolden(ws domain.Workspace) ValidateResult {
	result := ValidateResult{Warnings: []Diagnostic{}, Errors: []Diagnostic{}}
	validateWorkspace(&result, ws)
	return result
}

func checkGolden(t *testing.T, name string, value any) {
	t.Helper()
	got, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("testdata", name)
	if os.Getenv("REPLAN_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v (REPLAN_UPDATE_GOLDEN=1 writes it)", path, err)
	}
	if string(got) != string(want) {
		t.Fatalf("diagnostics differ from %s", path)
	}
}

func TestValidateEveryDiagnosticGolden(t *testing.T) {
	checkGolden(t, "validate-every-diagnostic.json", validateForGolden(everyDiagnosticWorkspace()))
}

// The fixture covers every code the validator source can emit.
func TestValidateFixtureTriggersEveryDiagnosticCode(t *testing.T) {
	all := map[string]bool{}
	codes := regexp.MustCompile(`(?:add(?:Error|Warning)\(result, |v\.(?:errorf|warn)\(|Code:\s*)"([a-z_]+)"`)
	for _, path := range []string{"validate.go", "strict_plan_inputs.go"} {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range codes.FindAllSubmatch(source, -1) {
			all[string(m[1])] = true
		}
	}
	// A few codes need a project without a status date or time zone, so the
	// same workspace is validated once more without them.
	withoutStatusDate := everyDiagnosticWorkspace()
	withoutStatusDate.Project.DefaultStatusDate = ""
	withoutStatusDate.Project.Timezone = ""
	seen := map[string]bool{}
	workspaces := []domain.Workspace{everyDiagnosticWorkspace(), withoutStatusDate}
	for _, tc := range strictInputCases() {
		ws := strictInputWorkspace()
		tc.change(&ws)
		workspaces = append(workspaces, ws)
	}
	for _, ws := range workspaces {
		result := validateForGolden(ws)
		for _, d := range append(append([]Diagnostic{}, result.Errors...), result.Warnings...) {
			seen[d.Code] = true
		}
	}
	var missing []string
	for code := range all {
		if !seen[code] {
			missing = append(missing, code)
		}
	}
	sort.Strings(missing)
	if len(all) < 50 || len(missing) > 0 {
		t.Fatalf("validator codes: %d; not triggered by the fixtures: %v", len(all), missing)
	}
}
