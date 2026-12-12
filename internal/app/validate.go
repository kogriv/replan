package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kogriv/replan/internal/domain"
)

var ErrValidationFailed = errors.New("validation failed")

type WorkspaceLoader interface {
	Load(ctx context.Context) (domain.Workspace, []Diagnostic)
	ProjectPath() string
}

// loadPlanningWorkspace lets persistent loaders refuse unsettled data while
// keeping the diagnostic load available to validate and audit.
func loadPlanningWorkspace(ctx context.Context, loader WorkspaceLoader) (domain.Workspace, []Diagnostic) {
	if planning, ok := loader.(interface {
		LoadPlanning(context.Context) (domain.Workspace, []Diagnostic)
	}); ok {
		return planning.LoadPlanning(ctx)
	}
	return loader.Load(ctx)
}

func planningLoadBlocked(diags []Diagnostic) bool {
	return hasDiagnosticCode(diags, "project_format_unsupported") ||
		hasDiagnosticCode(diags, "interrupted_commit_pending") ||
		hasDiagnosticCode(diags, "commit_journal_unavailable")
}

type ValidateService struct {
	loader WorkspaceLoader
}

type ValidateRequest struct {
	ProjectPath       string
	WarningsAsErrors  bool
	IncludeObjectScan bool
}

type ValidateResult struct {
	Valid        bool           `json:"valid"`
	ProjectPath  string         `json:"project_path"`
	CheckedFiles int            `json:"checked_files"`
	ObjectCounts map[string]int `json:"object_counts"`
	Warnings     []Diagnostic   `json:"warnings"`
	Errors       []Diagnostic   `json:"errors"`
}

func NewValidateService(loader WorkspaceLoader) ValidateService {
	return ValidateService{loader: loader}
}

func (s ValidateService) Validate(ctx context.Context, req ValidateRequest) (ValidateResult, error) {
	ws, loadDiags := s.loader.Load(ctx)
	result := ValidateResult{
		Valid:        true,
		ProjectPath:  s.loader.ProjectPath(),
		CheckedFiles: len(ws.CheckedFiles),
		ObjectCounts: map[string]int{
			"actors":           len(ws.Actors),
			"resources":        len(ws.Resources),
			"resource_pools":   len(ws.ResourcePools),
			"tasks":            len(ws.Tasks),
			"resource_demands": len(ws.ResourceDemands),
			"dependencies":     len(ws.Dependencies),
			"deadlines":        len(ws.Deadlines),
			"capacities":       len(ws.Capacities),
			"availability":     len(ws.Availabilities),
			"baselines":        len(ws.Baselines),
			"calibrations":     len(ws.Calibrations),
			"actuals":          len(ws.Actuals),
			"evidence":         len(ws.Evidence),
			"proposals":        len(ws.Proposals),
			"scenarios":        len(ws.Scenarios),
			"audit_records":    len(ws.AuditRecords),
		},
		Warnings: []Diagnostic{},
		Errors:   []Diagnostic{},
	}

	for _, d := range loadDiags {
		addDiagnostic(&result, d)
	}
	if hasDiagnosticCode(loadDiags, "project_format_unsupported") {
		result.Valid = false
		return result, ErrValidationFailed
	}

	validateWorkspace(&result, ws)

	if req.WarningsAsErrors && len(result.Warnings) > 0 {
		for _, warning := range result.Warnings {
			warning.Severity = "error"
			result.Errors = append(result.Errors, warning)
		}
		result.Warnings = []Diagnostic{}
	}

	result.Valid = len(result.Errors) == 0
	if !result.Valid {
		return result, ErrValidationFailed
	}
	return result, nil
}

func hasDiagnosticCode(diagnostics []Diagnostic, code string) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == code {
			return true
		}
	}
	return false
}

// workspaceValidator checks the records of a workspace one kind at a time.
// Kinds are checked in a fixed order and a reference resolves only to a
// record registered before it, so the order of the calls in
// validateWorkspace is part of the diagnostics.
type workspaceValidator struct {
	result *ValidateResult
	ids    map[string]string
}

func validateWorkspace(result *ValidateResult, ws domain.Workspace) {
	v := &workspaceValidator{result: result, ids: map[string]string{}}
	v.project(ws.Project)
	v.sourceRefURLs("project", ws.Project.ID, ws.Project.SourceRefs...)
	for _, resource := range ws.Resources {
		v.sourceRefURLs("resource", resource.ID, resource.SourceRefs...)
	}
	for _, task := range ws.Tasks {
		v.sourceRefURLs("task", task.ID, task.SourceRefs...)
	}
	for _, dependency := range ws.Dependencies {
		v.sourceRefURLs("dependency", dependency.ID, dependency.SourceRefs...)
	}
	for _, evidence := range ws.Evidence {
		v.sourceRefURLs("evidence", evidence.ID, evidence.SourceRef)
	}
	validatePlanInputs(result, ws)
	v.policy(ws.Policy)
	v.actors(ws.Actors)
	v.resources(ws.Resources)
	v.projectCalibration(ws.Project)
	v.resourcePools(ws.ResourcePools)
	v.tasks(ws.Tasks)
	v.resourceDemands(ws.ResourceDemands)
	v.dependencies(ws.Dependencies)
	v.deadlines(ws.Deadlines)
	v.taskDatesAndRefs(ws.Tasks)
	v.demandTaskLinks(ws.Tasks, ws.ResourceDemands)
	v.demandSupersessionRefs(ws.ResourceDemands)
	v.capacities(ws.Capacities)
	v.availabilities(ws.Availabilities)
	v.proposals(ws.Proposals)
	v.actuals(ws.Actuals)
	v.evidence(ws.Evidence)
	v.baselines(ws.Baselines)
	v.calibrations(ws.Calibrations, ws.Baselines)
	v.scenarios(ws.Scenarios)
	v.currentPlan(ws.CurrentPlan)
	v.auditRecords(ws.AuditRecords)
	v.overrunReviews(ws.ResourceDemands)
	for _, diagnostic := range statusDateZoneDiagnostics(ws) {
		addDiagnostic(result, diagnostic)
	}
	for _, diagnostic := range dependencyPlanningDiagnostics(ws) {
		addDiagnostic(result, diagnostic)
	}
	for _, diagnostic := range taskPlanningDiagnostics(ws) {
		addDiagnostic(result, diagnostic)
	}
}

func (v *workspaceValidator) policy(policy domain.Policy) {
	if policy.ID == "" {
		// Missing required files are diagnosed by the loader. Keeping an empty
		// policy usable here also preserves lightweight in-memory workspaces.
		return
	}
	switch mode := policy.EffectiveAIAgentMutationMode(); mode {
	case domain.AIAgentMutationProposalOnly, domain.AIAgentMutationDirect:
	default:
		v.errorf("invalid_ai_agent_mutation_mode", "policy", policy.ID, "policy ai_agents.default_mutation_mode must be %q or %q, got %q", domain.AIAgentMutationProposalOnly, domain.AIAgentMutationDirect, mode)
	}
}

func (v *workspaceValidator) errorf(code, kind, id, format string, args ...any) {
	addError(v.result, code, fmt.Sprintf(format, args...), kind, id)
}

func (v *workspaceValidator) warn(code, message, kind, id string) {
	addWarning(v.result, code, message, kind, id)
}

