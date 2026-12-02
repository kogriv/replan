package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/kogriv/replan/internal/app"
	"github.com/kogriv/replan/internal/storage/filestore"
)

const (
	exitSuccess          = 0
	exitGeneralError     = 1
	exitValidationFailed = 2
	exitPolicyDenied     = 3
	exitNotFound         = 4
	exitConflict         = 5
	exitExternalSource   = 6
	exitInvalidUsage     = 8
	bindingsOutputCode   = "bindings_layer_output_in_project"
)

func main() {
	code := run(os.Args[1:], os.Stdout, os.Stderr)
	os.Exit(code)
}

func run(args []string, stdout, stderr *os.File) (code int) {
	clearRuntimeWarnings(stdout)
	defer clearRuntimeWarnings(stdout)
	originalBindings, hadBindings := os.LookupEnv("REPLAN_OPENPROJECT_BINDINGS_LAYER")
	defer func() {
		if hadBindings {
			_ = os.Setenv("REPLAN_OPENPROJECT_BINDINGS_LAYER", originalBindings)
		} else {
			_ = os.Unsetenv("REPLAN_OPENPROJECT_BINDINGS_LAYER")
		}
	}()
	intent := projectWriteIntentForArgs(args)
	// Planning commands acquire their lock after parsing their actual flags.
	if !intent.planningCommand() && intent.write && !intent.bindingsLayer {
		lock, code := lockProjectCommand(stdout, stderr, intent)
		if code != exitSuccess {
			return code
		}
		defer lock.close()
	}
	code = runCommand(args, stdout, stderr)
	if code != exitSuccess {
		if path := os.Getenv("REPLAN_OPENPROJECT_BINDINGS_LAYER"); path != "" && filestore.OpenProjectBindingsError(path) != nil {
			return exitInvalidUsage
		}
	}
	return code
}

func lockProjectCommand(stdout, stderr *os.File, intent projectWriteIntent) (*projectWriteLock, int) {
	clean := intent.requiresCleanCommit()
	if clean {
		// Refuse a pending journal before an output command can create a lock.
		if code := checkCleanCommit(stdout, stderr, intent); code != exitSuccess {
			return nil, code
		}
	}
	var lock *projectWriteLock
	var err error
	switch {
	case intent.write && !intent.bindingsLayer:
		lock, err = acquireProjectWriteLock(intent.projectPath, projectWriteLockTimeout())
	case clean:
		lock, err = acquireProjectReadLock(intent.projectPath, projectWriteLockTimeout())
	default:
		return nil, exitSuccess
	}
	if err != nil {
		if clean {
			if code := checkCleanCommit(stdout, stderr, intent); code != exitSuccess {
				return nil, code
			}
		}
		return nil, printProjectLocked(stdout, stderr, intent, err)
	}
	if clean {
		if code := checkCleanCommit(stdout, stderr, intent); code != exitSuccess {
			lock.close()
			return nil, code
		}
	} else if intent.command != "project recover" {
		recovery, err := filestore.RecoverCommit(intent.projectPath)
		if err != nil {
			lock.close()
			return nil, printCommitRecoveryError(stdout, stderr, intent, err)
		}
		if recovery.Pending {
			message := fmt.Sprintf("recovered interrupted commit for project %s; files: [%s]", intent.projectPath, strings.Join(recovery.RecoveredFiles, ", "))
			if recovery.IncompleteRemoved {
				message = fmt.Sprintf("removed incomplete commit journal for project %s; files: []", intent.projectPath)
			}
			addRuntimeWarning(stdout, app.Diagnostic{Code: "recovered_commit", Message: message, Severity: "warning", Target: app.Target{Kind: "project", ID: intent.projectPath}})
		}
	}
	return lock, exitSuccess
}

func checkCleanCommit(stdout, stderr *os.File, intent projectWriteIntent) int {
	diagnostic := filestore.CheckPendingCommit(intent.projectPath)
	if diagnostic == nil {
		return exitSuccess
	}
	if intent.format != "json" {
		fmt.Fprintf(stderr, "%s: %s\n", diagnostic.Code, diagnostic.Message)
		return exitConflict
	}
	env := envelope{OK: false, Command: intent.command, ProjectPath: intent.projectPath, Errors: []app.Diagnostic{*diagnostic}}
	if err := printEnvelope(stdout, "json", env); err != nil {
		fmt.Fprintf(stderr, "failed to write output: %v\n", err)
		return exitGeneralError
	}
	return exitConflict
}

