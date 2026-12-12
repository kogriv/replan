package app

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/kogriv/replan/internal/domain"
)

const CalibrationBacktestProtocol = "expanding_window_v1"

type CalibrationBacktestRequest struct {
	BaselineIDs        []string
	AllBaselines       bool
	ResourceIDs        []string
	Unit               string
	Tag                string
	Since              string
	IncludeReviewReady bool
	Exclusions         map[string]string
	Cuts               []string
}

type CalibrationBacktestScore struct {
	Count               int     `json:"count"`
	MeanAbsoluteError   float64 `json:"mean_absolute_error"`
	MedianAbsoluteError float64 `json:"median_absolute_error"`
	Bias                float64 `json:"bias"`
	TotalRatio          float64 `json:"total_ratio"`
}

type CalibrationBacktestWindow struct {
	Cut                string                   `json:"cut"`
	Until              string                   `json:"until,omitempty"`
	State              string                   `json:"state"`
	SkipReason         string                   `json:"skip_reason,omitempty"`
	TrainingCount      int                      `json:"training_count"`
	Factor             float64                  `json:"factor,omitempty"`
	TrainingTotalRatio float64                  `json:"training_total_ratio,omitempty"`
	Tasks              []string                 `json:"tasks,omitempty"`
	Raw                CalibrationBacktestScore `json:"raw"`
	Calibrated         CalibrationBacktestScore `json:"calibrated"`
}

type CalibrationBacktestResult struct {
	Protocol      string                        `json:"protocol"`
	MinimumSample int                           `json:"minimum_sample"`
	Unit          string                        `json:"unit"`
	Resources     []string                      `json:"resources"`
	Since         string                        `json:"since,omitempty"`
	Tag           string                        `json:"tag,omitempty"`
	EligibleCount int                           `json:"eligible_count"`
	Windows       []CalibrationBacktestWindow   `json:"windows"`
	Pooled        CalibrationBacktestPooled     `json:"pooled"`
	Excluded      []domain.CalibrationExclusion `json:"excluded"`
	Warnings      []Diagnostic                  `json:"warnings"`
	Errors        []Diagnostic                  `json:"errors"`
}

type CalibrationBacktestPooled struct {
	Count      int                      `json:"count"`
	Raw        CalibrationBacktestScore `json:"raw"`
	Calibrated CalibrationBacktestScore `json:"calibrated"`
}

type datedObservation struct {
	calibrationObservation
	finish string
}

func (s CalibrationService) Backtest(ctx context.Context, req CalibrationBacktestRequest) (CalibrationBacktestResult, error) {
	ws, loadDiags := loadPlanningWorkspace(ctx, s.loader)
	result := CalibrationBacktestResult{
		Protocol: CalibrationBacktestProtocol, MinimumSample: CalibrationMinimumSample,
		Unit: req.Unit, Resources: uniqueSorted(req.ResourceIDs), Since: req.Since, Tag: req.Tag,
		Windows: []CalibrationBacktestWindow{}, Excluded: []domain.CalibrationExclusion{},
		Warnings: []Diagnostic{}, Errors: []Diagnostic{},
	}
	appendLoadDiagnostics(&result.Warnings, &result.Errors, loadDiags)
	if len(result.Errors) > 0 {
		return result, ErrValidationFailed
	}
	baselines := validateBacktestRequest(&result.Errors, ws, req)
	if len(result.Errors) > 0 {
		return result, ErrValidationFailed
	}
	scored := scoreCalibrationBacktest(ws, baselines, domain.CalibrationScope{
		Resources: result.Resources, Unit: req.Unit, Tag: req.Tag, Since: req.Since, IncludeReviewReady: req.IncludeReviewReady,
	}, req.Exclusions, req.Cuts, len(req.Cuts) == 0)
	scored.Warnings = append(result.Warnings, scored.Warnings...)
	scored.Errors = result.Errors
	return scored, nil
}