// register records an id of a kind; a missing or repeated id is an error.
func (v *workspaceValidator) register(kind, id string) {
	if id == "" {
		v.errorf("missing_id", kind, "", "%s id is required", kind)
		return
	}
	if invalidPlanID(id) {
		v.errorf("invalid_id", kind, id, "%s id %q must not contain control characters or line separators", kind, id)
	}
	key := kind + ":" + id
	if prev, ok := v.ids[key]; ok {
		v.errorf("duplicate_id", kind, id, "duplicate %s id %q already seen in %s", kind, id, prev)
		return
	}
	v.ids[key] = filepath.ToSlash(kind)
}

// resolves reports an unresolved_reference unless ref names a registered
// record.
func (v *workspaceValidator) resolves(ref domain.Ref, kind, id, what string) {
	if !exists(v.ids, ref) {
		v.errorf("unresolved_reference", kind, id, "%s %q does not exist", what, ref.ID)
	}
}

func (v *workspaceValidator) project(project domain.Project) {
	if project.ID == "" {
		v.errorf("missing_project_id", "project", ".replan/project.yaml", "project id is required")
	} else if invalidPlanID(project.ID) {
		v.errorf("invalid_id", "project", project.ID, "project id %q must not contain control characters or line separators", project.ID)
	}
	if project.Name == "" {
		v.errorf("missing_project_name", "project", ".replan/project.yaml", "project name is required")
	}
	if project.Timezone == "" {
		v.warn("missing_project_timezone", "project timezone is recommended", "project", project.ID)
	}
	if policy := project.EffectiveOpenProjectIDs(); policy != domain.OpenProjectIDsCanonical && policy != domain.OpenProjectIDsPrivateBindings {
		v.errorf("invalid_openproject_ids_policy", "project", project.ID, "project openproject_ids must be %q or %q, got %q", domain.OpenProjectIDsCanonical, domain.OpenProjectIDsPrivateBindings, project.OpenProjectIDs)
	}
	validateSourceProfiles(v.result, project.SourceProfiles)
}

func (v *workspaceValidator) projectCalibration(project domain.Project) {
	if project.Calibration == nil {
		return
	}
	seen := map[string]bool{}
	for _, resourceID := range project.Calibration.RequireMeasurement {
		if seen[resourceID] {
			v.errorf("duplicate_calibration_measurement_resource", "project", project.ID, "project calibration.require_measurement repeats resource %q", resourceID)
			continue
		}
		seen[resourceID] = true
		if !exists(v.ids, domain.Ref{Kind: "resource", ID: resourceID}) {
			v.errorf("unresolved_reference", "project", project.ID, "project calibration.require_measurement resource %q does not exist", resourceID)
		}
	}
}

func (v *workspaceValidator) actors(actors []domain.Actor) {
	for _, actor := range actors {
		v.register("actor", actor.ID)
		if actor.Kind == "" {
			v.errorf("missing_actor_kind", "actor", actor.ID, "actor kind is required")
		}
		if actor.TrustLevel == "" {
			v.warn("missing_actor_trust_level", "actor trust level is recommended", "actor", actor.ID)
		}
	}
}

func (v *workspaceValidator) resources(resources []domain.Resource) {
	for _, resource := range resources {
		v.register("resource", resource.ID)
		if resource.Class == "" {
			v.errorf("missing_resource_class", "resource", resource.ID, "resource class is required")
		}
		if resource.Name == "" {
			v.errorf("missing_resource_name", "resource", resource.ID, "resource name is required")
		}
		if resource.ActorRef.ID != "" {
			v.resolves(resource.ActorRef, "resource", resource.ID, "resource actor_ref")
		}
	}
}

func (v *workspaceValidator) resourcePools(pools []domain.ResourcePool) {
	for _, pool := range pools {
		v.register("resource_pool", pool.ID)
		if pool.ResourceClass == "" {
			v.errorf("missing_resource_pool_class", "resource_pool", pool.ID, "resource pool resource_class is required")
		}
		for _, member := range pool.Members {
			v.resolves(member, "resource_pool", pool.ID, "resource pool member")
		}
	}
}

func (v *workspaceValidator) tasks(tasks []domain.Task) {
	for _, task := range tasks {
		v.register("task", task.ID)
		if task.Title == "" {
			v.errorf("missing_task_title", "task", task.ID, "task title is required")
		}
		if !domain.ValidTrackingStatus(task.TrackingStatus) {
			v.errorf("invalid_tracking_status", "task", task.ID, "invalid tracking_status %q", task.TrackingStatus)
		}
		if len(task.ResourceDemands) == 0 {
			v.warn("task_without_resource_demands", "task has no resource demands", "task", task.ID)
		}
		if task.Priority != 0 && (task.Priority < 1 || task.Priority > 1000) {
			v.errorf("invalid_task_priority", "task", task.ID, "task priority %d must be between 1 and 1000", task.Priority)
		}
		if task.LeadTime != nil {
			working, calendar := task.LeadTime.WorkingDays, task.LeadTime.CalendarDays
			if (working == 0) == (calendar == 0) || working < 0 || calendar < 0 || math.IsNaN(working) || math.IsNaN(calendar) || math.IsInf(working, 0) || math.IsInf(calendar, 0) {
				v.errorf("invalid_task_lead_time", "task", task.ID, "task lead_time must contain exactly one positive finite working_days or calendar_days value")
			}
		}
	}
}

func (v *workspaceValidator) resourceDemands(demands []domain.ResourceDemand) {
	for _, demand := range demands {
		v.resourceDemand(demand)
	}
}

func (v *workspaceValidator) demandState(demand domain.ResourceDemand) {
	const kind = "resource_demand"
	if demand.Status != "" && !domain.ValidResourceDemandStatus(demand.Status) {
		v.errorf("invalid_resource_demand_status", kind, demand.ID, "invalid resource demand status %q", demand.Status)
	}
	checkDemandRemaining(&v.result.Errors, demand)
	if demand.Unit == "" {
		v.errorf("missing_unit", kind, demand.ID, "resource demand unit is required")
	}
	if !demand.IsLevelled() && !isHourUnit(demand.Unit) {
		v.errorf("invalid_unlevelled_demand_unit", kind, demand.ID, "resource demand with levelled false must use an hour unit, got %q", demand.Unit)
	}
	if demand.ResourceClass == "" {
		v.errorf("missing_resource_class", kind, demand.ID, "resource demand resource_class is required")
	}
}

func (v *workspaceValidator) resourceDemand(demand domain.ResourceDemand) {
	const kind = "resource_demand"
	v.register(kind, demand.ID)
	v.resolves(demand.TaskRef, kind, demand.ID, "demand task_ref")
	v.demandState(demand)
	hasResource := demand.ResourceRef.ID != ""
	hasPool := demand.ResourcePoolRef.ID != ""
	if !hasResource && !hasPool {
		v.warn("unresolved_resource", "resource demand has no resource_ref or resource_pool_ref", kind, demand.ID)
	}
	if hasResource {
		v.resolves(demand.ResourceRef, kind, demand.ID, "demand resource_ref")
	}
	if hasPool {
		v.resolves(demand.ResourcePoolRef, kind, demand.ID, "demand resource_pool_ref")
	}
}