func printCommitRecoveryError(stdout, stderr *os.File, intent projectWriteIntent, recoveryErr error) int {
	code := "commit_recovery_failed"
	exitCode := exitGeneralError
	if errors.Is(recoveryErr, filestore.ErrCommitJournalCorrupt) {
		code = "commit_journal_corrupt"
		exitCode = exitValidationFailed
	}
	env := envelope{OK: false, Command: intent.command, ProjectPath: intent.projectPath, Result: nil, Warnings: []app.Diagnostic{}, Errors: []app.Diagnostic{{Code: code, Message: recoveryErr.Error(), Severity: "error", Target: app.Target{Kind: "project", ID: intent.projectPath}}}}
	if err := printEnvelope(stdout, intent.format, env); err != nil {
		fmt.Fprintf(stderr, "failed to write output: %v\n", err)
		return exitGeneralError
	}
	return exitCode
}

func runCommand(args []string, stdout, stderr *os.File) int {
	if len(args) == 0 {
		printUsage(stderr)
		return exitInvalidUsage
	}

	switch args[0] {
	case "init":
		return runInit(args[1:], stdout, stderr)
	case "version":
		return runVersion(args[1:], stdout, stderr, true)
	case "--version":
		return runVersion(args[1:], stdout, stderr, false)
	case "validate":
		return runValidate(args[1:], stdout, stderr)
	case "workload":
		return runWorkload(args[1:], stdout, stderr)
	case "report":
		return runReport(args[1:], stdout, stderr)
	case "next":
		return runNext(args[1:], stdout, stderr)
	case "project":
		return runProject(args[1:], stdout, stderr)
	case "tracking":
		return runTracking(args[1:], stdout, stderr)
	case "scenario":
		return runScenario(args[1:], stdout, stderr)
	case "proposal":
		return runProposal(args[1:], stdout, stderr)
	case "dependency":
		return runDependency(args[1:], stdout, stderr)
	case "demand":
		return runDemand(args[1:], stdout, stderr)
	case "deadline":
		return runDeadline(args[1:], stdout, stderr)
	case "baseline":
		return runBaseline(args[1:], stdout, stderr)
	case "estimate":
		return runEstimate(args[1:], stdout, stderr)
	case "audit":
		return runAudit(args[1:], stdout, stderr)
	case "actual":
		return runActual(args[1:], stdout, stderr)
	case "evidence":
		return runEvidence(args[1:], stdout, stderr)
	case "task":
		return runTask(args[1:], stdout, stderr)
	case "resource":
		return runResource(args[1:], stdout, stderr)
	case "actor":
		return runActor(args[1:], stdout, stderr)
	case "capacity":
		return runCapacity(args[1:], stdout, stderr)
	case "import":
		return runImport(args[1:], stdout, stderr)
	case "export":
		return runExport(args[1:], stdout, stderr)
	case "taskjuggler":
		return runTaskJuggler(args[1:], stdout, stderr)
	case "dev":
		return runDev(args[1:], stdout, stderr)
	case "help", "--help", "-h":
		printUsage(stdout)
		return exitSuccess
	default:
		fmt.Fprintf(stderr, "unknown command: %s\n", args[0])
		printUsage(stderr)
		return exitInvalidUsage
	}
}

