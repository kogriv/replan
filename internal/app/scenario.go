package app

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kogriv/replan/internal/domain"
	"gopkg.in/yaml.v3"
)

type ScenarioService struct {
	loader WorkspaceLoader
}

type ScenarioListRequest struct{}

type ScenarioShowRequest struct {
	ID string
}

type ScenarioDiffRequest struct {
	ID      string
	Against string // Empty defaults to current for service callers.
	Week    string
}

// ValidateScenarioDiffBase checks an explicit comparison base.
func ValidateScenarioDiffBase(base string) *Diagnostic {
	if base == "current" {
		return nil
	}
	return &Diagnostic{
		Code:     "unsupported_scenario_diff_base",
		Message:  fmt.Sprintf("scenario diff supports only --against current, got %q", base),
		Severity: "error",
	}
}

type ScenarioApplyRequest struct {
	ID      string
	ActorID string
	Reason  string
	// EvidenceID identifies evidence for the decision. Applying a dependency
	// cancellation requires it.
	EvidenceID string
	DryRun     bool
	Now        time.Time
}

type ScenarioAcceptRequest ScenarioApplyRequest

type ScenarioAcceptResult struct {
	DryRun             bool                `json:"dry_run"`
	Accepted           bool                `json:"accepted"`
	ScenarioID         string              `json:"scenario_id"`
	PreviousStatus     string              `json:"previous_status,omitempty"`
	NewStatus          string              `json:"new_status,omitempty"`
	PlannedWrites      []PlannedWrite      `json:"planned_writes"`
	WrittenFiles       []string            `json:"written_files,omitempty"`
	AuditRecordPreview *domain.AuditRecord `json:"audit_record_preview,omitempty"`
	Validation         *ValidateResult     `json:"validation,omitempty"`
	Warnings           []Diagnostic        `json:"warnings"`
	Errors             []Diagnostic        `json:"errors"`
}

type ScenarioListResult struct {
	Scenarios []ScenarioSummary `json:"scenarios"`
	Warnings  []Diagnostic      `json:"warnings"`
	Errors    []Diagnostic      `json:"errors"`
}