// dependencies checks each dependency and that no OpenProject relation or
// predecessor/successor/type triple is used twice. Multiple dependency types
// may be valid in RePlan for a task pair, but warn because trackers such as
// OpenProject can store only one relation for that pair.
func (v *workspaceValidator) dependencies(dependencies []domain.Dependency) {
	sourceRefs := map[string]string{}
	triples := map[string]string{}
	pairs := map[string]string{}
	for _, dependency := range dependencies {
		v.register("dependency", dependency.ID)
		v.dependencyFields(dependency)
		v.dependencyEnds(dependency)
		v.dependencySourceRefs(dependency, sourceRefs)
		v.dependencyTriple(dependency, triples)
		v.dependencyPair(dependency, pairs)
	}
}

func (v *workspaceValidator) dependencyPair(dependency domain.Dependency, seen map[string]string) {
	if dependency.PredecessorRef.Kind != "task" || dependency.SuccessorRef.Kind != "task" ||
		dependency.PredecessorRef.ID == "" || dependency.SuccessorRef.ID == "" ||
		dependency.PredecessorRef.ID == dependency.SuccessorRef.ID {
		return
	}
	first, second := dependency.PredecessorRef.ID, dependency.SuccessorRef.ID
	if second < first {
		first, second = second, first
	}
	key := first + ":" + second
	if prev, ok := seen[key]; ok {
		v.warn("dependency_pair_has_several_links", fmt.Sprintf("dependency task pair %s and %s is also linked by %s; trackers may allow only one relation per pair", first, second, prev), "dependency", dependency.ID)
		return
	}
	seen[key] = dependency.ID
}

func (v *workspaceValidator) dependencyFields(dependency domain.Dependency) {
	const kind = "dependency"
	if !domain.ValidDependencyType(dependency.Type) {
		v.errorf("invalid_dependency_type", kind, dependency.ID, "invalid dependency type %q", dependency.Type)
	}
	if !domain.ValidDependencyStatus(dependency.Status) {
		v.errorf("invalid_dependency_status", kind, dependency.ID, "invalid dependency status %q", dependency.Status)
	}
	if !domain.ValidDependencyCriticality(dependency.Criticality) {
		v.errorf("invalid_dependency_criticality", kind, dependency.ID, "invalid dependency criticality %q", dependency.Criticality)
	}
}

// dependencyEnds checks the successor, the predecessor or the external
// party, the owner and the expected resolution date.
func (v *workspaceValidator) dependencyEnds(dependency domain.Dependency) {
	const kind = "dependency"
	if dependency.SuccessorRef.ID == "" {
		v.errorf("missing_dependency_successor", kind, dependency.ID, "dependency successor_ref is required")
	} else {
		v.resolves(dependency.SuccessorRef, kind, dependency.ID, "dependency successor_ref")
	}
	switch {
	case dependency.Type == "external_dependency":
		if dependency.ExternalRef.ID == "" && dependency.Description == "" && dependency.OwnerRef.ID == "" && dependency.ExpectedResolutionDate == "" {
			v.warn("incomplete_external_dependency", "external dependency should define external_ref, description, owner_ref or expected_resolution_date", kind, dependency.ID)
		}
	case dependency.PredecessorRef.ID == "":
		v.errorf("missing_dependency_predecessor", kind, dependency.ID, "dependency predecessor_ref is required for task-to-task dependency")
	default:
		v.resolves(dependency.PredecessorRef, kind, dependency.ID, "dependency predecessor_ref")
	}
	if dependency.PredecessorRef.Kind == "task" && dependency.SuccessorRef.Kind == "task" && dependency.PredecessorRef.ID == dependency.SuccessorRef.ID {
		v.errorf("self_dependency", kind, dependency.ID, "dependency predecessor_ref and successor_ref must not reference the same task")
	}
	if dependency.OwnerRef.ID != "" {
		v.resolves(dependency.OwnerRef, kind, dependency.ID, "dependency owner_ref")
	}
	if dependency.ExpectedResolutionDate != "" && !validDate(dependency.ExpectedResolutionDate) {
		v.errorf("invalid_dependency_expected_resolution_date", kind, dependency.ID, "dependency expected_resolution_date %q must use YYYY-MM-DD", dependency.ExpectedResolutionDate)
	}
}

func (v *workspaceValidator) dependencySourceRefs(dependency domain.Dependency, seen map[string]string) {
	for _, sourceRef := range dependency.SourceRefs {
		if sourceRef.Source == "" || sourceRef.ObjectType == "" || sourceRef.ObjectID == "" {
			v.errorf("invalid_source_ref", "dependency", dependency.ID, "dependency source_refs require source, object_type and object_id")
			continue
		}
		key := sourceRef.Source + ":" + sourceRef.ObjectType + ":" + sourceRef.ObjectID
		if prev, ok := seen[key]; ok {
			v.errorf("duplicate_dependency_source_ref", "dependency", dependency.ID, "dependency source_ref %s already used by %s", key, prev)
			continue
		}
		seen[key] = dependency.ID
	}
}

func (v *workspaceValidator) dependencyTriple(dependency domain.Dependency, seen map[string]string) {
	if dependency.PredecessorRef.ID == "" || dependency.SuccessorRef.ID == "" {
		return
	}
	key := dependencyTripleKey(dependency.Type, dependency.PredecessorRef, dependency.SuccessorRef)
	if prev, ok := seen[key]; ok {
		v.errorf("duplicate_dependency_triple", "dependency", dependency.ID, "dependency predecessor/successor/type triple already used by %s", prev)
		return
	}
	seen[key] = dependency.ID
}

func dependencyTripleKey(dependencyType string, predecessor, successor domain.Ref) string {
	predecessorKey := predecessor.Kind + ":" + predecessor.ID
	successorKey := successor.Kind + ":" + successor.ID
	if dependencyType == "relates" && successorKey < predecessorKey {
		predecessorKey, successorKey = successorKey, predecessorKey
	}
	return dependencyType + ":" + predecessorKey + ":" + successorKey
}

func (v *workspaceValidator) deadlines(deadlines []domain.Deadline) {
	for _, deadline := range deadlines {
		v.register("deadline", deadline.ID)
		if deadline.TargetRef.Kind != "task" || deadline.TargetRef.ID == "" {
			v.errorf("invalid_deadline_target", "deadline", deadline.ID, "deadline target_ref must name a task")
		} else {
			v.resolves(deadline.TargetRef, "deadline", deadline.ID, "deadline target_ref")
		}
		if !domain.ValidDeadlineType(deadline.Type) {
			v.errorf("invalid_deadline_type", "deadline", deadline.ID, "invalid deadline type %q", deadline.Type)
		}
		if !domain.ValidDeadlineCriticality(deadline.Criticality) {
			v.errorf("invalid_deadline_criticality", "deadline", deadline.ID, "invalid deadline criticality %q", deadline.Criticality)
		}
		if deadline.Type == "due_timestamp" {
			if _, err := time.Parse(time.RFC3339, deadline.DueTimestamp); err != nil {
				v.errorf("invalid_deadline_timestamp", "deadline", deadline.ID, "deadline due_timestamp %q must be RFC3339 with an offset", deadline.DueTimestamp)
			}
		} else if !validDate(deadline.DueDate) {
			v.errorf("invalid_deadline_date", "deadline", deadline.ID, "deadline due_date %q must use YYYY-MM-DD", deadline.DueDate)
		}
	}
}

