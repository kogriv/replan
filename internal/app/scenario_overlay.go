package app

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/kogriv/replan/internal/domain"
)

type ScenarioOverlayResult struct {
	Workspace domain.Workspace
	Scenario  domain.Scenario
	Warnings  []Diagnostic
	Errors    []Diagnostic
}

func ApplyScenarioOverlay(ws domain.Workspace, scenarioID string) ScenarioOverlayResult {
	result := ScenarioOverlayResult{
		Workspace: cloneWorkspace(ws),
		Warnings:  []Diagnostic{},
		Errors:    []Diagnostic{},
	}
	scenario, ok := findScenario(ws.Scenarios, scenarioID)
	if !ok {
		result.Errors = append(result.Errors, Diagnostic{
			Code:     "scenario_not_found",
			Message:  fmt.Sprintf("scenario %s not found", scenarioID),
			Severity: "error",
			Target:   Target{Kind: "scenario", ID: scenarioID},
		})
		return result
	}
	result.Scenario = scenario
	result.Errors = append(result.Errors, projectScenarioChanges(&result.Workspace, scenario, false)...)
	if len(result.Errors) != 0 {
		// Keep the diagnostics without exposing a partially applied scenario.
		result.Workspace = cloneWorkspace(ws)
	}
	return result
}

// Decisions project only the fields that application can write to demands
// and their task windows. Approval leaves unsupported edits to application.
func projectScenarioChanges(ws *domain.Workspace, scenario domain.Scenario, decision bool) []Diagnostic {
	var diagnostics []Diagnostic
	demands := map[string]bool{}
	tasks := map[string]bool{}
	for _, change := range scenario.Changes {
		kind, id, field := scenarioChangeTarget(change.Path)
		amount := kind == "resource_demands" && (field == "planned_amount" || field == "remaining_amount")
		date := kind == "tasks" && (field == "planned_start" || field == "planned_finish")
		if decision && (!isSetOperation(change.Op) || (!amount && !date)) {
			continue
		}
		if diag, ok := applyScenarioChange(ws, scenario, change); !ok {
			if !decision || !date {
				diagnostics = append(diagnostics, diag)
			}
			continue
		}
		switch {
		case date:
			tasks[id] = true
		case amount || (kind == "resource_demands" && field == "earliest_start"):
			demands[id] = true
		}
	}
	if len(diagnostics) != 0 || (len(tasks) == 0 && len(demands) == 0) {
		return diagnostics
	}
	if !decision {
		diagnostics = projectedTaskDateDiagnostics(ws.Tasks, tasks)
	}

	// A later set can repair an intermediate amount or inherited date bound.
	// Check each affected demand once, after all changes have been projected.
	validation := ValidateResult{Errors: diagnostics}
	v := workspaceValidator{result: &validation}
	taskByID := make(map[string]domain.Task, len(ws.Tasks))
	for _, task := range ws.Tasks {
		taskByID[task.ID] = task
	}
	for _, demand := range ws.ResourceDemands {
		if !demands[demand.ID] && !tasks[demand.TaskRef.ID] {
			continue
		}
		checkDemandRemaining(&validation.Errors, demand)
		v.planDemand(demand, taskByID[demand.TaskRef.ID])
	}
	return validation.Errors
}

// Scenario IDs can contain dots. Only the first and last dots delimit fields.
func scenarioChangeTarget(path string) (kind, id, field string) {
	kind, rest, _ := strings.Cut(path, ".")
	if dot := strings.LastIndexByte(rest, '.'); dot >= 0 {
		return kind, rest[:dot], rest[dot+1:]
	}
	return kind, "", rest
}

