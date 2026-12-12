package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kogriv/replan/internal/app"
	"github.com/kogriv/replan/internal/domain"
	"github.com/kogriv/replan/internal/storage/filestore"
)

func runProject(args []string, stdout, stderr *os.File) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "missing project subcommand")
		printUsage(stderr)
		return exitInvalidUsage
	}
	switch args[0] {
	case "sync-inputs":
		return runSyncInputs(args[1:], stdout, stderr)
	case "format":
		return runProjectFormat(args[1:], stdout, stderr)
	case "migrate":
		return runProjectMigrate(args[1:], stdout, stderr)
	case "recover":
		return runProjectRecover(args[1:], stdout, stderr)
	case "set-status-date":
		return runProjectSetStatusDate(args[1:], stdout, stderr)
	case "set-calibration":
		return runProjectSetCalibration(args[1:], stdout, stderr)
	case "-h", "--help":
		printUsage(stdout)
		return exitSuccess
	default:
		fmt.Fprintf(stderr, "unknown project subcommand: %s\n", args[0])
		printUsage(stderr)
		return exitInvalidUsage
	}
}

type syncInputs struct {
	Tasks         []domain.Task        `json:"tasks"`
	TaskDigest    string               `json:"task_digest"`
	IncludedTasks *[]domain.Ref        `json:"included_tasks,omitempty"`
	Dependencies  *[]domain.Dependency `json:"dependencies,omitempty"`
}

// Caller holds the project lock. An explicit empty list is a valid input.
func readSyncInputs(path string, includePlan bool) (syncInputs, *app.Diagnostic) {
	ws, diagnostics := newStore(path).LoadPlanning(context.Background())
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == "error" {
			return syncInputs{}, &diagnostic
		}
	}
	// init omits included_tasks on an empty current plan (omitempty).
	if ws.CurrentPlan.IncludedTasks == nil && ws.CurrentPlan.ID != "" && len(ws.Tasks) == 0 {
		ws.CurrentPlan.IncludedTasks = []domain.Ref{}
	}
	if ws.Tasks == nil || includePlan && (ws.CurrentPlan.IncludedTasks == nil || ws.Dependencies == nil) {
		return syncInputs{}, &app.Diagnostic{Code: "missing_sync_inputs", Severity: "error", Message: "Required local sync lists are unavailable. Check tasks and, for date push, included_tasks and dependencies."}
	}
	data, err := json.Marshal(ws.Tasks)
	if err != nil {
		return syncInputs{}, &app.Diagnostic{Code: "invalid_sync_inputs", Severity: "error", Message: err.Error()}
	}
	result := syncInputs{Tasks: ws.Tasks, TaskDigest: fmt.Sprintf("%x", sha256.Sum256(data))}
	if includePlan {
		result.IncludedTasks = &ws.CurrentPlan.IncludedTasks
		result.Dependencies = &ws.Dependencies
	}
	return result, nil
}

func runSyncInputs(args []string, stdout, stderr *os.File) int {
	fs := newCLIFlagSet("project sync-inputs")
	path, format := addProjectFormatFlags(fs, "json")
	includePlan := fs.Bool("include-plan", false, "include plan membership and dependencies for date push")
	lock, code, done := parsePlanningFlags(fs, args, stdout, stderr)
	if done {
		return code
	}
	inputs, diagnostic := readSyncInputs(*path, *includePlan)
	lock.close()
	if *format != "json" {
		return printApplyChoiceError(fs.Name(), *path, *format, "unsupported_format", "sync-inputs supports json only", stdout, stderr)
	}
	if diagnostic != nil {
		return printProjectConflict(stdout, stderr, projectWriteIntent{command: fs.Name(), projectPath: *path, format: *format}, diagnostic)
	}
	return printScenarioEnvelope(stdout, stderr, *format, envelope{OK: true, Command: fs.Name(), ProjectPath: *path, Result: inputs}, nil)
}