// taskDatesAndRefs runs after demands and dependencies are registered, so a
// task's references to them resolve.
func (v *workspaceValidator) taskDatesAndRefs(tasks []domain.Task) {
	for _, task := range tasks {
		v.warnIfLeadTimeExceedsPlannedSpan(task)
		for _, demandRef := range task.ResourceDemands {
			v.resolves(demandRef, "task", task.ID, "task resource demand")
		}
		for _, dependencyRef := range task.Dependencies {
			v.resolves(dependencyRef, "task", task.ID, "task dependency")
		}
	}
}

func isHourUnit(unit string) bool {
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "hours", "hour", "h", "agent_hours", "minutes":
		return true
	default:
		return false
	}
}

func (v *workspaceValidator) warnIfLeadTimeExceedsPlannedSpan(task domain.Task) {
	if task.LeadTime == nil || !validDate(task.PlannedStart) || !validDate(task.PlannedFinish) {
		return
	}
	start, _ := time.Parse("2006-01-02", task.PlannedStart)
	finish, _ := time.Parse("2006-01-02", task.PlannedFinish)
	if finish.Before(start) {
		return
	}
	span := finish.Sub(start).Hours() / 24
	required := task.LeadTime.CalendarDays
	if task.LeadTime.WorkingDays > 0 {
		span = 0
		for day := start; !day.After(finish); day = day.AddDate(0, 0, 1) {
			if day.Weekday() != time.Saturday && day.Weekday() != time.Sunday {
				span++
			}
		}
		required = task.LeadTime.WorkingDays
	}
	if required > 0 && span < required {
		v.warn("task_planned_span_shorter_than_lead_time", fmt.Sprintf("task planned date span %.0f days is shorter than lead time %g days", span, required), "task", task.ID)
	}
}

func (v *workspaceValidator) demandTaskLinks(tasks []domain.Task, demands []domain.ResourceDemand) {
	taskByID := make(map[string]domain.Task, len(tasks))
	for _, task := range tasks {
		taskByID[task.ID] = task
	}
	demandByID := make(map[string]domain.ResourceDemand, len(demands))
	for _, demand := range demands {
		demandByID[demand.ID] = demand
		task, ok := taskByID[demand.TaskRef.ID]
		if ok && !refListHasID(task.ResourceDemands, demand.ID) {
			v.warn("demand_not_listed_by_task", fmt.Sprintf("resource demand %s points to task %s, but the task does not list it", demand.ID, task.ID), "resource_demand", demand.ID)
		}
	}
	for _, task := range tasks {
		for _, ref := range task.ResourceDemands {
			if demand, ok := demandByID[ref.ID]; ok && demand.TaskRef.ID != task.ID {
				v.warn("task_lists_demand_of_other_task", fmt.Sprintf("task %s lists resource demand %s, which points to task %s", task.ID, demand.ID, demand.TaskRef.ID), "task", task.ID)
			}
		}
	}
}

func (v *workspaceValidator) demandSupersessionRefs(demands []domain.ResourceDemand) {
	for _, demand := range demands {
		if demand.SupersededBy.ID != "" {
			v.resolves(demand.SupersededBy, "resource_demand", demand.ID, "demand superseded_by")
		}
		if demand.Supersedes.ID != "" {
			v.resolves(demand.Supersedes, "resource_demand", demand.ID, "demand supersedes")
		}
	}
}

func (v *workspaceValidator) capacities(capacities []domain.Capacity) {
	for _, capacity := range capacities {
		v.register("capacity", capacity.ID)
		v.resolves(capacity.ResourceRef, "capacity", capacity.ID, "capacity resource_ref")
		if capacity.Unit == "" {
			v.errorf("missing_unit", "capacity", capacity.ID, "capacity unit is required")
		}
		if capacity.Type == "" {
			v.errorf("missing_capacity_type", "capacity", capacity.ID, "capacity type is required")
		}
	}
}

func (v *workspaceValidator) availabilities(availabilities []domain.Availability) {
	for _, availability := range availabilities {
		v.register("availability", availability.ID)
		v.resolves(availability.ResourceRef, "availability", availability.ID, "availability resource_ref")
	}
}

func (v *workspaceValidator) proposals(proposals []domain.Proposal) {
	for _, proposal := range proposals {
		v.register("proposal", proposal.ID)
		if !domain.ValidProposalStatus(proposal.Status) {
			v.errorf("invalid_proposal_status", "proposal", proposal.ID, "invalid proposal status %q", proposal.Status)
		}
	}
}

func (v *workspaceValidator) scenarios(scenarios []domain.Scenario) {
	for _, scenario := range scenarios {
		v.register("scenario", scenario.ID)
		if !domain.ValidScenarioStatus(scenario.Status) {
			v.errorf("invalid_scenario_status", "scenario", scenario.ID, "invalid scenario status %q", scenario.Status)
		}
		if scenario.CalibrationRef.ID != "" {
			v.resolves(scenario.CalibrationRef, "scenario", scenario.ID, "scenario calibration_ref")
		}
	}
}

func (v *workspaceValidator) calibrations(calibrations []domain.Calibration, baselines []domain.Baseline) {
	baselineSeals := map[string]string{}
	for _, baseline := range baselines {
		if baseline.Seal != nil {
			baselineSeals[baseline.ID] = baseline.Seal.Digest
		}
	}
	for _, calibration := range calibrations {
		v.register("calibration", calibration.ID)
		scopeResources := stringSet(calibration.Scope.Resources)
		seenRequired := map[string]bool{}
		for _, resourceID := range calibration.Scope.RequireMeasurement {
			if seenRequired[resourceID] {
				v.errorf("duplicate_calibration_measurement_resource", "calibration", calibration.ID, "calibration scope require_measurement repeats resource %q", resourceID)
				continue
			}
			seenRequired[resourceID] = true
			if !scopeResources[resourceID] {
				v.errorf("calibration_measurement_resource_out_of_scope", "calibration", calibration.ID, "calibration scope require_measurement resource %q is not in scope.resources", resourceID)
			}
		}
		if calibration.Scope.Since != "" {
			if _, err := time.Parse(calendarDateLayout, calibration.Scope.Since); err != nil {
				v.errorf("invalid_since", "calibration", calibration.ID, "calibration since %q must be YYYY-MM-DD", calibration.Scope.Since)
			}
		}
		if calibration.Result.Method != "" && calibration.Result.Method != "size_bands" && calibration.Result.Method != "prior" {
			v.errorf("calibration_method_unknown", "calibration", calibration.ID, "calibration method %q is unknown", calibration.Result.Method)
		}
		if calibration.Result.Method == "prior" && strings.TrimSpace(calibration.Result.PriorSource) == "" {
			v.errorf("calibration_prior_source_required", "calibration", calibration.ID, "prior calibration must cite a source")
		}
		if calibration.Result.Method == "size_bands" {
			missingFactor := len(calibration.Result.SizeBands) != 3
			for _, band := range calibration.Result.SizeBands {
				if band.Factor == nil {
					missingFactor = true
				}
			}
			if missingFactor {
				v.errorf("calibration_band_factor_missing", "calibration", calibration.ID, "size_bands calibration must contain three bands with factors")
			}
		}
		v.resolves(calibration.ApprovedBy, "calibration", calibration.ID, "calibration approved_by")
		for _, source := range calibration.SourceBaselines {
			v.resolves(domain.Ref{Kind: "baseline", ID: source.ID}, "calibration", calibration.ID, "calibration source baseline")
			if digest, ok := baselineSeals[source.ID]; ok && source.SealSHA256 != digest {
				v.errorf("calibration_source_baseline_changed", "calibration", calibration.ID, "source baseline %s seal no longer matches the calibration record", source.ID)
			}
		}
		if calibration.Result.Count != len(calibration.Sample.Tasks) {
			v.errorf("invalid_calibration_count", "calibration", calibration.ID, "calibration count %d does not match %d sample tasks", calibration.Result.Count, len(calibration.Sample.Tasks))
		}
		if calibration.SealSHA256 == "" {
			v.errorf("missing_calibration_seal", "calibration", calibration.ID, "calibration seal_sha256 is required")
		} else if digest, err := domain.CalibrationDigest(calibration); err != nil || digest != calibration.SealSHA256 {
			v.errorf("calibration_modified", "calibration", calibration.ID, "sealed calibration content does not match its digest")
		}
	}
}

