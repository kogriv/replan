package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/kogriv/replan/internal/app"
	"github.com/kogriv/replan/internal/domain"
)

func runEstimate(args []string, stdout, stderr *os.File) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "missing estimate subcommand")
		printUsage(stderr)
		return exitInvalidUsage
	}
	switch args[0] {
	case "calibrate":
		return runEstimateCalibrate(args[1:], stdout, stderr)
	case "list":
		return runEstimateList(args[1:], stdout, stderr)
	case "show":
		return runEstimateShow(args[1:], stdout, stderr)
	case "apply":
		return runEstimateApply(args[1:], stdout, stderr)
	case "backtest":
		return runEstimateBacktest(args[1:], stdout, stderr)
	case "-h", "--help":
		printUsage(stdout)
		return exitSuccess
	default:
		fmt.Fprintf(stderr, "unknown estimate subcommand: %s\n", args[0])
		return exitInvalidUsage
	}
}

func runEstimateCalibrate(args []string, stdout, stderr *os.File) int {
	fs := newCLIFlagSet("estimate calibrate")
	projectPath := fs.String("project", ".", "path to RePlan project")
	fs.StringVar(projectPath, "p", ".", "path to RePlan project")
	format := fs.String("format", "json", "output format: json or markdown")
	var baselines, resources, exclusions repeatedStringFlag
	fs.Var(&baselines, "baseline", "repeatable source baseline id; required unless --all-baselines")
	allBaselines := fs.Bool("all-baselines", false, "use every verified baseline with estimates")
	prior := fs.Float64("prior", 0, "starting factor supplied by a person")
	priorSource := fs.String("source", "", "cited source for --prior")
	fs.Var(&resources, "resource", "required repeatable resource id; multiple resources form one split group")
	fs.Var(&exclusions, "exclude", "optional repeatable task-id=reason exclusion")
	unit := fs.String("unit", "", "required calibration unit")
	tag := fs.String("tag", "", "optional task tag scope")
	since := fs.String("since", "", "optional earliest actual start date (YYYY-MM-DD)")
	includeReviewReady := fs.Bool("include-review-ready", false, "include review-ready tasks in the clean sample")
	bySize := fs.Bool("by-size", false, "apply a factor per estimate-size band")
	id := fs.String("id", "", "required calibration id")
	name := fs.String("name", "", "required calibration name")
	approvedBy := fs.String("approved-by", "", "required human approving actor id")
	occurredAt := fs.String("occurred-at", "", "optional RFC3339 approval time; defaults to now")
	writeFlags := addCanonicalWriteFlags(fs)
	lock, code, done := parsePlanningFlags(fs, args, stdout, stderr)
	if done {
		return code
	}
	defer lock.close()
	var priorValue *float64
	fs.Visit(func(item *flag.Flag) {
		if item.Name == "prior" {
			priorValue = prior
		}
	})
	*format = strings.ToLower(*format)
	if *format != "json" && *format != "markdown" {
		return printTaskFormatError("estimate calibrate", *projectPath, stdout, stderr)
	}
	excluded, parseErr := parseCalibrationExclusions(exclusions)
	if parseErr != nil {
		fmt.Fprintln(stderr, parseErr)
		return exitInvalidUsage
	}
	dryRun, code, done := requireCanonicalWriteChoice("estimate calibrate", *projectPath, *format, writeFlags, stdout, stderr)
	if done {
		return code
	}
	result, err := app.NewCalibrationService(newStore(*projectPath)).Calibrate(context.Background(), app.CalibrationCalibrateRequest{
		BaselineIDs: baselines, AllBaselines: *allBaselines, Prior: priorValue, PriorSource: *priorSource, ResourceIDs: resources, Unit: *unit, Tag: *tag, Since: *since, IncludeReviewReady: *includeReviewReady, Exclusions: excluded,
		ID: *id, Name: *name, ApprovedBy: *approvedBy, OccurredAt: *occurredAt, DryRun: dryRun, BySize: *bySize,
	})
	env := envelope{OK: err == nil && len(result.Errors) == 0, Command: "estimate calibrate", ProjectPath: *projectPath, Result: result, Warnings: result.Warnings, Errors: result.Errors}
	if *format == "markdown" && err == nil {
		writeCalibrationMarkdown(stdout, result.Calibration)
		return exitSuccess
	}
	return printScenarioEnvelope(stdout, stderr, *format, env, err)
}