func printUsage(out *os.File) {
	fmt.Fprintln(out, "Usage:")
	fmt.Fprintln(out, "  Workspace-loading commands accept [--bindings <path>] (or REPLAN_OPENPROJECT_BINDINGS_LAYER; flag wins).")
	fmt.Fprintln(out, "  replan version [--format text|json]")
	fmt.Fprintln(out, "  replan init <dir> --name <name> --owner <display-name> [--owner-id <id>] [--id <project-id>] [--timezone <IANA-zone>] [--openproject-project-id <identifier>] (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan validate [project-path] [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan workload --project <path> [--week <YYYY-Www>] [--resource <id>] [--resource-class <class>] [--unit <unit>] [--scenario <id>] [--demands] [--raw] [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan report weekly --project <path> --week <YYYY-Www> [--raw] [--format json|markdown|csv|html] [--write]")
	fmt.Fprintln(out, "  replan report estimates --project <path> --baseline <id> [--format json|markdown]")
	fmt.Fprintln(out, "  replan report waits --project <path> [--since YYYY-MM-DD] [--until YYYY-MM-DD] [--tag <tag>] [--format json|markdown]")
	fmt.Fprintln(out, "  replan estimate calibrate --project <path> ((--baseline <id> [--baseline <id> ...]|--all-baselines) [--since <YYYY-MM-DD>] [--include-review-ready] [--by-size] [--exclude <task-id>=<reason> ...]|--prior <factor> --source <text>) --resource <id> [--resource <id> ...] --unit <unit> [--tag <tag>] --id <id> --name <name> --approved-by <actor-id> (--dry-run|--apply) [--format json|markdown]")
	fmt.Fprintln(out, "  replan estimate list --project <path> [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan estimate show --project <path> <id> [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan estimate apply --project <path> --calibration <id> --scenario-id <id> --actor <id> (--dry-run|--apply) [--format json|markdown]")
	fmt.Fprintln(out, "  replan estimate backtest --project <path> (--baseline <id> [--baseline <id> ...]|--all-baselines) --resource <id> [--resource <id> ...] --unit <unit> [--tag <tag>] [--since <YYYY-MM-DD>] [--include-review-ready] [--exclude <task-id>=<reason> ...] [--cut <YYYY-MM-DD> ...] [--format json|markdown]")
	fmt.Fprintln(out, "  replan next --project <path> [--week <YYYY-Www>] [--format text|json]")
	fmt.Fprintln(out, "  replan project migrate --project <path> --actor <id> [--reason <text>] [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|markdown]")
	fmt.Fprintln(out, "  replan project format --project <path> --actor <id> --reason <text> (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan project recover --project <path> (--dry-run|--apply) [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan project set-calibration --project <path> (--require-measurement <resource-id> ...|--clear-require-measurement) --actor <id> [--reason <text>] [--evidence <id>] [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|markdown]")
	fmt.Fprintln(out, "  replan project set-status-date --project <path> --date <YYYY-MM-DD|today> --actor <id> [--reason <text>] (--dry-run|--apply) [--format json|markdown]")
	fmt.Fprintln(out, "  replan report state --project <path> [--week <YYYY-Www>] [--raw] [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan report dashboard --project <path> [--week <YYYY-Www>] [--raw] [--output <dir>] [--format html|json]")
	fmt.Fprintln(out, "  replan tracking suggest --project <path> [--week <YYYY-Www>] [--write-candidates --actor <id>] [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan scenario list --project <path> [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan scenario show (<scenario-id> | --scenario-id <id>) --project <path> [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan scenario diff (<scenario-id> | --scenario-id <id>) --project <path> [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan scenario accept (<scenario-id> | --scenario-id <id>) --project <path> (--dry-run|--apply) [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan scenario apply (<scenario-id> | --scenario-id <id>) --project <path> (--dry-run|--apply) [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan proposal list --project <path> [--format json|markdown]")
	fmt.Fprintln(out, "  replan proposal show <proposal-id> --project <path> [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan proposal suggest-dependencies --project <path> [--task <id>] [--write-candidates --actor <id>] [--format json|markdown]")
	fmt.Fprintln(out, "  replan proposal accept <proposal-id> --project <path> (--dry-run|--apply) [--format json|markdown]")
	fmt.Fprintln(out, "  replan proposal reject <proposal-id> --project <path> (--dry-run|--apply) [--format json|markdown]")
	fmt.Fprintln(out, "  replan dependency list --project <path> [--format json|markdown]")
	fmt.Fprintln(out, "  replan dependency set <dependency-id> --project <path> [--status open|resolved|cancelled] [--required-state <state>] [--criticality <value>] [--from-file <yaml-or-json>] --reason <text> --actor <id> [--evidence <id>] [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan demand add --project <path> --task <id> [--id <id>|--suffix <suffix>] (--resource <id>|--pool <id>) [--resource-class <class>] [--role <role>] --unit <unit> --amount <n> [--levelled true|false] [--criticality <value>] [--status <value>] [--earliest-start <date>] [--latest-finish <date>] [--from-file <yaml>] --reason <text> --actor <id> --evidence <id> (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan demand set <demand-id> --project <path> [--amount <n>] [--remaining <n>] [--unit <unit>] [--role <role>] [--criticality <value>] [--status <value>] [--levelled true|false] [--earliest-start <date>] [--latest-finish <date>] [--from-file <yaml>] --reason <text> --actor <id> --evidence <id> (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan demand move <demand-id> --project <path> [--id <id>|--suffix <suffix>] (--to-resource <id>|--to-pool <id>) [--amount <n>] --reason <text> --actor <id> --evidence <id> (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan dependency add --project <path> [--id <id>] [--type <type>] (--predecessor <task-id>|--external --description <text>) --successor <task-id> [--criticality <value>] [--status <value>] [--required-state <state>] [--expected-resolution-date <YYYY-MM-DD>] [--from-file <yaml>] --reason <text> --actor <id> --evidence <id> (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan deadline add --project <path> --id <id> (--task <task-id>|--milestone <task-id>) --date <YYYY-MM-DD|RFC3339> [--type <type>] [--criticality <value>] [--timezone <zone>] [--source <text>] [--description <text>] [--from-file <yaml>] --reason <text> --actor <id> --evidence <id> (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan deadline list --project <path> [--format json|markdown]")
	fmt.Fprintln(out, "  replan baseline create --project <path> [--task <id> ...] --id <id> --name <name> --approved-by <actor-id> [--status-date <YYYY-MM-DD>] [--assumption <text> ...] [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan baseline list --project <path> [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan baseline show <id> --project <path> [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan audit list|verify --project <path> [--format json|markdown]")
	fmt.Fprintln(out, "  replan actual list|add-consumption|correct|correct-status|set-remaining|close-demand|reopen-demand|acknowledge-overrun|add-status --project <path> [--dry-run|--apply for mutations] [--format json|markdown]")
	fmt.Fprintln(out, "  replan actual add-consumption --project <path> --task <id> --demand <id> --resource <id> --amount <n> [--unit <unit>] [--measurement measured|stated|judged] --actor <id> (--dry-run|--apply) [--format json|markdown|text] (--unit defaults to the demand unit)")
	fmt.Fprintln(out, "  replan actual set-remaining --project <path> --demand <id> --amount <n> [--unit <unit>] --actor <id> (--dry-run|--apply) [--format json|markdown|text] (--unit defaults to the demand unit)")
	fmt.Fprintln(out, "  replan actual correct --project <path> --actual <id> [--amount <n>|--void] [--status-date <date>] --reason <text> --actor <id> --evidence <id> [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan actual correct-status --project <path> --audit <id> --status-date <date> --reason <text> --actor <id> --evidence <id> [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan evidence add --project <path> --id <id> --type <type> [--subtype <subtype>] [--source <source>] [--url <url>] --actor <id> --observed-at <RFC3339> [--confidence <confidence>] --summary <text> --target <kind:id> [--target <kind:id> ...] (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan resource add --project <path> --id <resource-id> --class <class> --name <name> [--capability <name> ...] [--with-actor <trust-level>] --actor <id> [--evidence <id>] (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan resource list --project <path> [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan resource set-name --project <path> --resource <resource-id> --name <name> --reason <text> --actor <id> --evidence <id> [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan actor set-name --project <path> --actor-id <actor-id> --name <name> --reason <text> --actor <id> --evidence <id> [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan capacity set --project <path> --resource <resource-id> --unit <unit> --amount <n> [--period week] [--effective-from <YYYY-MM-DD>] --actor <id> [--evidence <id>] (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan task add --project <path> --id <task-id> --title <title> [--description <text>] [--type <type>] [--planned-start <YYYY-MM-DD>] [--planned-finish <YYYY-MM-DD>] [--priority <1..1000>] [--lead-time-working-days <n>|--lead-time-calendar-days <n>] [--lead-time-reason <text>] [--tag <tag> ...] [--assignee <resource-id>] [--after <task-id>] --demand <SUFFIX=RESOURCE_ID:AMOUNT:UNIT[:ROLE]> [--demand ...] --actor <id> --evidence <id> [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|text] (--after sets plan order, not a dependency; use dependency add; this does not create an OpenProject work package)")
	fmt.Fprintln(out, "  replan task set-dates --project <path> --task <task-id> [--planned-start <YYYY-MM-DD>] [--planned-finish <YYYY-MM-DD>] --reason <text> --actor <id> --evidence <id> [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|text] (push to OpenProject separately with scripts/push-openproject-date-drift.sh)")
	fmt.Fprintln(out, "  replan task set-scheduling --project <path> --task <task-id> [--priority <1..1000>|--clear-priority] [--lead-time-working-days <n>|--lead-time-calendar-days <n>|--clear-lead-time] [--lead-time-reason <text>] --reason <text> --actor <id> --evidence <id> [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan task record-actual-window --project <path> --task <task-id> --actor <id> --evidence <id> [--reason <text>] [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan task set-title --project <path> --task <task-id> --title <title> --reason <text> --actor <id> --evidence <id> [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan task set-description --project <path> --task <task-id> (--description <text>|--description-file <path>|--clear) --reason <text> --actor <id> --evidence <id> [--occurred-at <RFC3339>] (--dry-run|--apply) [--format json|text]")
	fmt.Fprintln(out, "  replan import github --project <path> (--from-file <path>|--profile <id>|--repository <owner/repo>) [--token-env <env>] [--base-url <url>] [--since <date>] [--include-closed] [--include-relations] [--resource-links-sidecar <path>] [--resource-demands-sidecar <path>] [--request-timeout <seconds>] [--request-retries <n>] [--request-retry-delay <seconds>] [--dry-run] [--format json|markdown]")
	fmt.Fprintln(out, "  replan import openproject --project <path> (--from-file <path>|--profile <id>|--base-url <url> --project-id <id> --token-env <env>) [--work-package <id>] [--since <date>] [--include-closed] [--include-relations] [--include-time-entries] [--resource-demands-sidecar <path>] [--resource-links-sidecar <path>] [--page-size <n>] [--request-timeout <seconds>] [--request-retries <n>] [--request-retry-delay <seconds>] [--host-header <host>] [--forwarded-proto <proto>] [--perimeter-key-env <env>] [--perimeter-header <name>] [--dry-run] [--format json|markdown]")
	fmt.Fprintln(out, "  replan import accept <source-snapshot-id> --project <path> (--dry-run|--apply --actor <id> [--reason <text>]) [--accept-dates|--accept-dependencies|--accept-tracking-status|--accept-resource-links|--accept-resource-demands|--accept-time-entries] [--format json|markdown] (tracker candidates; time entries currently require an OpenProject snapshot)")
	fmt.Fprintln(out, "  replan export json --project <path> [--output <path>] [--manifest <path>] [--format json]")
	fmt.Fprintln(out, "  replan export taskjuggler --project <path> [--scenario <id>] [--ignore-not-before] [--output <path>] [--manifest <path>] [--format text|json] [--unrepresented-assumptions warn|error]")
	fmt.Fprintln(out, "  replan export csv --project <path> --report workload --week <YYYY-Www> [--scenario <id>] [--output <path>] [--manifest <path>]")
	fmt.Fprintln(out, "  replan taskjuggler run --project <path> [--scenario <id>] [--ignore-not-before] [--output-dir <path>] [--taskjuggler-bin tj3] [--unrepresented-assumptions warn|error] [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan taskjuggler import-result --project <path> --run-dir <path> (--dry-run|--write-candidate --actor <id>) [--scenario-id <id>] [--format json|markdown|text]")
	fmt.Fprintln(out, "  replan dev validate-taskjuggler --project <path> [--scenario <id>] [--taskjuggler-bin tj3] [--keep-temp] [--format json|markdown|text]")
}