func (v *workspaceValidator) actuals(actuals []domain.Actual) {
	byID := make(map[string]domain.Actual, len(actuals))
	for _, actual := range actuals {
		byID[actual.ID] = actual
	}
	for _, actual := range actuals {
		v.register("actual", actual.ID)
		if actual.AcceptedBy.ID == "" {
			v.errorf("missing_accepted_actor", "actual", actual.ID, "actual accepted_by is required")
		}
		if actual.Unit == "" && actual.Amount != 0 {
			v.errorf("missing_unit", "actual", actual.ID, "actual unit is required when amount is present")
		}
		if actual.Measurement != "" && actual.Measurement != "measured" && actual.Measurement != "stated" && actual.Measurement != "judged" {
			v.errorf("invalid_measurement", "actual", actual.ID, "actual measurement must be measured, stated, or judged, got %q", actual.Measurement)
		} else if actual.Measurement != "" && !estimateConsumptionTypes[actual.Type] {
			v.errorf("invalid_measurement", "actual", actual.ID, "actual measurement is only valid on consumption actuals")
		}
		if actual.Type != "correction" {
			continue
		}
		if actual.CorrectsRef.Kind != "actual" || actual.CorrectsRef.ID == "" {
			v.errorf("invalid_actual_correction", "actual", actual.ID, "correction must have an actual corrects_ref")
			continue
		}
		original, ok := byID[actual.CorrectsRef.ID]
		if !ok {
			v.errorf("unresolved_reference", "actual", actual.ID, "correction target actual %q does not exist", actual.CorrectsRef.ID)
			continue
		}
		if original.Type == "correction" || !estimateConsumptionTypes[original.Type] {
			v.errorf("actual_not_correctable", "actual", actual.ID, "correction target actual %s is not correctable", original.ID)
		}
		if actual.CorrectedAmount == nil && actual.CorrectedStatusDate == "" {
			v.errorf("invalid_actual_correction", "actual", actual.ID, "correction must provide corrected_amount or corrected_status_date")
		}
		if actual.DemandRef.ID != original.DemandRef.ID {
			v.errorf("actual_correction_demand_mismatch", "actual", actual.ID, "correction demand %s does not match original demand %s", actual.DemandRef.ID, original.DemandRef.ID)
		}
		if actual.Unit != original.Unit {
			v.errorf("actual_correction_unit_mismatch", "actual", actual.ID, "correction unit %s does not match original unit %s", actual.Unit, original.Unit)
		}
	}
}

func (v *workspaceValidator) evidence(evidence []domain.Evidence) {
	for _, item := range evidence {
		v.register("evidence", item.ID)
		if item.Type == "" {
			v.errorf("missing_evidence_type", "evidence", item.ID, "evidence type is required")
		}
	}
}

func (v *workspaceValidator) baselineScope(baseline domain.Baseline) {
	if baseline.Scope != "" && baseline.Scope != "tasks" {
		v.errorf("baseline_scope_unknown", "baseline", baseline.ID, "baseline scope %q is unknown", baseline.Scope)
	}
}

func (v *workspaceValidator) baselines(baselines []domain.Baseline) {
	for _, baseline := range baselines {
		v.register("baseline", baseline.ID)
		if baseline.ID != "" && !safeBaselineID(baseline.ID) {
			v.errorf("invalid_baseline_id", "baseline", baseline.ID, "baseline id %q must be a portable filename segment", baseline.ID)
		}
		v.baselineScope(baseline)
		if baseline.ApprovedBy.ID == "" {
			v.errorf("missing_approved_actor", "baseline", baseline.ID, "baseline approved_by is required")
		} else {
			v.resolves(baseline.ApprovedBy, "baseline", baseline.ID, "baseline approved_by")
		}
		for _, task := range baseline.IncludedTasks {
			v.resolves(task.Ref, "baseline", baseline.ID, "baseline included task")
			startValid := task.PlannedStart == "" || validDate(task.PlannedStart)
			finishValid := task.PlannedFinish == "" || validDate(task.PlannedFinish)
			if !startValid {
				v.errorf("invalid_baseline_date", "baseline", baseline.ID, "included task %s planned_start %q must use YYYY-MM-DD", task.ID, task.PlannedStart)
			}
			if !finishValid {
				v.errorf("invalid_baseline_date", "baseline", baseline.ID, "included task %s planned_finish %q must use YYYY-MM-DD", task.ID, task.PlannedFinish)
			}
			if startValid && finishValid && task.PlannedStart != "" && task.PlannedFinish != "" && task.PlannedStart > task.PlannedFinish {
				v.errorf("invalid_baseline_date_range", "baseline", baseline.ID, "included task %s planned_start %s is after planned_finish %s", task.ID, task.PlannedStart, task.PlannedFinish)
			}
		}
		for _, demand := range baseline.IncludedDemands {
			v.resolves(demand.Ref, "baseline", baseline.ID, "baseline included demand")
			hasEstimate := demand.Task != "" || demand.Resource != "" || demand.Unit != "" || demand.PlannedAmount != nil
			if !hasEstimate {
				continue
			}
			if demand.Task == "" {
				v.errorf("missing_baseline_task", "baseline", baseline.ID, "included demand %s task is required with estimate fields", demand.ID)
			} else {
				v.resolves(domain.Ref{Kind: "task", ID: demand.Task}, "baseline", baseline.ID, "baseline demand task")
			}
			if demand.Resource == "" {
				v.errorf("missing_baseline_resource", "baseline", baseline.ID, "included demand %s resource is required with estimate fields", demand.ID)
			} else if !exists(v.ids, domain.Ref{Kind: "resource", ID: demand.Resource}) && !exists(v.ids, domain.Ref{Kind: "resource_pool", ID: demand.Resource}) {
				v.errorf("unresolved_reference", "baseline", baseline.ID, "baseline demand resource %q does not exist", demand.Resource)
			}
			if demand.Unit == "" {
				v.errorf("missing_baseline_unit", "baseline", baseline.ID, "included demand %s unit is required with estimate fields", demand.ID)
			}
			if demand.PlannedAmount == nil {
				v.errorf("missing_baseline_amount", "baseline", baseline.ID, "included demand %s planned_amount is required with estimate fields", demand.ID)
			} else if !validAmount(*demand.PlannedAmount) {
				v.errorf("invalid_baseline_amount", "baseline", baseline.ID, "included demand %s planned_amount must be a finite number, zero or greater", demand.ID)
			}
		}
		if baseline.Seal != nil {
			if baseline.Seal.Algorithm != "sha256" {
				v.errorf("invalid_baseline_seal", "baseline", baseline.ID, "baseline seal algorithm must be sha256")
			} else if digest, err := domain.BaselineDigest(baseline); err != nil || digest != baseline.Seal.Digest {
				v.errorf("baseline_modified", "baseline", baseline.ID, "sealed baseline content does not match its digest")
			}
		}
	}
}