// scenarioSetHandlers maps a set or replace change's path, by prefix and
// suffix, to the overlay rule that applies it.
var scenarioSetHandlers = []struct {
	prefix, suffix string
	apply          func(*domain.Workspace, domain.Scenario, domain.ScenarioChange) (Diagnostic, bool)
}{
	{"resource_demands.", ".remaining_amount", func(ws *domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (Diagnostic, bool) {
		return applyScenarioDemandAmount(ws, scenario, change, "remaining_amount")
	}},
	{"resource_demands.", ".planned_amount", func(ws *domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (Diagnostic, bool) {
		return applyScenarioDemandAmount(ws, scenario, change, "planned_amount")
	}},
	{"resource_demands.", ".resource_ref", applyScenarioDemandResourceRef},
	{"resource_demands.", ".earliest_start", applyScenarioDemandEarliestStart},
	{"resource_demands.", ".levelled", applyScenarioDemandLevelled},
	{"capacities.", ".amount", applyScenarioCapacityAmount},
	{"dependencies.", ".status", applyScenarioDependencyStatus},
	{"tasks.", ".planned_start", applyScenarioTaskDate},
	{"tasks.", ".planned_finish", applyScenarioTaskDate},
	{"tasks.", ".priority", applyScenarioTaskPriority},
	{"tasks.", ".lead_time", applyScenarioTaskLeadTime},
}

func applyScenarioChange(ws *domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (Diagnostic, bool) {
	if change.Op == "add" && change.Path == "availability.exceptions" {
		return applyScenarioAvailabilityException(ws, scenario, change)
	}
	if isSetOperation(change.Op) {
		for _, handler := range scenarioSetHandlers {
			if strings.HasPrefix(change.Path, handler.prefix) && strings.HasSuffix(change.Path, handler.suffix) {
				return handler.apply(ws, scenario, change)
			}
		}
	}
	return unsupportedScenarioOverlayChange(scenario, change), false
}

func unsupportedScenarioOverlayChange(scenario domain.Scenario, change domain.ScenarioChange) Diagnostic {
	return Diagnostic{
		Code:     "unsupported_scenario_change",
		Message:  fmt.Sprintf("scenario %s change %s %s is not supported by the in-memory overlay yet", scenario.ID, change.Op, change.Path),
		Severity: "error",
		Target:   Target{Kind: "scenario", ID: scenario.ID},
	}
}

func applyScenarioTaskDate(ws *domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (Diagnostic, bool) {
	applyChange, ok := scenarioApplyTaskDateChange(*ws, scenario, change)
	if !ok {
		return unsupportedScenarioApplyChange(scenario, change), false
	}
	for i := range ws.Tasks {
		if ws.Tasks[i].ID != applyChange.TargetID {
			continue
		}
		value := applyChange.NewValue.(string)
		if applyChange.Field == "planned_start" {
			ws.Tasks[i].PlannedStart = value
		} else {
			ws.Tasks[i].PlannedFinish = value
		}
		return Diagnostic{}, true
	}
	return unsupportedScenarioOverlayChange(scenario, change), false
}

func applyScenarioTaskPriority(ws *domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (Diagnostic, bool) {
	taskID := strings.TrimSuffix(strings.TrimPrefix(change.Path, "tasks."), ".priority")
	value, numeric := scenarioNumericAmount(change.Value)
	priority := int(value)
	if taskID == "" || !numeric || value != float64(priority) || priority < 1 || priority > 1000 {
		return Diagnostic{Code: "invalid_scenario_change_value", Message: fmt.Sprintf("scenario %s priority change for %s must be an integer from 1 to 1000", scenario.ID, taskID), Severity: "error", Target: Target{Kind: "task", ID: taskID}}, false
	}
	for i := range ws.Tasks {
		if ws.Tasks[i].ID == taskID {
			ws.Tasks[i].Priority = priority
			return Diagnostic{}, true
		}
	}
	return Diagnostic{Code: "scenario_unknown_task", Message: fmt.Sprintf("scenario %s references unknown task %s", scenario.ID, taskID), Severity: "error", Target: Target{Kind: "task", ID: taskID}}, false
}

func applyScenarioTaskLeadTime(ws *domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (Diagnostic, bool) {
	taskID := strings.TrimSuffix(strings.TrimPrefix(change.Path, "tasks."), ".lead_time")
	leadTime, ok := scenarioLeadTime(change.Value)
	if taskID == "" || !ok {
		return Diagnostic{Code: "invalid_scenario_change_value", Message: fmt.Sprintf("scenario %s lead_time change for %s must be null or contain exactly one positive working_days or calendar_days value", scenario.ID, taskID), Severity: "error", Target: Target{Kind: "task", ID: taskID}}, false
	}
	for i := range ws.Tasks {
		if ws.Tasks[i].ID == taskID {
			ws.Tasks[i].LeadTime = leadTime
			return Diagnostic{}, true
		}
	}
	return Diagnostic{Code: "scenario_unknown_task", Message: fmt.Sprintf("scenario %s references unknown task %s", scenario.ID, taskID), Severity: "error", Target: Target{Kind: "task", ID: taskID}}, false
}

func scenarioLeadTime(value any) (*domain.LeadTime, bool) {
	if value == nil {
		return nil, true
	}
	values, ok := value.(map[string]any)
	if !ok {
		return nil, false
	}
	working, hasWorking := scenarioNumericAmount(values["working_days"])
	calendar, hasCalendar := scenarioNumericAmount(values["calendar_days"])
	if hasWorking == hasCalendar || hasWorking && (working <= 0 || math.IsNaN(working) || math.IsInf(working, 0)) || hasCalendar && (calendar <= 0 || math.IsNaN(calendar) || math.IsInf(calendar, 0)) {
		return nil, false
	}
	reason, _ := values["reason"].(string)
	return &domain.LeadTime{WorkingDays: working, CalendarDays: calendar, Reason: reason}, true
}

func applyScenarioDemandLevelled(ws *domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (Diagnostic, bool) {
	demandID := strings.TrimSuffix(strings.TrimPrefix(change.Path, "resource_demands."), ".levelled")
	value, ok := change.Value.(bool)
	if demandID == "" || !ok {
		return Diagnostic{Code: "invalid_scenario_change_value", Message: fmt.Sprintf("scenario %s levelled change for %s must be a boolean", scenario.ID, demandID), Severity: "error", Target: Target{Kind: "resource_demand", ID: demandID}}, false
	}
	for i := range ws.ResourceDemands {
		if ws.ResourceDemands[i].ID == demandID {
			if !value && !isHourUnit(ws.ResourceDemands[i].Unit) {
				return Diagnostic{Code: "invalid_scenario_change_value", Message: fmt.Sprintf("scenario %s cannot set levelled false on non-hour resource demand %s", scenario.ID, demandID), Severity: "error", Target: Target{Kind: "resource_demand", ID: demandID}}, false
			}
			ws.ResourceDemands[i].Levelled = &value
			return Diagnostic{}, true
		}
	}
	return Diagnostic{Code: "scenario_unknown_resource_demand", Message: fmt.Sprintf("scenario %s references unknown resource demand %s", scenario.ID, demandID), Severity: "error", Target: Target{Kind: "resource_demand", ID: demandID}}, false
}

func applyScenarioDemandEarliestStart(ws *domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (Diagnostic, bool) {
	demandID := strings.TrimSuffix(strings.TrimPrefix(change.Path, "resource_demands."), ".earliest_start")
	if demandID == "" {
		return Diagnostic{
			Code:     "invalid_scenario_change_path",
			Message:  fmt.Sprintf("scenario %s earliest_start change has invalid path %s", scenario.ID, change.Path),
			Severity: "error",
			Target:   Target{Kind: "scenario", ID: scenario.ID},
		}, false
	}
	value, ok := change.Value.(string)
	if !ok || (value != "" && !validDate(value)) {
		return Diagnostic{
			Code:     "invalid_scenario_change_value",
			Message:  fmt.Sprintf("scenario %s earliest_start change for %s must be a YYYY-MM-DD date or an empty string", scenario.ID, demandID),
			Severity: "error",
			Target:   Target{Kind: "resource_demand", ID: demandID},
		}, false
	}
	for i := range ws.ResourceDemands {
		if ws.ResourceDemands[i].ID != demandID {
			continue
		}
		ws.ResourceDemands[i].Timing.EarliestStart = value
		return Diagnostic{}, true
	}
	return Diagnostic{
		Code:     "scenario_unknown_resource_demand",
		Message:  fmt.Sprintf("scenario %s references unknown resource demand %s", scenario.ID, demandID),
		Severity: "error",
		Target:   Target{Kind: "resource_demand", ID: demandID},
	}, false
}

func applyScenarioDependencyStatus(ws *domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (Diagnostic, bool) {
	dependencyID := strings.TrimSuffix(strings.TrimPrefix(change.Path, "dependencies."), ".status")
	status, ok := change.Value.(string)
	if dependencyID == "" || !ok || !domain.ValidDependencyStatus(status) {
		return Diagnostic{
			Code:     "invalid_scenario_change_value",
			Message:  fmt.Sprintf("scenario %s dependency status change for %s must be a valid dependency status", scenario.ID, dependencyID),
			Severity: "error",
			Target:   Target{Kind: "dependency", ID: dependencyID},
		}, false
	}
	for i := range ws.Dependencies {
		if ws.Dependencies[i].ID != dependencyID {
			continue
		}
		ws.Dependencies[i].Status = status
		return Diagnostic{}, true
	}
	return Diagnostic{
		Code:     "scenario_unknown_dependency",
		Message:  fmt.Sprintf("scenario %s references unknown dependency %s", scenario.ID, dependencyID),
		Severity: "error",
		Target:   Target{Kind: "dependency", ID: dependencyID},
	}, false
}

func unsupportedScenarioApplyChange(scenario domain.Scenario, change domain.ScenarioChange) Diagnostic {
	return Diagnostic{
		Code:     "unsupported_scenario_apply_change",
		Message:  fmt.Sprintf("scenario %s change %s %s cannot be applied by this slice", scenario.ID, change.Op, change.Path),
		Severity: "error",
		Target:   Target{Kind: "scenario", ID: scenario.ID},
	}
}

func applyScenarioAvailabilityException(ws *domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (Diagnostic, bool) {
	resourceID, exception, ok := scenarioAvailabilityException(change.Value)
	if !ok {
		return Diagnostic{
			Code:     "invalid_scenario_change_value",
			Message:  fmt.Sprintf("scenario %s availability exception change has invalid value shape", scenario.ID),
			Severity: "error",
			Target:   Target{Kind: "scenario", ID: scenario.ID},
		}, false
	}
	if !workspaceHasResource(*ws, resourceID) {
		return Diagnostic{
			Code:     "scenario_unknown_resource",
			Message:  fmt.Sprintf("scenario %s references unknown resource %s", scenario.ID, resourceID),
			Severity: "error",
			Target:   Target{Kind: "resource", ID: resourceID},
		}, false
	}
	addAvailabilityException(ws, resourceID, exception)
	return Diagnostic{}, true
}

func applyScenarioDemandAmount(ws *domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange, field string) (Diagnostic, bool) {
	demandID := strings.TrimSuffix(strings.TrimPrefix(change.Path, "resource_demands."), "."+field)
	if demandID == "" {
		return Diagnostic{
			Code:     "invalid_scenario_change_path",
			Message:  fmt.Sprintf("scenario %s %s change has invalid path %s", scenario.ID, field, change.Path),
			Severity: "error",
			Target:   Target{Kind: "scenario", ID: scenario.ID},
		}, false
	}
	amount, ok := scenarioNumericAmount(change.Value)
	if !ok || !validAmount(amount) {
		return Diagnostic{
			Code:     "invalid_scenario_change_value",
			Message:  fmt.Sprintf("scenario %s %s change for %s must be a finite non-negative number", scenario.ID, field, demandID),
			Severity: "error",
			Target:   Target{Kind: "resource_demand", ID: demandID},
		}, false
	}
	for i := range ws.ResourceDemands {
		if ws.ResourceDemands[i].ID != demandID {
			continue
		}
		switch field {
		case "remaining_amount":
			ws.ResourceDemands[i].RemainingAmount = domain.Amount(amount)
		case "planned_amount":
			ws.ResourceDemands[i].PlannedAmount = amount
		}
		return Diagnostic{}, true
	}
	return Diagnostic{
		Code:     "scenario_unknown_resource_demand",
		Message:  fmt.Sprintf("scenario %s references unknown resource demand %s", scenario.ID, demandID),
		Severity: "error",
		Target:   Target{Kind: "resource_demand", ID: demandID},
	}, false
}

func applyScenarioDemandResourceRef(ws *domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (Diagnostic, bool) {
	demandID := strings.TrimSuffix(strings.TrimPrefix(change.Path, "resource_demands."), ".resource_ref")
	if demandID == "" {
		return Diagnostic{
			Code:     "invalid_scenario_change_path",
			Message:  fmt.Sprintf("scenario %s resource_ref change has invalid path %s", scenario.ID, change.Path),
			Severity: "error",
			Target:   Target{Kind: "scenario", ID: scenario.ID},
		}, false
	}
	ref, ok := scenarioResourceRef(change.Value)
	if !ok {
		return Diagnostic{
			Code:     "invalid_scenario_change_value",
			Message:  fmt.Sprintf("scenario %s resource_ref change for %s must contain a resource id", scenario.ID, demandID),
			Severity: "error",
			Target:   Target{Kind: "resource_demand", ID: demandID},
		}, false
	}
	if !workspaceHasResource(*ws, ref.ID) {
		return Diagnostic{
			Code:     "scenario_unknown_resource",
			Message:  fmt.Sprintf("scenario %s references unknown resource %s", scenario.ID, ref.ID),
			Severity: "error",
			Target:   Target{Kind: "resource", ID: ref.ID},
		}, false
	}
	for i := range ws.ResourceDemands {
		if ws.ResourceDemands[i].ID != demandID {
			continue
		}
		ws.ResourceDemands[i].ResourceRef = ref
		ws.ResourceDemands[i].ResourcePoolRef = domain.Ref{}
		return Diagnostic{}, true
	}
	return Diagnostic{
		Code:     "scenario_unknown_resource_demand",
		Message:  fmt.Sprintf("scenario %s references unknown resource demand %s", scenario.ID, demandID),
		Severity: "error",
		Target:   Target{Kind: "resource_demand", ID: demandID},
	}, false
}

func applyScenarioCapacityAmount(ws *domain.Workspace, scenario domain.Scenario, change domain.ScenarioChange) (Diagnostic, bool) {
	capacityID := strings.TrimSuffix(strings.TrimPrefix(change.Path, "capacities."), ".amount")
	if capacityID == "" {
		return Diagnostic{
			Code:     "invalid_scenario_change_path",
			Message:  fmt.Sprintf("scenario %s capacity amount change has invalid path %s", scenario.ID, change.Path),
			Severity: "error",
			Target:   Target{Kind: "scenario", ID: scenario.ID},
		}, false
	}
	amount, ok := scenarioNumericAmount(change.Value)
	if !ok || amount < 0 {
		return Diagnostic{
			Code:     "invalid_scenario_change_value",
			Message:  fmt.Sprintf("scenario %s capacity amount change for %s must be a non-negative number", scenario.ID, capacityID),
			Severity: "error",
			Target:   Target{Kind: "capacity", ID: capacityID},
		}, false
	}
	for i := range ws.Capacities {
		if ws.Capacities[i].ID != capacityID {
			continue
		}
		ws.Capacities[i].Amount = amount
		return Diagnostic{}, true
	}
	return Diagnostic{
		Code:     "scenario_unknown_capacity",
		Message:  fmt.Sprintf("scenario %s references unknown capacity %s", scenario.ID, capacityID),
		Severity: "error",
		Target:   Target{Kind: "capacity", ID: capacityID},
	}, false
}

func scenarioAvailabilityException(value any) (string, domain.AvailabilityException, bool) {
	valueMap, ok := value.(map[string]any)
	if !ok {
		return "", domain.AvailabilityException{}, false
	}
	resourceRef, ok := valueMap["resource_ref"].(map[string]any)
	if !ok {
		return "", domain.AvailabilityException{}, false
	}
	resourceID, ok := resourceRef["id"].(string)
	if !ok || resourceID == "" {
		return "", domain.AvailabilityException{}, false
	}
	date, ok := valueMap["date"].(string)
	if !ok || date == "" {
		return "", domain.AvailabilityException{}, false
	}
	exceptionType, ok := valueMap["type"].(string)
	if !ok || exceptionType == "" {
		return "", domain.AvailabilityException{}, false
	}
	reason, _ := valueMap["reason"].(string)
	return resourceID, domain.AvailabilityException{
		Date:   date,
		Type:   exceptionType,
		Reason: reason,
	}, true
}

func scenarioResourceRef(value any) (domain.Ref, bool) {
	valueMap, ok := value.(map[string]any)
	if !ok {
		return domain.Ref{}, false
	}
	id, ok := valueMap["id"].(string)
	if !ok || id == "" {
		return domain.Ref{}, false
	}
	kind, _ := valueMap["kind"].(string)
	if kind == "" {
		kind = "resource"
	}
	if kind != "resource" {
		return domain.Ref{}, false
	}
	return domain.Ref{Kind: "resource", ID: id}, true
}

func addAvailabilityException(ws *domain.Workspace, resourceID string, exception domain.AvailabilityException) {
	for i := range ws.Availabilities {
		if ws.Availabilities[i].ResourceRef.ID != resourceID {
			continue
		}
		ws.Availabilities[i].Exceptions = append(ws.Availabilities[i].Exceptions, exception)
		return
	}
	ws.Availabilities = append(ws.Availabilities, domain.Availability{
		ID:          "availability." + slugID(resourceID) + ".scenario-overlay",
		ResourceRef: domain.Ref{Kind: "resource", ID: resourceID},
		Timezone:    ws.Project.Timezone,
		Exceptions:  []domain.AvailabilityException{exception},
	})
}

func isSetOperation(op string) bool {
	return op == "set" || op == "replace"
}

func scenarioNumericAmount(value any) (float64, bool) {
	switch v := value.(type) {
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case string:
		parsed, err := strconv.ParseFloat(v, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func workspaceHasResource(ws domain.Workspace, resourceID string) bool {
	for _, resource := range ws.Resources {
		if resource.ID == resourceID {
			return true
		}
	}
	return false
}

func cloneWorkspace(ws domain.Workspace) domain.Workspace {
	cloned := ws
	cloned.Actors = append([]domain.Actor(nil), ws.Actors...)
	cloned.Resources = append([]domain.Resource(nil), ws.Resources...)
	cloned.ResourcePools = append([]domain.ResourcePool(nil), ws.ResourcePools...)
	cloned.Tasks = append([]domain.Task(nil), ws.Tasks...)
	cloned.ResourceDemands = append([]domain.ResourceDemand(nil), ws.ResourceDemands...)
	cloned.Capacities = append([]domain.Capacity(nil), ws.Capacities...)
	cloned.Availabilities = cloneAvailabilities(ws.Availabilities)
	cloned.Baselines = append([]domain.Baseline(nil), ws.Baselines...)
	cloned.Calibrations = append([]domain.Calibration(nil), ws.Calibrations...)
	cloned.Actuals = append([]domain.Actual(nil), ws.Actuals...)
	cloned.Evidence = append([]domain.Evidence(nil), ws.Evidence...)
	cloned.Proposals = append([]domain.Proposal(nil), ws.Proposals...)
	cloned.Scenarios = append([]domain.Scenario(nil), ws.Scenarios...)
	cloned.AuditRecords = append([]domain.AuditRecord(nil), ws.AuditRecords...)
	cloned.CheckedFiles = append([]string(nil), ws.CheckedFiles...)
	return cloned
}

func cloneAvailabilities(availabilities []domain.Availability) []domain.Availability {
	cloned := make([]domain.Availability, len(availabilities))
	for i, availability := range availabilities {
		cloned[i] = availability
		cloned[i].Windows = append([]domain.AvailabilityWindow(nil), availability.Windows...)
		cloned[i].Exceptions = append([]domain.AvailabilityException(nil), availability.Exceptions...)
	}
	return cloned
}