func runProjectSetCalibration(args []string, stdout, stderr *os.File) int {
	fs := newCLIFlagSet("project set-calibration")
	projectPath, format := addProjectFormatFlags(fs, "json")
	var requireMeasurement repeatedStringFlag
	fs.Var(&requireMeasurement, "require-measurement", "repeatable resource id; replaces the complete require_measurement list")
	clearRequireMeasurement := fs.Bool("clear-require-measurement", false, "remove require_measurement and an empty calibration block")
	reason := fs.String("reason", "", "why the calibration setting changes")
	evidenceID := fs.String("evidence", "", "optional evidence id")
	actorID := fs.String("actor", "", "actor id changing the calibration setting")
	occurredAt := fs.String("occurred-at", "", "RFC3339 occurrence timestamp")
	writeFlags := addCanonicalWriteFlags(fs)
	if code, done := parseCommandFlags(fs, args, stdout, stderr); done {
		return code
	}
	dryRun, lock, code, done := beginCanonicalWrite("project set-calibration", *projectPath, *format, writeFlags, stdout, stderr)
	if done {
		return code
	}
	defer lock.close()
	result, err := app.NewProjectService(newStore(*projectPath)).SetCalibration(context.Background(), app.ProjectSetCalibrationRequest{
		RequireMeasurement: requireMeasurement, ClearRequireMeasurement: *clearRequireMeasurement,
		Reason: *reason, EvidenceID: *evidenceID, ActorID: *actorID, OccurredAt: *occurredAt, DryRun: dryRun,
	})
	lines := []string{
		fmt.Sprintf("- Project: `%s`", result.ProjectID),
		fmt.Sprintf("- Require measurement: `%s` -> `%s`", strings.Join(result.PreviousRequireMeasurement, "`, `"), strings.Join(result.NewRequireMeasurement, "`, `")),
		fmt.Sprintf("- Changed: `%t`", result.Changed),
	}
	for _, warning := range result.Warnings {
		lines = append(lines, fmt.Sprintf("- Warning `%s`: %s", warning.Code, warning.Message))
	}
	return finishLifecycleCommand(stdout, stderr, *format, "project set-calibration", "Project Set Calibration", *projectPath, result.DryRun, result.Applied, result.WrittenFiles, lines, result, result.Warnings, result.Errors, err)
}

func runProjectFormat(args []string, stdout, stderr *os.File) int {
	fs := newCLIFlagSet("project format")
	projectPath, format := addProjectFormatFlags(fs, "text")
	reason := fs.String("reason", "", "why the project YAML is formatted")
	actorID := fs.String("actor", "", "actor id formatting the project")
	writeFlags := addCanonicalWriteFlags(fs)
	if code, done := parseCommandFlags(fs, args, stdout, stderr); done {
		return code
	}
	if *format != "json" && *format != "text" {
		env := envelope{OK: false, Command: "project format", ProjectPath: *projectPath, Result: nil, Warnings: []app.Diagnostic{}, Errors: []app.Diagnostic{{Code: "unsupported_format", Message: "supported formats are json and text", Severity: "error"}}}
		return printScenarioEnvelope(stdout, stderr, "json", env, app.ErrValidationFailed)
	}
	dryRun, lock, code, done := beginCanonicalWrite("project format", *projectPath, *format, writeFlags, stdout, stderr)
	if done {
		return code
	}
	defer lock.close()
	result, err := app.NewProjectService(newStore(*projectPath)).Format(context.Background(), app.ProjectFormatRequest{Reason: *reason, ActorID: *actorID, DryRun: dryRun})
	lines := []string{
		fmt.Sprintf("- Project: `%s`", result.ProjectID),
		fmt.Sprintf("- Changed files: `%d`", result.ChangedFiles),
		fmt.Sprintf("- Changed lines: `%d`", result.ChangedLines),
	}
	for _, file := range result.Files {
		lines = append(lines, fmt.Sprintf("- `%s`: %d changed lines", file.Path, file.ChangedLines))
	}
	return finishLifecycleCommand(stdout, stderr, *format, "project format", "Project Format", *projectPath, result.DryRun, result.Applied, result.WrittenFiles, lines, result, result.Warnings, result.Errors, err)
}