func runEstimateList(args []string, stdout, stderr *os.File) int {
	fs := newCLIFlagSet("estimate list")
	projectPath, format := addProjectFormatFlags(fs, "json")
	lock, code, done := parsePlanningFlags(fs, args, stdout, stderr)
	if done {
		return code
	}
	defer lock.close()
	result, err := app.NewCalibrationService(newStore(*projectPath)).List(context.Background())
	if (strings.EqualFold(*format, "markdown") || strings.EqualFold(*format, "text")) && err == nil {
		fmt.Fprintln(stdout, "# Estimate Calibrations")
		for _, row := range result.Calibrations {
			method := ""
			if row.Method != "" {
				method = ", method " + row.Method
			}
			fmt.Fprintf(stdout, "- `%s`: factor %.6g, %d tasks, %s%s (%s)\n", row.ID, row.Factor, row.Count, row.Unit, method, row.SealStatus)
			if row.PriorSource != "" {
				fmt.Fprintf(stdout, "  - Source: %s\n", row.PriorSource)
			}
			if row.Since != "" {
				fmt.Fprintf(stdout, "  - Since: %s\n", row.Since)
			}
			if row.ReviewReadyCount > 0 {
				fmt.Fprintf(stdout, "  - Includes %d review-ready tasks\n", row.ReviewReadyCount)
			}
			if row.Method == "size_bands" {
				for _, band := range row.SizeBands {
					label := "above 4"
					if band.UpTo != nil {
						label = fmt.Sprintf("up to %.6g", *band.UpTo)
					}
					if band.Factor != nil {
						fmt.Fprintf(stdout, "  - %s: %d tasks, median %.6g, applied factor %.6g (%s)\n", label, band.Count, band.Median, *band.Factor, band.FactorSource)
					} else {
						fmt.Fprintf(stdout, "  - %s: %d tasks, median %.6g, missing factor\n", label, band.Count, band.Median)
					}
				}
			}
		}
		return exitSuccess
	}
	env := envelope{OK: err == nil, Command: "estimate list", ProjectPath: *projectPath, Result: result, Warnings: result.Warnings, Errors: result.Errors}
	return printScenarioEnvelope(stdout, stderr, *format, env, err)
}

func runEstimateShow(args []string, stdout, stderr *os.File) int {
	fs := newCLIFlagSet("estimate show")
	setCommandUsage(fs, "replan estimate show --project <path> <id> [flags]")
	projectPath, format := addProjectFormatFlags(fs, "json")
	leadingID, filteredArgs := splitSinglePositional(args, fs)
	lock, code, done := parsePlanningFlags(fs, filteredArgs, stdout, stderr)
	if done {
		return code
	}
	defer lock.close()
	id, code, done := requireSinglePositional(fs, leadingID, "estimate show", "<id>", *projectPath, *format, true, stdout, stderr)
	if done {
		return code
	}
	result, err := app.NewCalibrationService(newStore(*projectPath)).Show(context.Background(), id)
	if (strings.EqualFold(*format, "markdown") || strings.EqualFold(*format, "text")) && err == nil {
		writeCalibrationMarkdown(stdout, result.Calibration)
		return exitSuccess
	}
	env := envelope{OK: err == nil, Command: "estimate show", ProjectPath: *projectPath, Result: result, Warnings: result.Warnings, Errors: result.Errors}
	return printScenarioEnvelope(stdout, stderr, *format, env, err)
}

func runEstimateApply(args []string, stdout, stderr *os.File) int {
	fs := newCLIFlagSet("estimate apply")
	projectPath := fs.String("project", ".", "path to RePlan project")
	fs.StringVar(projectPath, "p", ".", "path to RePlan project")
	format := fs.String("format", "json", "output format: json or markdown")
	calibrationID := fs.String("calibration", "", "required calibration id")
	scenarioID := fs.String("scenario-id", "", "required new scenario id")
	actorID := fs.String("actor", "", "required actor id")
	occurredAt := fs.String("occurred-at", "", "optional RFC3339 creation time; defaults to now")
	writeFlags := addCanonicalWriteFlags(fs)
	lock, code, done := parsePlanningFlags(fs, args, stdout, stderr)
	if done {
		return code
	}
	defer lock.close()
	dryRun, code, done := requireCanonicalWriteChoice("estimate apply", *projectPath, *format, writeFlags, stdout, stderr)
	if done {
		return code
	}
	result, err := app.NewCalibrationService(newStore(*projectPath)).Apply(context.Background(), app.CalibrationApplyRequest{CalibrationID: *calibrationID, ScenarioID: *scenarioID, ActorID: *actorID, OccurredAt: *occurredAt, DryRun: dryRun})
	env := envelope{OK: err == nil, Command: "estimate apply", ProjectPath: *projectPath, Result: result, Warnings: result.Warnings, Errors: result.Errors}
	if strings.EqualFold(*format, "markdown") && err == nil {
		fmt.Fprintf(stdout, "# Calibration scenario `%s`\n\n- Calibration: `%s`\n- Changes: %d\n- Applied: %t\n\n", result.Scenario.ID, result.CalibrationID, len(result.Scenario.Changes), result.Applied)
		fmt.Fprintln(stdout, "## Skipped demands")
		if len(result.Skipped) == 0 {
			fmt.Fprintln(stdout, "No demands skipped.")
		}
		for _, skip := range result.Skipped {
			fmt.Fprintf(stdout, "- `%s`: %s\n", skip.DemandID, skip.Reason)
		}
		return exitSuccess
	}
	return printScenarioEnvelope(stdout, stderr, *format, env, err)
}