func (v *workspaceValidator) currentPlan(plan domain.CurrentPlan) {
	if plan.BasedOnBaseline.ID != "" {
		v.resolves(plan.BasedOnBaseline, "current_plan", plan.ID, "current plan based_on_baseline")
	}
}

func (v *workspaceValidator) auditRecords(records []domain.AuditRecord) {
	byID := make(map[string]domain.AuditRecord, len(records))
	for _, audit := range records {
		byID[audit.ID] = audit
	}
	for _, audit := range records {
		v.register("audit_record", audit.ID)
		if audit.ActorRef.ID == "" {
			v.errorf("missing_audit_actor", "audit_record", audit.ID, "audit actor_ref is required")
		}
		if audit.Operation == "" {
			v.errorf("missing_audit_operation", "audit_record", audit.ID, "audit operation is required")
		}
		if audit.Operation == "actual_correct_status" {
			var original domain.AuditRecord
			var ok bool
			if audit.CorrectsRef != nil {
				original, ok = byID[audit.CorrectsRef.ID]
			}
			if audit.CorrectsRef == nil || audit.CorrectsRef.Kind != "audit_record" || audit.CorrectsRef.ID == "" || !ok {
				v.errorf("invalid_status_correction", "audit_record", audit.ID, "status correction must reference an existing audit record")
			} else if original.Operation != "actual_add_status" {
				v.errorf("status_audit_not_correctable", "audit_record", audit.ID, "status correction target %s is not an actual_add_status record", original.ID)
			} else if audit.TargetRef != original.TargetRef || audit.NewStatus != original.NewStatus {
				v.errorf("invalid_status_correction", "audit_record", audit.ID, "status correction task and status must match original %s", original.ID)
			}
			if !validDate(audit.StatusDate) {
				v.errorf("invalid_status_date", "audit_record", audit.ID, "status correction status_date %q must use YYYY-MM-DD", audit.StatusDate)
			}
		}
	}
}

func statusDateZoneDiagnostics(ws domain.Workspace) []Diagnostic {
	var diagnostics []Diagnostic
	actualCorrections := LatestActualCorrections(ws.Actuals)
	for _, actual := range ws.Actuals {
		if actual.Type == "correction" || actual.StatusDate == "" || actual.OccurredAt == "" {
			continue
		}
		if correction, covered := actualCorrections[actual.ID]; covered && correction.CorrectedStatusDate != "" {
			continue
		}
		expected := projectDate(ws.Project, actual.OccurredAt)
		if naiveStatusDateOutsideZone(actual.StatusDate, actual.OccurredAt, expected) {
			diagnostics = append(diagnostics, statusDateZoneDiagnostic("actual", actual.ID, actual.StatusDate, expected, actual.OccurredAt))
		}
	}
	statusCorrections := LatestStatusCorrections(ws.AuditRecords)
	for _, audit := range ws.AuditRecords {
		if audit.Operation != "actual_add_status" || audit.StatusDate == "" || audit.OccurredAt == "" {
			continue
		}
		if _, covered := statusCorrections[audit.ID]; covered {
			continue
		}
		expected := projectDate(ws.Project, audit.OccurredAt)
		if naiveStatusDateOutsideZone(audit.StatusDate, audit.OccurredAt, expected) {
			diagnostics = append(diagnostics, statusDateZoneDiagnostic("audit_record", audit.ID, audit.StatusDate, expected, audit.OccurredAt))
		}
	}
	return diagnostics
}

// naiveStatusDateOutsideZone reports a status date that was taken from the
// literal date of occurred_at (the behavior before project-zone dating) and
// differs from the project-zone date. A status date given explicitly with
// --status-date differs from both and is left alone.
func naiveStatusDateOutsideZone(stored, occurredAt, expected string) bool {
	return expected != "" && stored != expected && stored == datePart(occurredAt)
}

func statusDateZoneDiagnostic(kind, id, stored, expected, occurredAt string) Diagnostic {
	return Diagnostic{
		Code:     "status_date_outside_project_zone",
		Message:  fmt.Sprintf("stored status_date %s differs from project-zone date %s of occurred_at %s; append a status-date correction", stored, expected, occurredAt),
		Severity: "warning",
		Target:   Target{Kind: kind, ID: id},
	}
}

// overrunReviews runs last, when the actors and evidence its reviews name
// are registered.
func (v *workspaceValidator) overrunReviews(demands []domain.ResourceDemand) {
	for _, demand := range demands {
		review := demand.OverrunReview
		if review == nil {
			continue
		}
		if !validAmount(review.AcknowledgedForecast) {
			v.errorf("invalid_overrun_review", "resource_demand", demand.ID, "overrun_review acknowledged_forecast must be a finite number, zero or greater")
		}
		if review.Unit != demand.Unit {
			v.errorf("overrun_review_unit_mismatch", "resource_demand", demand.ID, "overrun_review unit %q differs from demand unit %q", review.Unit, demand.Unit)
		}
		v.resolves(review.ReviewedBy, "resource_demand", demand.ID, "overrun_review reviewed_by")
		for _, ref := range review.EvidenceRefs {
			v.resolves(ref, "resource_demand", demand.ID, "overrun_review evidence")
		}
	}
}

// taskPlanningDiagnostics warns about accepted tasks whose planned finish is
// after the project status date (GAP-028). Such a window is stale: the work is
// done, and once relations are pushed to OpenProject its scheduling moves the
// successors after the stale finish.
func taskPlanningDiagnostics(ws domain.Workspace) []Diagnostic {
	statusDate := ws.Project.DefaultStatusDate
	if statusDate == "" {
		return nil
	}
	var diagnostics []Diagnostic
	for _, task := range ws.Tasks {
		if task.TrackingStatus != "accepted" || task.PlannedFinish == "" || task.PlannedFinish <= statusDate {
			continue
		}
		diagnostics = append(diagnostics, Diagnostic{
			Code: "accepted_task_planned_after_status_date",
			Message: fmt.Sprintf("task %s is accepted but its planned finish %s is after the status date %s; run replan task record-actual-window",
				task.ID, task.PlannedFinish, statusDate),
			Severity: "warning",
			Target:   Target{Kind: "task", ID: task.ID},
		})
	}
	return diagnostics
}