func validateBacktestRequest(errors *[]Diagnostic, ws domain.Workspace, req CalibrationBacktestRequest) []domain.Baseline {
	add := func(code, message, kind, id string) {
		*errors = append(*errors, Diagnostic{Code: code, Message: message, Severity: "error", Target: Target{Kind: kind, ID: id}})
	}
	if len(req.BaselineIDs) == 0 && !req.AllBaselines {
		add("missing_baseline_id", "at least one baseline is required", "baseline", "")
	}
	if req.AllBaselines && len(req.BaselineIDs) > 0 {
		add("calibration_baseline_flags_conflict", "--all-baselines cannot be combined with --baseline", "calibration", "")
	}
	if len(req.ResourceIDs) == 0 {
		add("missing_calibration_resource", "at least one resource is required", "calibration", "")
	}
	if req.Unit == "" {
		add("missing_calibration_unit", "calibration unit is required", "calibration", "")
	}
	if req.Since != "" {
		if _, err := time.Parse(calendarDateLayout, req.Since); err != nil {
			add("invalid_since", fmt.Sprintf("since %q must be YYYY-MM-DD", req.Since), "calibration", "")
		} else if ws.Project.DefaultStatusDate != "" && req.Since > ws.Project.DefaultStatusDate {
			add("invalid_since", fmt.Sprintf("since %s is after project status date %s", req.Since, ws.Project.DefaultStatusDate), "calibration", "")
		}
	}
	resourceSet := map[string]bool{}
	for _, resource := range ws.Resources {
		resourceSet[resource.ID] = true
	}
	for _, id := range req.ResourceIDs {
		if !resourceSet[id] {
			add("resource_not_found", fmt.Sprintf("resource %s not found", id), "resource", id)
		}
	}
	previous := ""
	for _, cut := range req.Cuts {
		if _, err := time.Parse(calendarDateLayout, cut); err != nil {
			add("invalid_backtest_cut", fmt.Sprintf("cut %q must be YYYY-MM-DD", cut), "calibration", cut)
			continue
		}
		if previous != "" && cut <= previous {
			add("invalid_backtest_cut", "cuts must be strictly increasing dates", "calibration", cut)
		}
		previous = cut
	}
	return resolveEstimateBaselines(ws, req.BaselineIDs, req.AllBaselines, errors)
}

func scoreCalibrationBacktest(ws domain.Workspace, baselines []domain.Baseline, scope domain.CalibrationScope, explicit map[string]string, cuts []string, weekly bool) CalibrationBacktestResult {
	result := CalibrationBacktestResult{
		Protocol: CalibrationBacktestProtocol, MinimumSample: CalibrationMinimumSample,
		Unit: scope.Unit, Resources: append([]string(nil), scope.Resources...), Since: scope.Since, Tag: scope.Tag,
		Windows: []CalibrationBacktestWindow{}, Excluded: []domain.CalibrationExclusion{},
		Warnings: []Diagnostic{}, Errors: []Diagnostic{},
	}
	observations, excluded := calibrationObservations(ws, baselines, scope, explicit)
	result.Excluded = excluded
	dated, finishUnknown := datedBacktestObservations(ws, baselines, scope, observations)
	result.Excluded = append(result.Excluded, finishUnknown...)
	sort.Slice(result.Excluded, func(i, j int) bool { return result.Excluded[i].Task < result.Excluded[j].Task })
	result.EligibleCount = len(dated)
	if weekly {
		finishes := make([]string, 0, len(dated))
		for _, observation := range dated {
			finishes = append(finishes, observation.finish)
		}
		cuts = weeklyBacktestCuts(finishes)
	}
	var pooledEstimates, pooledCalibrated, pooledActuals []float64
	for i, cut := range cuts {
		until := ""
		if i+1 < len(cuts) {
			until = cuts[i+1]
		} else if weekly {
			until = addCalendarDays(cut, 7)
		}
		window := scoreBacktestWindow(ws, scope, dated, cut, until)
		if window.State == "scored" {
			for _, taskID := range window.Tasks {
				observation := datedByID(dated, taskID)
				pooledEstimates = append(pooledEstimates, observation.baseline)
				pooledCalibrated = append(pooledCalibrated, roundEstimate(observation.baseline*window.Factor))
				pooledActuals = append(pooledActuals, observation.actual)
			}
		}
		result.Windows = append(result.Windows, window)
	}
	result.Pooled.Count = len(pooledActuals)
	result.Pooled.Raw = scoreBacktestAmounts(pooledEstimates, pooledActuals)
	result.Pooled.Calibrated = scoreBacktestAmounts(pooledCalibrated, pooledActuals)
	return result
}

func datedBacktestObservations(ws domain.Workspace, baselines []domain.Baseline, scope domain.CalibrationScope, observations []calibrationObservation) ([]datedObservation, []domain.CalibrationExclusion) {
	audits := statusAuditsByTask(ws.AuditRecords)
	effective := EffectiveActuals(ws.Actuals)
	demandIDs := map[string][]string{}
	for _, demand := range ws.ResourceDemands {
		demandIDs[demand.TaskRef.ID] = append(demandIDs[demand.TaskRef.ID], demand.ID)
	}
	for _, baseline := range baselines {
		for _, demand := range baseline.IncludedDemands {
			demandIDs[demand.Task] = append(demandIDs[demand.Task], demand.ID)
		}
	}
	var dated []datedObservation
	var unknown []domain.CalibrationExclusion
	for _, observation := range observations {
		window := deriveIndexedTaskActualWindow(ws, observation.taskID, uniqueSorted(demandIDs[observation.taskID]), false, audits, effective)
		if window.Finish == "" {
			unknown = append(unknown, domain.CalibrationExclusion{Task: observation.taskID, Reason: "finish_unknown"})
			continue
		}
		dated = append(dated, datedObservation{calibrationObservation: observation, finish: window.Finish})
	}
	sort.Slice(dated, func(i, j int) bool {
		if dated[i].finish != dated[j].finish {
			return dated[i].finish < dated[j].finish
		}
		return dated[i].taskID < dated[j].taskID
	})
	return dated, unknown
}