func runEstimateBacktest(args []string, stdout, stderr *os.File) int {
	fs := newCLIFlagSet("estimate backtest")
	projectPath := fs.String("project", ".", "path to RePlan project")
	fs.StringVar(projectPath, "p", ".", "path to RePlan project")
	format := fs.String("format", "json", "output format: json or markdown")
	var baselines, resources, exclusions, cuts repeatedStringFlag
	fs.Var(&baselines, "baseline", "repeatable source baseline id; required unless --all-baselines")
	allBaselines := fs.Bool("all-baselines", false, "use every verified baseline with estimates")
	fs.Var(&resources, "resource", "required repeatable resource id; multiple resources form one split group")
	fs.Var(&exclusions, "exclude", "optional repeatable task-id=reason exclusion")
	fs.Var(&cuts, "cut", "optional repeatable cut date (YYYY-MM-DD); the default is one ISO-week cut")
	unit := fs.String("unit", "", "required calibration unit")
	tag := fs.String("tag", "", "optional task tag scope")
	since := fs.String("since", "", "optional earliest actual start date (YYYY-MM-DD)")
	includeReviewReady := fs.Bool("include-review-ready", false, "include review-ready tasks in the clean sample")
	lock, code, done := parsePlanningFlags(fs, args, stdout, stderr)
	if done {
		return code
	}
	defer lock.close()
	*format = strings.ToLower(*format)
	if *format != "json" && *format != "markdown" {
		return printTaskFormatError("estimate backtest", *projectPath, stdout, stderr)
	}
	excluded, parseErr := parseCalibrationExclusions(exclusions)
	if parseErr != nil {
		fmt.Fprintln(stderr, parseErr)
		return exitInvalidUsage
	}
	result, err := app.NewCalibrationService(newStore(*projectPath)).Backtest(context.Background(), app.CalibrationBacktestRequest{
		BaselineIDs: baselines, AllBaselines: *allBaselines, ResourceIDs: resources, Unit: *unit, Tag: *tag,
		Since: *since, IncludeReviewReady: *includeReviewReady, Exclusions: excluded, Cuts: cuts,
	})
	env := envelope{OK: err == nil && len(result.Errors) == 0, Command: "estimate backtest", ProjectPath: *projectPath, Result: result, Warnings: result.Warnings, Errors: result.Errors}
	if *format == "markdown" && err == nil {
		writeBacktestMarkdown(stdout, result)
		return exitSuccess
	}
	return printScenarioEnvelope(stdout, stderr, *format, env, err)
}