// Check the resulting state. An omitted remainder reads as zero, and
// cancelled demands can retain work that was never done.
func checkDemandRemaining(errors *[]Diagnostic, demand domain.ResourceDemand) {
	if demand.Status == "consumed" && demand.Remaining() != 0 {
		*errors = append(*errors, demandDiag("consumed_demand_has_remaining", "consumed resource demand must have a zero remaining amount", demand.ID))
	}
}

func finiteAmount(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func validAmount(v float64) bool {
	return finiteAmount(v) && v >= 0
}

func dependencyPlanningDiagnostics(ws domain.Workspace) []Diagnostic {
	taskByID := map[string]domain.Task{}
	for _, task := range ws.Tasks {
		taskByID[task.ID] = task
	}
	var diagnostics []Diagnostic
	undated, withoutStatusDate := 0, 0
	for _, dependency := range ws.Dependencies {
		if dependency.Type != "relates" && dependency.Criticality == "required" && dependency.Status != "resolved" && dependency.Status != "cancelled" {
			if undatedSuccessor(dependency, taskByID) {
				undated++
			} else if ws.Project.DefaultStatusDate == "" && plannedAheadSuccessor(dependency, taskByID) {
				withoutStatusDate++
			} else if reason, due := unresolvedDependencyReason(dependency, taskByID, ws.Project.DefaultStatusDate); due {
				diagnostics = append(diagnostics, Diagnostic{
					Code:     "required_dependency_unresolved",
					Message:  fmt.Sprintf("required dependency %s is %s%s", dependency.ID, dependency.Status, reason),
					Severity: "warning",
					Target:   Target{Kind: "dependency", ID: dependency.ID},
				})
			}
		}
		switch dependency.Type {
		case "finish_to_start":
			if !dependencyActive(dependency.Status) {
				continue
			}
			predecessor, predecessorOK := taskByID[dependency.PredecessorRef.ID]
			successor, successorOK := taskByID[dependency.SuccessorRef.ID]
			if predecessorOK && predecessor.PlannedFinish == "" {
				diagnostics = append(diagnostics, Diagnostic{
					Code:     "dependency_predecessor_finish_unknown",
					Message:  fmt.Sprintf("dependency %s predecessor task %s has no planned_finish", dependency.ID, predecessor.ID),
					Severity: "warning",
					Target:   Target{Kind: "dependency", ID: dependency.ID},
				})
			}
			if successorOK && successor.PlannedStart == "" {
				diagnostics = append(diagnostics, Diagnostic{
					Code:     "dependency_successor_start_unknown",
					Message:  fmt.Sprintf("dependency %s successor task %s has no planned_start", dependency.ID, successor.ID),
					Severity: "warning",
					Target:   Target{Kind: "dependency", ID: dependency.ID},
				})
			}
			if predecessorOK && successorOK && predecessor.PlannedFinish != "" && successor.PlannedStart != "" && successor.PlannedStart < predecessor.PlannedFinish {
				diagnostics = append(diagnostics, Diagnostic{
					Code:     "dependency_successor_starts_before_predecessor_finish",
					Message:  fmt.Sprintf("dependency %s successor task %s starts before predecessor task %s planned_finish", dependency.ID, successor.ID, predecessor.ID),
					Severity: "warning",
					Target:   Target{Kind: "dependency", ID: dependency.ID},
				})
			}
		case "blocks":
			successor, successorOK := taskByID[dependency.SuccessorRef.ID]
			if successorOK && dependencyActive(dependency.Status) && successorBlockedByOpenDependencyStatus(successor.TrackingStatus) {
				diagnostics = append(diagnostics, Diagnostic{
					Code:     "dependency_blocks_active_successor",
					Message:  fmt.Sprintf("dependency %s is %s while successor task %s is %s", dependency.ID, dependency.Status, successor.ID, successor.TrackingStatus),
					Severity: "warning",
					Target:   Target{Kind: "dependency", ID: dependency.ID},
				})
			}
		}
	}
	if withoutStatusDate > 0 {
		diagnostics = append(diagnostics, Diagnostic{
			Code:     "required_dependencies_without_status_date",
			Message:  fmt.Sprintf("the project has no default_status_date, so %d open required dependencies of tasks not yet started cannot be checked; set it with replan project set-status-date", withoutStatusDate),
			Severity: "warning",
			Target:   Target{Kind: "project", ID: ws.Project.ID},
		})
	}
	if undated > 0 {
		diagnostics = append(diagnostics, Diagnostic{
			Code:     "required_dependencies_undated",
			Message:  undatedDependenciesMessage(undated),
			Severity: "warning",
			Target:   Target{Kind: "project", ID: ws.Project.ID},
		})
	}
	return diagnostics
}

func undatedDependenciesMessage(count int) string {
	if count == 1 {
		return "1 open required dependency leads to a task without a planned start; it is checked once the task has dates"
	}
	return fmt.Sprintf("%d open required dependencies lead to tasks without a planned start; they are checked once those tasks have dates", count)
}

// plannedAheadSuccessor reports an open dependency whose dated successor has
// not been taken up and whose predecessor is not done.
func plannedAheadSuccessor(dependency domain.Dependency, taskByID map[string]domain.Task) bool {
	if dependency.Status != "open" || dependency.SuccessorRef.Kind != "task" || predecessorSatisfiesDependency(dependency, taskByID) {
		return false
	}
	successor, ok := taskByID[dependency.SuccessorRef.ID]
	return ok && successor.PlannedStart != "" && plannedAhead(successor.TrackingStatus)
}

// undatedSuccessor reports an open dependency whose successor task has not
// been taken up and has no planned start yet, while its predecessor is not done:
// a fresh plan has many of these, and one warning for all of them is enough.
// Such a dependency gets no required_dependency_unresolved of its own.
func undatedSuccessor(dependency domain.Dependency, taskByID map[string]domain.Task) bool {
	// A finish_to_start dependency already names the undated successor in
	// dependency_successor_start_unknown.
	if dependency.Type == "finish_to_start" || dependency.Status != "open" || dependency.SuccessorRef.Kind != "task" || predecessorSatisfiesDependency(dependency, taskByID) {
		return false
	}
	successor, ok := taskByID[dependency.SuccessorRef.ID]
	return ok && successor.PlannedStart == "" && plannedAhead(successor.TrackingStatus)
}

// plannedAhead is a task status of work not yet taken up: not started, or no
// status at all. A ready, blocked or started task is current work.
func plannedAhead(status string) bool {
	return status == "" || status == "not_started"
}

// unresolvedDependencyReason decides whether an unresolved required
// dependency is worth a warning now. An open dependency whose successor is a
// task that has not started and is planned after the status date is the
// normal state of a plan made ahead, so it is quiet until then. Any other
// status, a stale record, a started or due successor, or a missing status
// date still warns. A successor without a planned start is counted once by
// required_dependencies_undated.
func unresolvedDependencyReason(dependency domain.Dependency, taskByID map[string]domain.Task, statusDate string) (string, bool) {
	if predecessorSatisfiesDependency(dependency, taskByID) {
		return ": the predecessor is done, record the dependency as resolved", true
	}
	if dependency.Status != "open" || dependency.SuccessorRef.Kind != "task" {
		return "", true
	}
	successor, ok := taskByID[dependency.SuccessorRef.ID]
	if !ok {
		return "", true
	}
	switch successor.TrackingStatus {
	case "in_progress", "review_ready", "done", "accepted":
		return fmt.Sprintf(" while successor task %s is %s", successor.ID, successor.TrackingStatus), true
	}
	if successor.PlannedStart == "" {
		// Work planned ahead without dates is not due yet; validate counts
		// such dependencies once in required_dependencies_undated.
		return "", !plannedAhead(successor.TrackingStatus)
	}
	if statusDate == "" {
		// Counted once by required_dependencies_without_status_date.
		return "", !plannedAhead(successor.TrackingStatus)
	}
	if successor.PlannedStart <= statusDate {
		return fmt.Sprintf(" and successor task %s is planned to start on %s", successor.ID, successor.PlannedStart), true
	}
	return "", false
}

func dependencyActive(status string) bool {
	return status == "open" || status == "blocked" || status == "unknown"
}

func successorBlockedByOpenDependencyStatus(status string) bool {
	return status == "ready" || status == "in_progress" || status == "review_ready"
}

func validateSourceProfiles(result *ValidateResult, profiles []domain.SourceProfile) {
	seen := map[string]bool{}
	for _, profile := range profiles {
		targetID := profile.ID
		if targetID == "" {
			targetID = profile.Source
		}
		if profile.ID == "" {
			addError(result, "missing_source_profile_id", "source profile id is required", "source_profile", targetID)
		} else if seen[profile.ID] {
			addError(result, "duplicate_source_profile_id", fmt.Sprintf("duplicate source profile id %q", profile.ID), "source_profile", profile.ID)
		}
		seen[profile.ID] = true
		if profile.Source == "" {
			addError(result, "missing_source_profile_source", "source profile source is required", "source_profile", targetID)
			continue
		}
		if profile.Source != "openproject" && profile.Source != "github" {
			addError(result, "unsupported_source_profile_source", fmt.Sprintf("unsupported source profile source %q", profile.Source), "source_profile", targetID)
			continue
		}
		if profile.Source == "openproject" {
			validateOpenProjectSourceProfile(result, profile, targetID)
		} else {
			validateGitHubSourceProfile(result, profile, targetID)
		}
	}
}

func validateGitHubSourceProfile(result *ValidateResult, profile domain.SourceProfile, targetID string) {
	parts := strings.Split(profile.Repository, "/")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		addError(result, "invalid_github_repository", "GitHub source profile repository must use owner/repository", "source_profile", targetID)
	}
	if len(profile.StatusMap) == 0 {
		addError(result, "missing_github_status_map", "GitHub source profile status_map is required", "source_profile", targetID)
	}
	if profile.TokenEnv != "" && !validEnvName(profile.TokenEnv) {
		addError(result, "invalid_github_token_env", "GitHub source profile token_env must be an environment variable name, not a token value", "source_profile", targetID)
	}
	for key, status := range profile.StatusMap {
		if strings.TrimSpace(key) == "" || !domain.ValidTrackingStatus(status) {
			addError(result, "invalid_github_status_map", fmt.Sprintf("GitHub status map entry %q has invalid tracking status %q", key, status), "source_profile", targetID)
		}
	}
}