type projectRecoverResult struct {
	DryRun            bool     `json:"dry_run"`
	Applied           bool     `json:"applied"`
	Pending           bool     `json:"pending"`
	Complete          bool     `json:"complete"`
	IncompleteRemoved bool     `json:"incomplete_removed,omitempty"`
	RecoveredFiles    []string `json:"recovered_files"`
}

func runProjectRecover(args []string, stdout, stderr *os.File) int {
	fs := newCLIFlagSet("project recover")
	projectPath, format := addProjectFormatFlags(fs, "json")
	writeFlags := addCanonicalWriteFlags(fs)
	if code, done := parseCommandFlags(fs, args, stdout, stderr); done {
		return code
	}
	dryRun, lock, code, done := beginCanonicalWrite("project recover", *projectPath, *format, writeFlags, stdout, stderr)
	if done {
		return code
	}
	defer lock.close()
	metadataInfo, statErr := os.Stat(filepath.Join(*projectPath, ".replan"))
	if statErr != nil || !metadataInfo.IsDir() {
		message := fmt.Sprintf("project path %s was not found", *projectPath)
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			message = fmt.Sprintf("failed to stat project path %s: %v", *projectPath, statErr)
		}
		env := envelope{OK: false, Command: "project recover", ProjectPath: *projectPath, Result: nil, Warnings: []app.Diagnostic{}, Errors: []app.Diagnostic{{Code: "project_not_found", Message: message, Severity: "error", Target: app.Target{Kind: "file", ID: *projectPath}}}}
		if printErr := printEnvelope(stdout, *format, env); printErr != nil {
			fmt.Fprintf(stderr, "failed to write output: %v\n", printErr)
			return exitGeneralError
		}
		return exitNotFound
	}
	var (
		recovery filestore.CommitRecovery
		err      error
	)
	if dryRun {
		recovery, err = filestore.InspectCommit(*projectPath)
	} else {
		recovery, err = filestore.RecoverCommit(*projectPath)
	}
	result := projectRecoverResult{DryRun: dryRun, Pending: recovery.Pending, Complete: recovery.Complete, IncompleteRemoved: recovery.IncompleteRemoved, RecoveredFiles: recovery.RecoveredFiles}
	warnings := []app.Diagnostic{}
	errorsOut := []app.Diagnostic{}
	if err != nil {
		code := "commit_recovery_failed"
		if errors.Is(err, filestore.ErrCommitJournalCorrupt) {
			code = "commit_journal_corrupt"
		}
		errorsOut = append(errorsOut, app.Diagnostic{Code: code, Message: err.Error(), Severity: "error", Target: app.Target{Kind: "project", ID: *projectPath}})
	} else if recovery.Pending {
		result.Applied = !dryRun
		diagnosticCode := "recovered_commit"
		message := fmt.Sprintf("recovered interrupted commit for project %s; files: %v", *projectPath, recovery.RecoveredFiles)
		if dryRun {
			diagnosticCode = "interrupted_commit_pending"
			message = fmt.Sprintf("project %s has an interrupted commit pending; recovery would process files: %v", *projectPath, recovery.RecoveredFiles)
		} else if recovery.IncompleteRemoved {
			message = fmt.Sprintf("removed incomplete commit journal for project %s; files: []", *projectPath)
		}
		warnings = append(warnings, app.Diagnostic{Code: diagnosticCode, Message: message, Severity: "warning", Target: app.Target{Kind: "project", ID: *projectPath}})
	}
	env := envelope{OK: err == nil, Command: "project recover", ProjectPath: *projectPath, Result: result, Warnings: warnings, Errors: errorsOut}
	if printErr := printEnvelope(stdout, *format, env); printErr != nil {
		fmt.Fprintf(stderr, "failed to write output: %v\n", printErr)
		return exitGeneralError
	}
	if errors.Is(err, filestore.ErrCommitJournalCorrupt) {
		return exitValidationFailed
	}
	if err != nil {
		return exitGeneralError
	}
	return exitSuccess
}