func scoreBacktestWindow(ws domain.Workspace, scope domain.CalibrationScope, dated []datedObservation, cut, until string) CalibrationBacktestWindow {
	window := CalibrationBacktestWindow{Cut: cut, Until: until, State: "skipped"}
	demands := map[string]domain.ResourceDemand{}
	for _, demand := range ws.ResourceDemands {
		demands[demand.ID] = demand
	}
	effective := EffectiveActuals(ws.Actuals)
	var ratios []float64
	totalBaseline, totalActual := 0.0, 0.0
	for _, observation := range dated {
		if observation.finish >= cut {
			continue
		}
		amount, recorded, reason := calibrationTaskActualBefore(ws, observation.taskID, scope, demands, effective, cut)
		if reason != "" || !recorded || amount <= 0 {
			continue
		}
		ratios = append(ratios, amount/observation.baseline)
		totalBaseline += observation.baseline
		totalActual += amount
	}
	window.TrainingCount = len(ratios)
	if window.TrainingCount < CalibrationMinimumSample {
		window.SkipReason = "sample_too_small"
		return window
	}
	sort.Float64s(ratios)
	window.Factor = roundEstimate(percentile(ratios, .5))
	if totalBaseline > 0 {
		window.TrainingTotalRatio = roundEstimate(totalActual / totalBaseline)
	}
	var raw, calibrated, actuals []float64
	for _, observation := range dated {
		if observation.finish < cut || (until != "" && observation.finish >= until) {
			continue
		}
		window.Tasks = append(window.Tasks, observation.taskID)
		raw = append(raw, observation.baseline)
		calibrated = append(calibrated, roundEstimate(observation.baseline*window.Factor))
		actuals = append(actuals, observation.actual)
	}
	if len(window.Tasks) == 0 {
		window.SkipReason = "window_empty"
		window.Factor = 0
		window.TrainingTotalRatio = 0
		return window
	}
	window.State = "scored"
	window.Raw = scoreBacktestAmounts(raw, actuals)
	window.Calibrated = scoreBacktestAmounts(calibrated, actuals)
	return window
}

func scoreBacktestAmounts(estimates, actuals []float64) CalibrationBacktestScore {
	score := CalibrationBacktestScore{Count: len(actuals)}
	if len(actuals) == 0 || len(estimates) != len(actuals) {
		return score
	}
	absolute := make([]float64, len(actuals))
	bias, sumEstimate, sumActual := 0.0, 0.0, 0.0
	for i := range actuals {
		difference := estimates[i] - actuals[i]
		absolute[i] = math.Abs(difference)
		bias += difference
		sumEstimate += estimates[i]
		sumActual += actuals[i]
	}
	sort.Float64s(absolute)
	score.MeanAbsoluteError = roundEstimate(meanFloat(absolute))
	score.MedianAbsoluteError = roundEstimate(percentile(absolute, .5))
	score.Bias = roundEstimate(bias / float64(len(actuals)))
	if sumEstimate > 0 {
		score.TotalRatio = roundEstimate(sumActual / sumEstimate)
	}
	return score
}

func meanFloat(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	total := 0.0
	for _, value := range values {
		total += value
	}
	return total / float64(len(values))
}

func datedByID(dated []datedObservation, taskID string) datedObservation {
	for _, observation := range dated {
		if observation.taskID == taskID {
			return observation
		}
	}
	return datedObservation{}
}

func weeklyBacktestCuts(finishes []string) []string {
	if len(finishes) == 0 {
		return nil
	}
	sorted := append([]string(nil), finishes...)
	sort.Strings(sorted)
	start, ok := isoWeekMonday(sorted[0])
	if !ok {
		return nil
	}
	end, ok := isoWeekMonday(sorted[len(sorted)-1])
	if !ok {
		return nil
	}
	var cuts []string
	for cursor := start; cursor <= end; cursor = addCalendarDays(cursor, 7) {
		cuts = append(cuts, cursor)
	}
	return cuts
}

func isoWeekMonday(date string) (string, bool) {
	parsed, err := time.Parse(calendarDateLayout, date)
	if err != nil {
		return "", false
	}
	offset := (int(parsed.Weekday()) + 6) % 7
	return parsed.AddDate(0, 0, -offset).Format(calendarDateLayout), true
}

func addCalendarDays(date string, days int) string {
	parsed, err := time.Parse(calendarDateLayout, date)
	if err != nil {
		return date
	}
	return parsed.AddDate(0, 0, days).Format(calendarDateLayout)
}