type ScenarioSummary struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	BaseKind  string `json:"base_kind,omitempty"`
	BaseID    string `json:"base_id,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
	Changes   int    `json:"changes"`
}

type ScenarioShowResult struct {
	Scenario       domain.Scenario         `json:"scenario"`
	DisplayChanges []ScenarioDisplayChange `json:"-"`
	Warnings       []Diagnostic            `json:"warnings"`
	Errors         []Diagnostic            `json:"errors"`
}

type ScenarioDisplayChange struct {
	Target string
	Field  string
	From   string
	To     string
}

type ScenarioDiffResult struct {
	ScenarioID        string                  `json:"scenario_id"`
	ScenarioName      string                  `json:"scenario_name"`
	Against           string                  `json:"against"`
	Week              string                  `json:"week,omitempty"`
	Changes           []domain.ScenarioChange `json:"changes"`
	TaskChanges       []ScenarioTaskChange    `json:"task_changes"`
	AffectedResources []string                `json:"affected_resources"`
	WorkloadBefore    []ResourceWorkload      `json:"workload_before"`
	WorkloadAfter     []ResourceWorkload      `json:"workload_after"`
	Warnings          []Diagnostic            `json:"warnings"`
	Errors            []Diagnostic            `json:"errors"`
}

type ScenarioTaskChange struct {
	TaskID        string `json:"task_id"`
	TaskTitle     string `json:"task_title"`
	Field         string `json:"field"`
	CurrentValue  string `json:"current_value"`
	ScenarioValue string `json:"scenario_value"`
}

type ScenarioApplyResult struct {
	DryRun             bool                     `json:"dry_run"`
	Applied            bool                     `json:"applied"`
	ScenarioID         string                   `json:"scenario_id"`
	ScenarioName       string                   `json:"scenario_name"`
	PreviousStatus     string                   `json:"previous_status,omitempty"`
	NewStatus          string                   `json:"new_status,omitempty"`
	Changes            []ScenarioApplyChange    `json:"changes"`
	PlannedWrites      []PlannedWrite           `json:"planned_writes"`
	WrittenFiles       []string                 `json:"written_files,omitempty"`
	AuditRecordPreview domain.AuditRecord       `json:"audit_record_preview"`
	LinkedProposals    []ScenarioLinkedProposal `json:"linked_proposals"`
	Validation         *ValidateResult          `json:"validation,omitempty"`
	Warnings           []Diagnostic             `json:"warnings"`
	Errors             []Diagnostic             `json:"errors"`
}

type ScenarioLinkedProposal struct {
	ID                         string              `json:"id"`
	PreviousStatus             string              `json:"previous_status"`
	NewStatus                  string              `json:"new_status"`
	DecisionAuditRecordPreview *domain.AuditRecord `json:"decision_audit_record_preview,omitempty"`
}

type ScenarioApplyChange struct {
	Op            string `json:"op"`
	Path          string `json:"path"`
	TargetKind    string `json:"target_kind"`
	TargetID      string `json:"target_id"`
	Field         string `json:"field"`
	PreviousValue any    `json:"previous_value"`
	NewValue      any    `json:"new_value"`
	Description   string `json:"description"`
}

type ScenarioWriter interface {
	ApplyScenarioChanges(scenarioID string, changes []ScenarioApplyChange, audit *domain.AuditRecord) ([]string, error)
}

func NewScenarioService(loader WorkspaceLoader) ScenarioService {
	return ScenarioService{loader: loader}
}

func (s ScenarioService) List(ctx context.Context, _ ScenarioListRequest) (ScenarioListResult, error) {
	ws, loadDiags := s.loader.Load(ctx)
	result := ScenarioListResult{
		Scenarios: []ScenarioSummary{},
		Warnings:  []Diagnostic{},
		Errors:    []Diagnostic{},
	}
	appendLoadDiagnostics(&result.Warnings, &result.Errors, loadDiags)
	if len(result.Errors) > 0 {
		return result, ErrValidationFailed
	}

	for _, scenario := range ws.Scenarios {
		result.Scenarios = append(result.Scenarios, scenarioSummary(scenario))
	}
	sort.Slice(result.Scenarios, func(i, j int) bool {
		return result.Scenarios[i].ID < result.Scenarios[j].ID
	})
	return result, nil
}

func (s ScenarioService) Show(ctx context.Context, req ScenarioShowRequest) (ScenarioShowResult, error) {
	ws, loadDiags := s.loader.Load(ctx)
	result := ScenarioShowResult{
		Warnings: []Diagnostic{},
		Errors:   []Diagnostic{},
	}
	appendLoadDiagnostics(&result.Warnings, &result.Errors, loadDiags)
	if len(result.Errors) > 0 {
		return result, ErrValidationFailed
	}
	scenario, ok := findScenario(ws.Scenarios, req.ID)
	if !ok {
		result.Errors = append(result.Errors, Diagnostic{
			Code:     "scenario_not_found",
			Message:  fmt.Sprintf("scenario %s not found", req.ID),
			Severity: "error",
			Target:   Target{Kind: "scenario", ID: req.ID},
		})
		return result, ErrValidationFailed
	}
	if result.Errors = scenarioDisplayAmountErrors(scenario); len(result.Errors) > 0 {
		return result, ErrValidationFailed
	}
	result.Scenario = scenario
	result.DisplayChanges = scenarioDisplayChanges(ws, scenario)
	return result, nil
}

func scenarioDisplayChanges(ws domain.Workspace, scenario domain.Scenario) []ScenarioDisplayChange {
	changes := make([]ScenarioDisplayChange, 0, len(scenario.Changes))
	for _, change := range scenario.Changes {
		display := ScenarioDisplayChange{Target: change.Path, Field: change.Op, From: "-", To: scenarioDisplayValue(change.Value)}
		for _, demand := range ws.ResourceDemands {
			prefix := "resource_demands." + demand.ID + "."
			if !strings.HasPrefix(change.Path, prefix) {
				continue
			}
			display.Target, display.Field = demand.ID, strings.TrimPrefix(change.Path, prefix)
			switch display.Field {
			case "planned_amount":
				display.From = scenarioDisplayValue(demand.PlannedAmount)
			case "remaining_amount":
				display.From = scenarioDisplayValue(demand.Remaining())
			case "resource_ref":
				display.From = scenarioDisplayValue(demand.ResourceRef)
			}
		}
		for _, capacity := range ws.Capacities {
			prefix := "capacities." + capacity.ID + "."
			if strings.HasPrefix(change.Path, prefix) {
				display.Target, display.Field = capacity.ID, strings.TrimPrefix(change.Path, prefix)
				if display.Field == "amount" {
					display.From = scenarioDisplayValue(capacity.Amount)
				}
			}
		}
		for _, task := range ws.Tasks {
			prefix := "tasks." + task.ID + "."
			if !strings.HasPrefix(change.Path, prefix) {
				continue
			}
			display.Target, display.Field = task.ID, strings.TrimPrefix(change.Path, prefix)
			switch display.Field {
			case "planned_start":
				display.From = scenarioDisplayValue(task.PlannedStart)
			case "planned_finish":
				display.From = scenarioDisplayValue(task.PlannedFinish)
			}
		}
		for _, dependency := range ws.Dependencies {
			prefix := "dependencies." + dependency.ID + "."
			if strings.HasPrefix(change.Path, prefix) {
				display.Target, display.Field = dependency.ID, strings.TrimPrefix(change.Path, prefix)
				if display.Field == "status" {
					display.From = scenarioDisplayValue(dependency.Status)
				}
			}
		}
		if change.Path == "availability.exceptions" {
			display.Target, display.Field = scenarioAvailabilityTarget(change.Value), change.Path
		}
		changes = append(changes, display)
	}
	return changes
}

func scenarioAvailabilityTarget(value any) string {
	if fields, ok := value.(map[string]any); ok {
		if ref, ok := fields["resource_ref"].(map[string]any); ok {
			if id, ok := ref["id"].(string); ok {
				return id
			}
		}
	}
	return "current plan"
}

func scenarioDisplayValue(value any) string {
	if value == nil || value == "" {
		return "-"
	}
	if ref, ok := value.(domain.Ref); ok {
		return ref.ID
	}
	switch value := value.(type) {
	case string:
		return value
	case float64:
		return strconv.FormatFloat(value, 'g', -1, 64)
	case int:
		return strconv.Itoa(value)
	}
	data, err := json.Marshal(value)
	if err == nil {
		return string(data)
	}
	return fmt.Sprint(value)
}

func scenarioTaskChanges(ws domain.Workspace, scenario domain.Scenario) []ScenarioTaskChange {
	changes := []ScenarioTaskChange{}
	for _, change := range scenario.Changes {
		task, field, ok := scenarioChangedTask(ws.Tasks, change.Path)
		if !ok {
			continue
		}
		changes = append(changes, ScenarioTaskChange{
			TaskID:        task.ID,
			TaskTitle:     task.Title,
			Field:         field,
			CurrentValue:  scenarioDisplayValue(taskFieldValue(task, field)),
			ScenarioValue: scenarioDisplayValue(change.Value),
		})
	}
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].TaskID == changes[j].TaskID {
			return changes[i].Field < changes[j].Field
		}
		return changes[i].TaskID < changes[j].TaskID
	})
	return changes
}

func scenarioChangedTask(tasks []domain.Task, path string) (domain.Task, string, bool) {
	var matched domain.Task
	matchedPrefix := ""
	for _, task := range tasks {
		prefix := "tasks." + task.ID + "."
		if strings.HasPrefix(path, prefix) && len(prefix) > len(matchedPrefix) {
			matched = task
			matchedPrefix = prefix
		}
	}
	if matchedPrefix == "" || len(path) == len(matchedPrefix) {
		return domain.Task{}, "", false
	}
	return matched, strings.TrimPrefix(path, matchedPrefix), true
}

func taskFieldValue(task domain.Task, field string) any {
	data, err := json.Marshal(task)
	if err != nil {
		return nil
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil
	}
	var value any = fields
	for _, part := range strings.Split(field, ".") {
		mapping, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = mapping[part]
	}
	return value
}

func linkedScenarioProposals(proposals []domain.Proposal, scenarioID string) []domain.Proposal {
	linked := []domain.Proposal{}
	for _, proposal := range proposals {
		if proposal.TargetRef.Kind == "scenario" && proposal.TargetRef.ID == scenarioID {
			linked = append(linked, proposal)
		}
	}
	sort.Slice(linked, func(i, j int) bool { return linked[i].ID < linked[j].ID })
	return linked
}

func (s ScenarioService) Diff(ctx context.Context, req ScenarioDiffRequest) (ScenarioDiffResult, error) {
	if req.Against == "" {
		req.Against = "current"
	}
	if diagnostic := ValidateScenarioDiffBase(req.Against); diagnostic != nil {
		return ScenarioDiffResult{Errors: []Diagnostic{*diagnostic}}, ErrValidationFailed
	}
	ws, loadDiags := loadPlanningWorkspace(ctx, s.loader)
	result := ScenarioDiffResult{
		ScenarioID:        req.ID,
		Against:           req.Against,
		Week:              req.Week,
		Changes:           []domain.ScenarioChange{},
		TaskChanges:       []ScenarioTaskChange{},
		AffectedResources: []string{},
		WorkloadBefore:    []ResourceWorkload{},
		WorkloadAfter:     []ResourceWorkload{},
		Warnings:          []Diagnostic{},
		Errors:            []Diagnostic{},
	}
	appendLoadDiagnostics(&result.Warnings, &result.Errors, loadDiags)
	if len(result.Errors) > 0 {
		return result, ErrValidationFailed
	}

	scenario, ok := findScenario(ws.Scenarios, req.ID)
	if !ok {
		result.Errors = append(result.Errors, Diagnostic{
			Code:     "scenario_not_found",
			Message:  fmt.Sprintf("scenario %s not found", req.ID),
			Severity: "error",
			Target:   Target{Kind: "scenario", ID: req.ID},
		})
		return result, ErrValidationFailed
	}

	if result.Errors = scenarioDisplayAmountErrors(scenario); len(result.Errors) > 0 {
		return result, ErrValidationFailed
	}
	workload, err := calculateWorkspaceWorkload(s.loader.ProjectPath(), ws, nil, WorkloadRequest{Week: req.Week})
	result.ScenarioName = scenario.Name
	result.Changes = scenario.Changes
	result.TaskChanges = scenarioTaskChanges(ws, scenario)
	result.WorkloadBefore = workload.Resources
	result.Warnings = append(result.Warnings, workload.Warnings...)
	result.Errors = append(result.Errors, workload.Errors...)
	if err != nil {
		return result, err
	}

	after, err := calculateWorkspaceWorkload(s.loader.ProjectPath(), ws, nil, WorkloadRequest{Week: req.Week, ScenarioID: scenario.ID})
	result.WorkloadAfter = after.Resources
	result.Warnings = appendDistinctDiagnostics(result.Warnings, after.Warnings...)
	result.Errors = append(result.Errors, after.Errors...)
	if err != nil {
		return result, err
	}

	affected := scenarioAffectedResources(ws, scenario)
	for resourceID := range affected {
		result.AffectedResources = append(result.AffectedResources, resourceID)
	}
	sort.Strings(result.AffectedResources)
	return result, nil
}

func validateScenarioDecision(ws domain.Workspace, req ScenarioApplyRequest, operation string) (domain.Scenario, bool, []Diagnostic) {
	var diagnostics []Diagnostic
	scenario, ok := findScenario(ws.Scenarios, req.ID)
	if strings.TrimSpace(req.ID) == "" {
		diagnostics = append(diagnostics, Diagnostic{
			Code:     "scenario_id_required",
			Message:  "scenario " + operation + " requires scenario id",
			Severity: "error",
			Target:   Target{Kind: "scenario"},
		})
	} else if !ok {
		diagnostics = append(diagnostics, Diagnostic{
			Code:     "scenario_not_found",
			Message:  fmt.Sprintf("scenario %s not found", req.ID),
			Severity: "error",
			Target:   Target{Kind: "scenario", ID: req.ID},
		})
	}
	if !req.DryRun && strings.TrimSpace(req.ActorID) == "" {
		diagnostics = append(diagnostics, Diagnostic{
			Code:     "actor_required",
			Message:  "scenario " + operation + " requires --actor unless --dry-run is used",
			Severity: "error",
			Target:   Target{Kind: "actor"},
		})
	}
	if req.ActorID != "" {
		if diagnostic := validateApprovingActor(ws, req.ActorID); diagnostic != nil {
			diagnostics = append(diagnostics, *diagnostic)
		}
	}
	if req.EvidenceID != "" && !hasEvidence(ws.Evidence, req.EvidenceID) {
		diagnostics = append(diagnostics, Diagnostic{
			Code:     "evidence_not_found",
			Message:  fmt.Sprintf("evidence %s not found", req.EvidenceID),
			Severity: "error",
			Target:   Target{Kind: "evidence", ID: req.EvidenceID},
		})
	}
	if ok {
		scratch := domain.Workspace{
			Tasks:           append([]domain.Task(nil), ws.Tasks...),
			ResourceDemands: append([]domain.ResourceDemand(nil), ws.ResourceDemands...),
		}
		diagnostics = append(diagnostics, projectScenarioChanges(&scratch, scenario, true)...)
	}
	return scenario, ok, diagnostics
}

// Show and diff echo raw changes, including overwritten and unsupported ones.
func scenarioDisplayAmountErrors(scenario domain.Scenario) []Diagnostic {
	diagnostics := []Diagnostic{}
	var scratch domain.Workspace
	for _, change := range scenario.Changes {
		kind, _, field := scenarioChangeTarget(change.Path)
		if kind != "resource_demands" || (field != "remaining_amount" && field != "planned_amount") {
			continue
		}
		if value, ok := scenarioNumericAmount(change.Value); !ok || finiteAmount(value) {
			continue
		}
		if diag, ok := applyScenarioDemandAmount(&scratch, scenario, change, field); !ok {
			diagnostics = append(diagnostics, diag)
		}
	}
	return diagnostics
}

type scenarioAcceptanceWriter interface {
	AcceptScenario(scenarioID, previousStatus string, audit *domain.AuditRecord) ([]string, error)
}

func (s ScenarioService) Accept(ctx context.Context, req ScenarioAcceptRequest) (ScenarioAcceptResult, error) {
	ws, loadDiags := s.loader.Load(ctx)
	result := ScenarioAcceptResult{
		DryRun: req.DryRun, ScenarioID: req.ID,
		PlannedWrites: []PlannedWrite{}, Warnings: []Diagnostic{}, Errors: []Diagnostic{},
	}
	appendLoadDiagnostics(&result.Warnings, &result.Errors, loadDiags)
	scenario, found, diagnostics := validateScenarioDecision(ws, ScenarioApplyRequest(req), "accept")
	result.Errors = append(result.Errors, diagnostics...)
	if found {
		result.PreviousStatus = scenario.Status
		if !domain.ScenarioStatusCanBeAccepted(scenario.Status) {
			result.Errors = append(result.Errors, Diagnostic{
				Code:     "scenario_invalid_accept_status",
				Message:  fmt.Sprintf("scenario %s cannot be accepted from status %q; expected draft, calculated or proposed", scenario.ID, scenario.Status),
				Severity: "error", Target: Target{Kind: "scenario", ID: scenario.ID},
			})
		}
	}
	if len(result.Errors) > 0 {
		return result, ErrValidationFailed
	}

	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	audit := domain.AuditRecord{
		ID:         "audit." + compactTimestamp(now.Format(time.RFC3339)) + ".scenario-accept." + slugID(scenario.ID),
		OccurredAt: now.Format(time.RFC3339),
		ActorRef:   domain.Ref{Kind: "actor", ID: req.ActorID},
		Operation:  "scenario_accept",
		TargetRef:  domain.Ref{Kind: "scenario", ID: scenario.ID},
		Result:     "success",
		Reason:     req.Reason,
		Before:     map[string]string{"status": scenario.Status},
		After:      map[string]string{"status": "accepted"},
		NewStatus:  "accepted",
	}
	if req.DryRun {
		audit.Result = "dry_run"
	}
	if req.EvidenceID != "" {
		audit.EvidenceRefs = []domain.Ref{{Kind: "evidence", ID: req.EvidenceID}}
	}
	result.NewStatus = "accepted"
	result.AuditRecordPreview = &audit
	result.PlannedWrites = scenarioStatusPlannedWrites(scenario, result.NewStatus, audit)
	if req.DryRun {
		return result, nil
	}

	session := beginWrite(s.loader)
	writer, ok := session.target.(scenarioAcceptanceWriter)
	if !ok {
		result.Errors = append(result.Errors, Diagnostic{
			Code: "storage_write_not_supported", Message: "configured project store does not support scenario acceptance",
			Severity: "error", Target: Target{Kind: "project", ID: s.loader.ProjectPath()},
		})
		return result, ErrValidationFailed
	}
	written, err := writer.AcceptScenario(scenario.ID, scenario.Status, &audit)
	if err != nil {
		result.Errors = append(result.Errors, Diagnostic{
			Code: "scenario_accept_write_failed", Message: err.Error(), Severity: "error",
			Target: Target{Kind: "scenario", ID: scenario.ID},
		})
		return result, err
	}
	validation, written, err := session.finish(ctx, written)
	result.Validation = &validation
	result.WrittenFiles = written
	if err != nil {
		result.Errors = append(result.Errors, validation.Errors...)
		return result, err
	}
	result.Accepted = true
	return result, nil
}

func (s ScenarioService) Apply(ctx context.Context, req ScenarioApplyRequest) (ScenarioApplyResult, error) {
	ws, loadDiags := s.loader.Load(ctx)
	result := ScenarioApplyResult{
		DryRun:          req.DryRun,
		ScenarioID:      req.ID,
		Changes:         []ScenarioApplyChange{},
		PlannedWrites:   []PlannedWrite{},
		WrittenFiles:    []string{},
		LinkedProposals: []ScenarioLinkedProposal{},
		Warnings:        []Diagnostic{},
		Errors:          []Diagnostic{},
	}
	appendLoadDiagnostics(&result.Warnings, &result.Errors, loadDiags)
	scenario, ok, diagnostics := validateScenarioDecision(ws, req, "apply")
	result.Errors = append(result.Errors, diagnostics...)
	if ok {
		result.PreviousStatus = scenario.Status
		if scenario.Status != "accepted" && scenario.Status != "applied" {
			message := fmt.Sprintf("scenario %s has status %q; scenario apply requires accepted status", scenario.ID, scenario.Status)
			if domain.ScenarioStatusCanBeAccepted(scenario.Status) {
				message += fmt.Sprintf(". Review with scenario diff %s, then approve with scenario accept %s --actor <actor-id> --apply", scenario.ID, scenario.ID)
			}
			result.Errors = append(result.Errors, Diagnostic{
				Code: "scenario_not_accepted", Message: message, Severity: "error",
				Target: Target{Kind: "scenario", ID: scenario.ID},
			})
		}
	}
	if ok && scenario.Status == "applied" {
		result.Errors = append(result.Errors, Diagnostic{
			Code:     "scenario_already_applied",
			Message:  fmt.Sprintf("scenario %s is already applied", scenario.ID),
			Severity: "error",
			Target:   Target{Kind: "scenario", ID: scenario.ID},
		})
	}
	if ok {
		for _, proposal := range linkedScenarioProposals(ws.Proposals, scenario.ID) {
			if proposal.Status == "rejected" {
				result.Errors = append(result.Errors, Diagnostic{
					Code:     "scenario_linked_proposal_rejected",
					Message:  fmt.Sprintf("scenario %s cannot be applied because linked proposal %s was rejected", scenario.ID, proposal.ID),
					Severity: "error",
					Target:   Target{Kind: "proposal", ID: proposal.ID},
				})
			}
		}
	}
	if len(result.Errors) > 0 {
		return result, ErrValidationFailed
	}

	result.NewStatus = "applied"
	result.ScenarioName = scenario.Name
	result.Changes = buildScenarioApplyChanges(ws, scenario, &result.Errors)
	result.Errors = append(result.Errors, scenarioTaskDateRangeDiagnostics(ws, result.Changes)...)
	if scenarioApplyTouches(result.Changes, "dependency") && req.EvidenceID == "" {
		result.Errors = append(result.Errors, Diagnostic{
			Code:     "evidence_required",
			Message:  fmt.Sprintf("scenario %s cancels a dependency; name the evidence of that decision with --evidence", scenario.ID),
			Severity: "error",
			Target:   Target{Kind: "scenario", ID: scenario.ID},
		})
	}
	if len(result.Errors) > 0 {
		return result, ErrValidationFailed
	}
	if len(result.Changes) == 0 {
		result.Warnings = append(result.Warnings, Diagnostic{
			Code:     "scenario_apply_no_changes",
			Message:  fmt.Sprintf("scenario %s has no applyable changes", scenario.ID),
			Severity: "warning",
			Target:   Target{Kind: "scenario", ID: scenario.ID},
		})
	}
	audit := scenarioApplyAuditRecord(req, scenario, len(result.Changes))
	result.AuditRecordPreview = audit
	result.PlannedWrites = scenarioApplyPlannedWrites(scenario, result.Changes, audit)
	for _, proposal := range linkedScenarioProposals(ws.Proposals, scenario.ID) {
		linked := ScenarioLinkedProposal{ID: proposal.ID, PreviousStatus: proposal.Status, NewStatus: proposal.Status}
		if proposal.Status == "open" {
			linked.NewStatus = "accepted"
			decisionAudit := proposalDecisionAuditRecord(ProposalDecisionRequest{
				ID: proposal.ID, ActorID: req.ActorID, Reason: audit.Reason, DryRun: req.DryRun, Now: req.Now,
			}, proposal, "accepted")
			decisionAudit.Reason = fmt.Sprintf("%s Linked scenario apply: %s.", audit.Reason, audit.ID)
			linked.DecisionAuditRecordPreview = &decisionAudit
			decided := proposal
			decided.Status = "accepted"
			result.PlannedWrites = append(result.PlannedWrites, proposalDecisionPlannedWrites(proposal, decided, decisionAudit, nil, nil, nil)...)
		}
		result.LinkedProposals = append(result.LinkedProposals, linked)
	}
	if req.DryRun {
		return result, nil
	}

	session := beginWrite(s.loader)
	writer, ok := session.target.(ScenarioWriter)
	if !ok {
		result.Errors = append(result.Errors, Diagnostic{
			Code:     "storage_write_not_supported",
			Message:  "configured project store does not support scenario writes",
			Severity: "error",
			Target:   Target{Kind: "project", ID: s.loader.ProjectPath()},
		})
		return result, ErrValidationFailed
	}
	writtenFiles, err := writer.ApplyScenarioChanges(scenario.ID, result.Changes, &audit)
	result.AuditRecordPreview = audit
	if err != nil {
		result.Errors = append(result.Errors, Diagnostic{
			Code:     "scenario_apply_write_failed",
			Message:  err.Error(),
			Severity: "error",
			Target:   Target{Kind: "scenario", ID: scenario.ID},
		})
		return result, err
	}
	for _, linked := range result.LinkedProposals {
		if linked.PreviousStatus != "open" || linked.DecisionAuditRecordPreview == nil {
			continue
		}
		proposalFiles, proposalErr := writeProposalDecision(session.target, linked.ID, "accepted", nil, nil, nil, linked.DecisionAuditRecordPreview)
		if proposalErr != nil {
			result.Errors = append(result.Errors, Diagnostic{
				Code: "scenario_linked_proposal_accept_failed", Message: proposalErr.Error(), Severity: "error",
				Target: Target{Kind: "proposal", ID: linked.ID},
			})
			return result, proposalErr
		}
		writtenFiles = append(writtenFiles, proposalFiles...)
	}
	result.WrittenFiles = writtenFiles
	validation, written, err := session.finish(ctx, result.WrittenFiles)
	result.Validation = &validation
	result.WrittenFiles = written
	if err != nil {
		result.Errors = append(result.Errors, validation.Errors...)
		return result, err
	}
	result.Applied = true
	return result, nil
}

func scenarioSummary(scenario domain.Scenario) ScenarioSummary {
	return ScenarioSummary{
		ID:        scenario.ID,
		Name:      scenario.Name,
		Status:    scenario.Status,
		BaseKind:  scenario.BaseRef.Kind,
		BaseID:    scenario.BaseRef.ID,
		CreatedAt: scenario.CreatedAt,
		CreatedBy: scenario.CreatedBy.ID,
		Changes:   len(scenario.Changes),
	}
}

func buildScenarioApplyChanges(ws domain.Workspace, scenario domain.Scenario, errorsOut *[]Diagnostic) []ScenarioApplyChange {
	var changes []ScenarioApplyChange
	for _, change := range scenario.Changes {
		applyChange, ok := scenarioApplyDemandAmountChange(ws, scenario, change)
		if ok {
			changes = append(changes, applyChange)
			continue
		}
		applyChange, ok = scenarioApplyTaskDateChange(ws, scenario, change)
		if ok {
			changes = append(changes, applyChange)
			continue
		}
		applyChange, ok = scenarioApplyDependencyCancel(ws, change)
		if ok {
			changes = append(changes, applyChange)
			continue
		}
		*errorsOut = append(*errorsOut, unsupportedScenarioApplyChange(scenario, change))
	}
	return changes
}

func scenarioApplyTaskDateChange(ws domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (ScenarioApplyChange, bool) {
	if !isSetOperation(change.Op) || !strings.HasPrefix(change.Path, "tasks.") {
		return ScenarioApplyChange{}, false
	}
	field := ""
	switch {
	case strings.HasSuffix(change.Path, ".planned_start"):
		field = "planned_start"
	case strings.HasSuffix(change.Path, ".planned_finish"):
		field = "planned_finish"
	default:
		return ScenarioApplyChange{}, false
	}
	taskID := strings.TrimSuffix(strings.TrimPrefix(change.Path, "tasks."), "."+field)
	if taskID == "" {
		return ScenarioApplyChange{}, false
	}
	value, ok := change.Value.(string)
	if !ok || !validDate(value) {
		return ScenarioApplyChange{}, false
	}
	for _, task := range ws.Tasks {
		if task.ID != taskID {
			continue
		}
		previous := task.PlannedStart
		if field == "planned_finish" {
			previous = task.PlannedFinish
		}
		return ScenarioApplyChange{
			Op:            change.Op,
			Path:          change.Path,
			TargetKind:    "task",
			TargetID:      taskID,
			Field:         field,
			PreviousValue: previous,
			NewValue:      value,
			Description:   fmt.Sprintf("Set %s %s from %q to %q.", taskID, field, previous, value),
		}, true
	}
	return ScenarioApplyChange{}, false
}

func scenarioTaskDateRangeDiagnostics(ws domain.Workspace, changes []ScenarioApplyChange) []Diagnostic {
	changed := map[string]bool{}
	cloned := cloneWorkspace(ws)
	for _, change := range changes {
		if change.TargetKind != "task" {
			continue
		}
		for i := range cloned.Tasks {
			if cloned.Tasks[i].ID != change.TargetID {
				continue
			}
			value, _ := change.NewValue.(string)
			switch change.Field {
			case "planned_start":
				cloned.Tasks[i].PlannedStart = value
			case "planned_finish":
				cloned.Tasks[i].PlannedFinish = value
			}
			changed[change.TargetID] = true
		}
	}
	return projectedTaskDateDiagnostics(cloned.Tasks, changed)
}

func projectedTaskDateDiagnostics(tasks []domain.Task, changed map[string]bool) []Diagnostic {
	var diagnostics []Diagnostic
	for _, task := range tasks {
		if !changed[task.ID] {
			continue
		}
		before := len(diagnostics)
		validateTaskDates(&diagnostics, task.PlannedStart, task.PlannedFinish)
		for i := before; i < len(diagnostics); i++ {
			diagnostics[i].Target = Target{Kind: "task", ID: task.ID}
		}
	}
	return diagnostics
}

// scenarioApplyDependencyCancel accepts dependencies.<id>.status set to
// cancelled: the operator let the successor go ahead (GAP-032). Other
// dependency changes stay with proposals.
func scenarioApplyDependencyCancel(ws domain.Workspace, change domain.ScenarioChange) (ScenarioApplyChange, bool) {
	if !isSetOperation(change.Op) || !strings.HasPrefix(change.Path, "dependencies.") || !strings.HasSuffix(change.Path, ".status") {
		return ScenarioApplyChange{}, false
	}
	dependencyID := strings.TrimSuffix(strings.TrimPrefix(change.Path, "dependencies."), ".status")
	value, ok := change.Value.(string)
	if dependencyID == "" || !ok || value != "cancelled" {
		return ScenarioApplyChange{}, false
	}
	for _, dependency := range ws.Dependencies {
		if dependency.ID != dependencyID || dependency.Status == "cancelled" {
			continue
		}
		return ScenarioApplyChange{
			Op:            change.Op,
			Path:          change.Path,
			TargetKind:    "dependency",
			TargetID:      dependencyID,
			Field:         "status",
			PreviousValue: dependency.Status,
			NewValue:      value,
			Description:   fmt.Sprintf("Cancel dependency %s, now %s.", dependencyID, dependency.Status),
		}, true
	}
	return ScenarioApplyChange{}, false
}

func scenarioApplyDemandAmountChange(ws domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (ScenarioApplyChange, bool) {
	if !isSetOperation(change.Op) || !strings.HasPrefix(change.Path, "resource_demands.") {
		return ScenarioApplyChange{}, false
	}
	field := ""
	switch {
	case strings.HasSuffix(change.Path, ".remaining_amount"):
		field = "remaining_amount"
	case strings.HasSuffix(change.Path, ".planned_amount"):
		field = "planned_amount"
	default:
		return ScenarioApplyChange{}, false
	}
	demandID := strings.TrimSuffix(strings.TrimPrefix(change.Path, "resource_demands."), "."+field)
	if demandID == "" {
		return ScenarioApplyChange{}, false
	}
	amount, ok := scenarioNumericAmount(change.Value)
	if !ok || !validAmount(amount) {
		return ScenarioApplyChange{}, false
	}
	for _, demand := range ws.ResourceDemands {
		if demand.ID != demandID {
			continue
		}
		previous := demand.Remaining()
		if field == "planned_amount" {
			previous = demand.PlannedAmount
		}
		return ScenarioApplyChange{
			Op:            change.Op,
			Path:          change.Path,
			TargetKind:    "resource_demand",
			TargetID:      demandID,
			Field:         field,
			PreviousValue: previous,
			NewValue:      amount,
			Description:   fmt.Sprintf("Set %s %s from %g to %g.", demandID, field, previous, amount),
		}, true
	}
	return ScenarioApplyChange{}, false
}

func scenarioApplyAuditRecord(req ScenarioApplyRequest, scenario domain.Scenario, changeCount int) domain.AuditRecord {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	reason := req.Reason
	if reason == "" {
		reason = fmt.Sprintf("Applied scenario %s with %d supported changes.", scenario.ID, changeCount)
	}
	result := "success"
	if req.DryRun {
		result = "dry_run"
	}
	record := domain.AuditRecord{
		ID:         "audit." + compactTimestamp(now.Format(time.RFC3339)) + ".scenario-apply." + slugID(scenario.ID),
		OccurredAt: now.Format(time.RFC3339),
		ActorRef:   domain.Ref{Kind: "actor", ID: req.ActorID},
		Operation:  "scenario_apply",
		TargetRef:  domain.Ref{Kind: "scenario", ID: scenario.ID},
		Result:     result,
		Reason:     reason,
	}
	if req.EvidenceID != "" {
		record.EvidenceRefs = []domain.Ref{{Kind: "evidence", ID: req.EvidenceID}}
	}
	return record
}

func scenarioApplyPlannedWrites(scenario domain.Scenario, changes []ScenarioApplyChange, audit domain.AuditRecord) []PlannedWrite {
	writes := []PlannedWrite{}
	if scenarioApplyTouches(changes, "resource_demand") {
		writes = append(writes, PlannedWrite{
			Path:   "canonical/resource_demands.yaml",
			Action: "update",
			Format: "yaml",
		})
	}
	if scenarioApplyTouches(changes, "task") {
		writes = append(writes, PlannedWrite{
			Path:   "canonical/tasks.yaml",
			Action: "update",
			Format: "yaml",
		})
	}
	if scenarioApplyTouches(changes, "dependency") {
		writes = append(writes, PlannedWrite{
			Path:   "canonical/dependencies.yaml",
			Action: "update",
			Format: "yaml",
		})
	}
	return append(writes, scenarioStatusPlannedWrites(scenario, "applied", audit)...)
}

func scenarioStatusPlannedWrites(scenario domain.Scenario, status string, audit domain.AuditRecord) []PlannedWrite {
	scenario.Status = status
	content, _ := yaml.Marshal(struct {
		Scenario domain.Scenario `yaml:"scenario"`
	}{Scenario: scenario})
	return []PlannedWrite{
		{Path: "scenarios/" + scenario.ID + ".yaml", Action: "update", Format: "yaml", Content: string(content)},
		{Path: AuditShardPath(audit.OccurredAt), Action: "append_jsonl_record", Format: "jsonl"},
	}
}

func scenarioApplyTouches(changes []ScenarioApplyChange, targetKind string) bool {
	for _, change := range changes {
		if change.TargetKind == targetKind {
			return true
		}
	}
	return false
}

func findScenario(scenarios []domain.Scenario, id string) (domain.Scenario, bool) {
	for _, scenario := range scenarios {
		if scenario.ID == id {
			return scenario, true
		}
	}
	return domain.Scenario{}, false
}

func scenarioAffectedResources(ws domain.Workspace, scenario domain.Scenario) map[string]bool {
	affected := map[string]bool{}
	demandsByTask := map[string][]domain.ResourceDemand{}
	for _, demand := range ws.ResourceDemands {
		demandsByTask[demand.TaskRef.ID] = append(demandsByTask[demand.TaskRef.ID], demand)
	}
	for _, change := range scenario.Changes {
		if resourceID, _, ok := scenarioAvailabilityException(change.Value); ok {
			affected[resourceID] = true
		}
		if ref, ok := scenarioResourceRef(change.Value); ok {
			affected[ref.ID] = true
		}
		if strings.HasPrefix(change.Path, "resource_demands.") {
			for _, demand := range ws.ResourceDemands {
				prefix := "resource_demands." + demand.ID + "."
				if strings.HasPrefix(change.Path, prefix) {
					if resourceID := demandTargetIDOrEmpty(demand); resourceID != "" {
						affected[resourceID] = true
					}
				}
			}
		}
		if strings.HasPrefix(change.Path, "capacities.") {
			for _, capacity := range ws.Capacities {
				if strings.HasPrefix(change.Path, "capacities."+capacity.ID+".") {
					affected[capacity.ResourceRef.ID] = true
				}
			}
		}
		if applyChange, ok := scenarioApplyTaskDateChange(ws, scenario, change); ok {
			for _, demand := range demandsByTask[applyChange.TargetID] {
				if resourceID := demandTargetIDOrEmpty(demand); resourceID != "" {
					affected[resourceID] = true
				}
			}
		}
	}
	return affected
}

func demandTargetIDOrEmpty(demand domain.ResourceDemand) string {
	if id, ok := demandTargetID(demand); ok {
		return id
	}
	return ""
}

func appendLoadDiagnostics(warnings, errors *[]Diagnostic, diags []Diagnostic) {
	for _, d := range diags {
		if d.Severity == "warning" {
			*warnings = append(*warnings, d)
			continue
		}
		*errors = append(*errors, d)
	}
}

func appendDistinctDiagnostics(existing []Diagnostic, additions ...Diagnostic) []Diagnostic {
	for _, addition := range additions {
		duplicate := false
		for _, current := range existing {
			if current.Code == addition.Code && current.Message == addition.Message && current.Severity == addition.Severity && current.Target == addition.Target {
				duplicate = true
				break
			}
		}
		if !duplicate {
			existing = append(existing, addition)
		}
	}
	return existing
}