func writeBacktestMarkdown(out *os.File, result app.CalibrationBacktestResult) {
	fmt.Fprintf(out, "# Calibration backtest\n\n- Protocol: `%s`\n- Minimum sample: %d\n- Eligible tasks: %d\n- Unit: `%s`\n- Resources: `%s`\n", result.Protocol, result.MinimumSample, result.EligibleCount, result.Unit, strings.Join(result.Resources, "`, `"))
	if result.Since != "" {
		fmt.Fprintf(out, "- Since: %s\n", result.Since)
	}
	fmt.Fprintln(out, "\nFor each cut, the factor is the median actual/baseline ratio of clean tasks finished before the cut, counting only consumption dated before the cut. The next window holds tasks finished on or after the cut and before the next cut. A weekly series ends each window seven days later. The raw estimate is the baseline amount. The calibrated estimate is that amount times the factor. Error is estimate minus actual: a positive bias means the estimate is high.")
	for _, window := range result.Windows {
		fmt.Fprintf(out, "\n## Cut %s\n\n", window.Cut)
		if window.State != "scored" {
			fmt.Fprintf(out, "- Skipped: %s\n- Training tasks: %d\n", window.SkipReason, window.TrainingCount)
			continue
		}
		until := window.Until
		if until == "" {
			until = "open"
		}
		tasks := "tasks"
		if len(window.Tasks) == 1 {
			tasks = "task"
		}
		fmt.Fprintf(out, "- Training: %d tasks, factor %.6g, total ratio %.6g\n- Window: until %s, %d %s\n", window.TrainingCount, window.Factor, window.TrainingTotalRatio, until, len(window.Tasks), tasks)
		writeBacktestScore(out, "Raw", window.Raw)
		writeBacktestScore(out, "Calibrated", window.Calibrated)
	}
	fmt.Fprintln(out, "\n## Pooled scored tasks")
	fmt.Fprintf(out, "\n- Count: %d\n", result.Pooled.Count)
	writeBacktestScore(out, "Raw", result.Pooled.Raw)
	writeBacktestScore(out, "Calibrated", result.Pooled.Calibrated)
}

func writeBacktestScore(out *os.File, label string, score app.CalibrationBacktestScore) {
	fmt.Fprintf(out, "- %s: mean absolute error %.6g, median absolute error %.6g, bias %.6g, total ratio %.6g\n", label, score.MeanAbsoluteError, score.MedianAbsoluteError, score.Bias, score.TotalRatio)
}

func parseCalibrationExclusions(values []string) (map[string]string, error) {
	result := map[string]string{}
	for _, value := range values {
		taskID, reason, ok := strings.Cut(value, "=")
		if !ok || strings.TrimSpace(taskID) == "" || strings.TrimSpace(reason) == "" {
			return nil, fmt.Errorf("--exclude must use task-id=reason")
		}
		result[taskID] = reason
	}
	return result, nil
}

func writeCalibrationMarkdown(out *os.File, calibration domain.Calibration) {
	fmt.Fprintf(out, "# %s\n\n", calibration.Name)
	fmt.Fprintf(out, "- ID: `%s`\n- Factor: %.6g\n- Total ratio: %.6g\n- P25 / P75: %.6g / %.6g\n- Count: %d\n- Unit: `%s`\n- Resources: `%s`\n", calibration.ID, calibration.Result.Factor, calibration.Result.TotalRatio, calibration.Result.P25, calibration.Result.P75, calibration.Result.Count, calibration.Scope.Unit, strings.Join(calibration.Scope.Resources, "`, `"))
	if len(calibration.Scope.RequireMeasurement) == 0 {
		fmt.Fprintln(out, "- Require measurement: none")
	} else {
		fmt.Fprintf(out, "- Require measurement: `%s`\n", strings.Join(calibration.Scope.RequireMeasurement, "`, `"))
	}
	if calibration.Result.Method != "" {
		fmt.Fprintf(out, "- Method: `%s`\n", calibration.Result.Method)
	}
	if calibration.Result.PriorSource != "" {
		fmt.Fprintf(out, "- Source: %s\n", calibration.Result.PriorSource)
	}
	if calibration.Scope.Since != "" {
		fmt.Fprintf(out, "- Since: `%s`\n", calibration.Scope.Since)
	}
	if calibration.Result.ReviewReadyCount > 0 {
		fmt.Fprintf(out, "- Includes %d review-ready tasks\n", calibration.Result.ReviewReadyCount)
	}
	fmt.Fprintln(out)
	if len(calibration.Result.SizeBands) > 0 {
		fmt.Fprintln(out, "## Size bands")
	}
	for _, band := range calibration.Result.SizeBands {
		label := "above 4"
		if band.UpTo != nil {
			label = fmt.Sprintf("up to %.6g", *band.UpTo)
		}
		if band.Factor != nil {
			fmt.Fprintf(out, "- %s: %d tasks, median %.6g, applied factor %.6g (%s)\n", label, band.Count, band.Median, *band.Factor, band.FactorSource)
		} else {
			fmt.Fprintf(out, "- %s: %d tasks, median %.6g\n", label, band.Count, band.Median)
		}
	}
	if len(calibration.Sample.Excluded) > 0 {
		fmt.Fprintln(out, "\n## Excluded")
		for _, exclusion := range calibration.Sample.Excluded {
			fmt.Fprintf(out, "- `%s`: %s\n", exclusion.Task, exclusion.Reason)
		}
	}
}
