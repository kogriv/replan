package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/kogriv/replan/internal/app"
	"github.com/kogriv/replan/internal/storage/filestore"
)

const (
	applyChoiceRequiredCode = "apply_choice_required"
	applyChoiceConflictCode = "apply_choice_conflict"
	bindingsReadOnlyCode    = "bindings_layer_read_only"
)

var canonicalWriteCommands = []string{
	"init",
	"actual acknowledge-overrun",
	"actual add-consumption",
	"actual add-status",
	"actual close-demand",
	"actual correct",
	"actual correct-status",
	"actual reopen-demand",
	"actual set-remaining",
	"baseline create",
	"capacity set",
	"deadline add",
	"demand add",
	"demand set",
	"demand move",
	"dependency add",
	"dependency set",
	"evidence add",
	"estimate apply",
	"estimate calibrate",
	"import accept",
	"project migrate",
	"project format",
	"project recover",
	"project set-calibration",
	"project set-status-date",
	"proposal accept",
	"proposal reject",
	"resource add",
	"resource set-name",
	"actor set-name",
	"scenario accept",
	"scenario apply",
	"task add",
	"task record-actual-window",
	"task set-dates",
	"task set-scheduling",
	"task set-description",
	"task set-title",
}

type canonicalWriteFlags struct {
	dryRun        *bool
	apply         *bool
	expectedTasks *string
}

func addCanonicalWriteFlags(fs *flag.FlagSet) canonicalWriteFlags {
	flags := canonicalWriteFlags{
		dryRun: fs.Bool("dry-run", false, "preview without writing canonical state; choose exactly one of --dry-run or --apply (REPLAN_APPLY=1 supplies --apply, but --dry-run wins)"),
		apply:  fs.Bool("apply", false, "write canonical state; choose exactly one of --dry-run or --apply (REPLAN_APPLY=1 supplies --apply)"),
	}
	if fs.Name() == "task set-dates" || fs.Name() == "evidence add" {
		digest := new(string)
		flags.expectedTasks = digest
		fs.Func("expect-tasks", "require the task digest from project sync-inputs and a settled journal", func(value string) error {
			if value == "" {
				return fmt.Errorf("empty task digest")
			}
			*digest = value
			return nil
		})
	}
	return flags
}

// beginCanonicalWrite uses the handler's resolved apply choice for both
// locking and execution. The caller owns the lock through result publication.
func beginCanonicalWrite(command, projectPath, format string, flags canonicalWriteFlags, stdout, stderr *os.File) (bool, *projectWriteLock, int, bool) {
	dryRun, code, done := requireCanonicalWriteChoice(command, projectPath, format, flags, stdout, stderr)
	if done {
		return false, nil, code, true
	}
	if flags.expectedTasks != nil && *flags.expectedTasks != "" {
		intent := projectWriteIntent{command: command, projectPath: projectPath, format: strings.ToLower(format), clean: true, write: !dryRun}
		lock, code := lockProjectCommand(stdout, stderr, intent)
		if code != exitSuccess {
			return dryRun, nil, code, true
		}
		inputs, diagnostic := readSyncInputs(projectPath, false)
		if diagnostic == nil && inputs.TaskDigest != *flags.expectedTasks {
			diagnostic = &app.Diagnostic{Code: "stale_sync_state", Severity: "error", Message: "Local tasks changed. Preview again."}
		}
		if diagnostic != nil {
			lock.close()
			return dryRun, nil, printProjectConflict(stdout, stderr, intent, diagnostic), true
		}
		return dryRun, lock, exitSuccess, false
	}
	lock, code := lockProjectMutation(command, projectPath, format, !dryRun, stdout, stderr)
	return dryRun, lock, code, code != exitSuccess
}

func requireCanonicalWriteChoice(command, projectPath, format string, flags canonicalWriteFlags, stdout, stderr *os.File) (dryRun bool, code int, done bool) {
	if !isCanonicalWriteCommand(command) {
		fmt.Fprintf(stderr, "internal error: unregistered canonical writer %q\n", command)
		return false, exitGeneralError, true
	}
	if code, done := refuseBindingsLayerWrite(command, projectPath, format, stdout, stderr); done {
		return false, code, true
	}
	if *flags.dryRun && *flags.apply {
		message := fmt.Sprintf("%s writes canonical state: --dry-run and --apply cannot be used together", command)
		return false, printApplyChoiceError(command, projectPath, format, applyChoiceConflictCode, message, stdout, stderr), true
	}
	if *flags.dryRun {
		return true, exitSuccess, false
	}
	if *flags.apply || os.Getenv("REPLAN_APPLY") == "1" {
		return false, exitSuccess, false
	}
	message := fmt.Sprintf("%s writes canonical state: pass --dry-run to preview or --apply (or REPLAN_APPLY=1) to write", command)
	return false, printApplyChoiceError(command, projectPath, format, applyChoiceRequiredCode, message, stdout, stderr), true
}

// refuseBindingsLayerWrite stops any command that would write project files
// while the read-only OpenProject bindings layer is active.
func refuseBindingsLayerWrite(command, projectPath, format string, stdout, stderr *os.File) (int, bool) {
	if !bindingsLayerActive() {
		return exitSuccess, false
	}
	message := fmt.Sprintf("%s cannot write project files with the read-only OpenProject bindings layer; drop --bindings or unset REPLAN_OPENPROJECT_BINDINGS_LAYER", command)
	return printApplyChoiceError(command, projectPath, format, bindingsReadOnlyCode, message, stdout, stderr), true
}

func bindingsLayerActive() bool {
	return os.Getenv("REPLAN_OPENPROJECT_BINDINGS_LAYER") != ""
}

// newStore opens the project store, with the read-only OpenProject bindings
// layer when --bindings or REPLAN_OPENPROJECT_BINDINGS_LAYER asks for it.
func newStore(projectPath string) filestore.Store {
	if path := os.Getenv("REPLAN_OPENPROJECT_BINDINGS_LAYER"); path != "" {
		return filestore.NewWithOpenProjectBindings(projectPath, path)
	}
	return filestore.New(projectPath)
}

func isCanonicalWriteCommand(command string) bool {
	for _, candidate := range canonicalWriteCommands {
		if command == candidate {
			return true
		}
	}
	return false
}

func printApplyChoiceError(command, projectPath, format, diagnosticCode, message string, stdout, stderr *os.File) int {
	if strings.EqualFold(format, "json") {
		env := envelope{
			OK:          false,
			Command:     command,
			ProjectPath: projectPath,
			Result:      nil,
			Warnings:    []app.Diagnostic{},
			Errors: []app.Diagnostic{{
				Code:     diagnosticCode,
				Message:  message,
				Severity: "error",
			}},
		}
		if err := printEnvelope(stdout, "json", env); err != nil {
			fmt.Fprintf(stderr, "failed to write output: %v\n", err)
			return exitGeneralError
		}
	} else {
		fmt.Fprintln(stderr, message)
	}
	return exitInvalidUsage
}