func runProjectMigrate(args []string, stdout, stderr *os.File) int {
	fs := newCLIFlagSet("project migrate")
	projectPath, format := addProjectFormatFlags(fs, "json")
	reason := fs.String("reason", "", "why the project format is migrated")
	actorID := fs.String("actor", "", "actor id migrating the project")
	occurredAt := fs.String("occurred-at", "", "RFC3339 occurrence timestamp")
	writeFlags := addCanonicalWriteFlags(fs)
	if code, done := parseCommandFlags(fs, args, stdout, stderr); done {
		return code
	}
	dryRun, lock, code, done := beginCanonicalWrite("project migrate", *projectPath, *format, writeFlags, stdout, stderr)
	if done {
		return code
	}
	defer lock.close()
	result, err := app.NewProjectService(newStore(*projectPath)).Migrate(context.Background(), app.ProjectMigrateRequest{
		Reason: *reason, ActorID: *actorID, OccurredAt: *occurredAt, DryRun: dryRun,
	})
	lines := []string{
		fmt.Sprintf("- Project: `%s`", result.ProjectID),
		fmt.Sprintf("- Format version: `%d` -> `%d`", result.FromVersion, result.ToVersion),
		fmt.Sprintf("- Steps: `%d`", len(result.Steps)),
	}
	for _, step := range result.Steps {
		lines = append(lines, fmt.Sprintf("- `%s`: %s", step.Name, step.Description))
	}
	return finishLifecycleCommand(stdout, stderr, *format, "project migrate", "Project Migrate", *projectPath, result.DryRun, result.Applied, result.WrittenFiles, lines, result, result.Warnings, result.Errors, err)
}

func runProjectSetStatusDate(args []string, stdout, stderr *os.File) int {
	fs := newCLIFlagSet("project set-status-date")
	projectPath, format := addProjectFormatFlags(fs, "json")
	date := fs.String("date", "", "new status date: YYYY-MM-DD or today (in the project time zone)")
	reason := fs.String("reason", "", "why the status date moves")
	actorID := fs.String("actor", "", "actor id moving the status date")
	occurredAt := fs.String("occurred-at", "", "RFC3339 occurrence timestamp")
	writeFlags := addCanonicalWriteFlags(fs)
	if code, done := parseCommandFlags(fs, args, stdout, stderr); done {
		return code
	}
	dryRun, lock, code, done := beginCanonicalWrite("project set-status-date", *projectPath, *format, writeFlags, stdout, stderr)
	if done {
		return code
	}
	defer lock.close()
	result, err := app.NewProjectService(newStore(*projectPath)).SetStatusDate(context.Background(), app.ProjectSetStatusDateRequest{
		Date:       *date,
		Reason:     *reason,
		ActorID:    *actorID,
		OccurredAt: *occurredAt,
		DryRun:     dryRun,
	})
	lines := []string{
		fmt.Sprintf("- Project: `%s`", result.ProjectID),
		fmt.Sprintf("- Status date: `%s` -> `%s`", result.PreviousDate, result.NewDate),
		fmt.Sprintf("- Default week: `%s`", result.Week),
	}
	for _, warning := range result.Warnings {
		lines = append(lines, fmt.Sprintf("- Warning `%s`: %s", warning.Code, warning.Message))
	}
	return finishLifecycleCommand(stdout, stderr, *format, "project set-status-date", "Project Set Status Date", *projectPath, result.DryRun, result.Applied, result.WrittenFiles, lines, result, result.Warnings, result.Errors, err)
}