func validateOpenProjectSourceProfile(result *ValidateResult, profile domain.SourceProfile, targetID string) {
	if profile.BaseURL == "" {
		addError(result, "missing_openproject_base_url", "OpenProject source profile base_url is required", "source_profile", targetID)
	} else if !validHTTPURL(profile.BaseURL) {
		addError(result, "invalid_openproject_base_url", "OpenProject source profile base_url must be an http or https URL", "source_profile", targetID)
	}
	if profile.ProjectID == "" {
		addError(result, "missing_openproject_project_id", "OpenProject source profile project_id is required", "source_profile", targetID)
	}
	hasTokenEnv := profile.TokenEnv != ""
	hasCredentialProfile := profile.CredentialProfileRef != ""
	if !hasTokenEnv && !hasCredentialProfile {
		addWarning(result, "missing_openproject_credential_ref", "OpenProject source profile should reference token_env or credential_profile_ref", "source_profile", targetID)
	}
	if hasTokenEnv && !validEnvName(profile.TokenEnv) {
		addError(result, "invalid_openproject_token_env", "OpenProject source profile token_env must be an environment variable name, not a token value", "source_profile", targetID)
	}
	if strings.Contains(profile.BaseURL, "@") {
		addError(result, "secret_like_openproject_base_url", "OpenProject source profile base_url must not contain embedded credentials", "source_profile", targetID)
	}
	for key, status := range profile.StatusMap {
		if strings.TrimSpace(key) == "" || !domain.ValidTrackingStatus(status) {
			addError(result, "invalid_openproject_status_map", fmt.Sprintf("OpenProject status map entry %q has invalid tracking status %q", key, status), "source_profile", targetID)
		}
	}
}

func validHTTPURL(value string) bool {
	parsed, err := url.Parse(value)
	if err != nil {
		return false
	}
	return parsed.Host != "" && (parsed.Scheme == "http" || parsed.Scheme == "https")
}

func validEnvName(value string) bool {
	return regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`).MatchString(value)
}

func exists(ids map[string]string, ref domain.Ref) bool {
	if ref.Kind == "" || ref.ID == "" {
		return false
	}
	_, ok := ids[ref.Kind+":"+ref.ID]
	return ok
}

func addDiagnostic(result *ValidateResult, d Diagnostic) {
	if d.Severity == "warning" {
		result.Warnings = append(result.Warnings, d)
		return
	}
	result.Errors = append(result.Errors, d)
}

func addError(result *ValidateResult, code, message, kind, id string) {
	result.Errors = append(result.Errors, Diagnostic{
		Code:     code,
		Message:  message,
		Severity: "error",
		Target:   Target{Kind: kind, ID: id},
	})
}

func addWarning(result *ValidateResult, code, message, kind, id string) {
	result.Warnings = append(result.Warnings, Diagnostic{
		Code:     code,
		Message:  message,
		Severity: "warning",
		Target:   Target{Kind: kind, ID: id},
	})
}

func validDate(value string) bool {
	parsed, err := time.Parse("2006-01-02", value)
	if err != nil {
		return false
	}
	return parsed.Format("2006-01-02") == value
}

// validateCapacityEffectiveDates rejects effective dates that workload would
// have to ignore: a malformed date, or a range that ends before it starts.
func validateCapacityEffectiveDates(result *ValidateResult, capacity domain.Capacity) {
	valid := true
	for _, field := range []struct{ name, value string }{
		{"effective_from", capacity.EffectiveFrom},
		{"effective_to", capacity.EffectiveTo},
	} {
		if field.value == "" {
			continue
		}
		if !validDate(field.value) {
			addError(result, "invalid_capacity_date", fmt.Sprintf("capacity %s %q is not YYYY-MM-DD", field.name, field.value), "capacity", capacity.ID)
			valid = false
		}
	}
	if valid && capacity.EffectiveFrom != "" && capacity.EffectiveTo != "" && capacity.EffectiveTo < capacity.EffectiveFrom {
		addError(result, "invalid_capacity_range", fmt.Sprintf("capacity effective_to %s is before effective_from %s", capacity.EffectiveTo, capacity.EffectiveFrom), "capacity", capacity.ID)
	}
}
