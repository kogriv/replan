package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kogriv/replan/internal/app"
)

const (
	projectWriteLockRelativePath = ".replan/write.lock"
	projectLockedCode            = "project_locked"
)

var errProjectLockTimeout = errors.New("timed out waiting for the project write lock")

type projectWriteIntent struct {
	write         bool
	command       string
	projectPath   string
	format        string
	bindingsLayer bool
}

// projectWriteIntentForArgs is the single CLI-level inventory of commands
// that can write inside a project. It runs before command dispatch so loading,
// planning, validation, and commit all happen while the lock is held.
func projectWriteIntentForArgs(args []string) projectWriteIntent {
	intent := projectWriteIntent{
		command:     commandName(args),
		projectPath: flagString(args, ".", "project", "p"),
		format:      strings.ToLower(flagString(args, defaultCommandFormat(args), "format")),
	}
	if value, ok := flagStringSet(args, "bindings"); ok {
		intent.bindingsLayer = value != ""
	} else {
		intent.bindingsLayer = os.Getenv("REPLAN_OPENPROJECT_BINDINGS_LAYER") != ""
	}

	if intent.projectPath == "" {
		intent.projectPath = "."
	}
	dryRun := flagBool(args, false, "dry-run")
	switch intent.command {
	case "init":
		// init creates .replan atomically and acquires the lock itself. Keeping
		// this out of the generic pre-dispatch lock is what makes two first
		// initializations race on one mkdir, with exactly one winner.
		intent.write = false
	case "import openproject", "import github":
		intent.write = !dryRun
	case "tracking suggest", "proposal suggest-dependencies":
		intent.write = flagBool(args, false, "write-candidates")
	case "taskjuggler import-result":
		intent.write = !dryRun && flagBool(args, false, "write-candidate")
	case "report weekly":
		intent.write = flagBool(args, false, "write")
	case "report dashboard":
		if output, ok := flagStringSet(args, "output"); ok && output != "" {
			intent.write = pathInsideProject(intent.projectPath, output)
		}
	case "export json", "export csv", "export taskjuggler":
		for _, name := range []string{"output", "manifest"} {
			if output, ok := flagStringSet(args, name); ok && output != "" && pathInsideProjectFromWorkingDirectory(intent.projectPath, output) {
				intent.write = true
			}
		}
	case "taskjuggler run":
		output, set := flagStringSet(args, "output-dir")
		intent.write = !set || strings.TrimSpace(output) == "" || pathInsideProjectFromWorkingDirectory(intent.projectPath, output)
	default:
		if isCanonicalWriteCommand(intent.command) {
			// Explicit dry-run wins over REPLAN_APPLY, matching the apply gate.
			intent.write = !dryRun && (flagBool(args, false, "apply") || os.Getenv("REPLAN_APPLY") == "1")
		}
	}
	return intent
}

func (intent projectWriteIntent) planningCommand() bool {
	switch intent.command {
	case "scenario accept", "scenario apply", "workload", "next", "report weekly", "report state", "report dashboard",
		"report estimates", "report waits", "estimate list", "estimate show",
		"export json", "export csv", "export taskjuggler", "taskjuggler run",
		"dev validate-taskjuggler", "estimate calibrate", "estimate apply",
		"tracking suggest", "taskjuggler import-result":
		return true
	default:
		return false
	}
}

// Artifact-producing reads still take the write lock when publishing inside
// the project. Only operations that change project state can recover first.
func (intent projectWriteIntent) requiresCleanCommit() bool {
	switch intent.command {
	case "scenario accept", "scenario apply":
		// Previews only read. Writes recover under the lock after parsing.
		return false
	case "estimate calibrate", "estimate apply", "tracking suggest", "taskjuggler import-result":
		return !intent.write || intent.bindingsLayer
	default:
		return intent.planningCommand()
	}
}

func commandName(args []string) string {
	if len(args) == 0 {
		return ""
	}
	if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
		candidate := args[0] + " " + args[1]
		if isCanonicalWriteCommand(candidate) {
			return candidate
		}
		switch candidate {
		case "import openproject", "import github", "tracking suggest", "proposal suggest-dependencies", "taskjuggler import-result", "taskjuggler run", "report weekly", "report dashboard", "export json", "export csv", "export taskjuggler", "report state", "report estimates", "report waits", "estimate list", "estimate show", "dev validate-taskjuggler":
			return candidate
		}
	}
	return args[0]
}

func defaultCommandFormat(args []string) string {
	switch commandName(args) {
	case "report weekly":
		return "markdown"
	case "report dashboard":
		return "html"
	case "export taskjuggler", "next":
		return "text"
	case "export csv":
		return "csv"
	default:
		return "json"
	}
}

// scannerBoolFlags are the switches this pre-parse inventory reads as
// booleans. Every other flag keeps its following argument as a value, even
// when that value is itself spelled like --dry-run. Otherwise
// `evidence add --summary --dry-run --apply` looks like a preview and skips
// the write lock while the real parser still writes.
var scannerBoolFlags = map[string]bool{
	"dry-run": true, "apply": true, "write": true,
	"write-candidates": true, "write-candidate": true,
}

// advanceFlag returns the index of this flag when it carries its value inline
// or is a boolean. For a valued flag it returns the index of that value, so
// the caller's loop step lands on the next flag.
func advanceFlag(args []string, i int) int {
	name, inline := flagName(args[i])
	if inline || scannerBoolFlags[name] || i+1 >= len(args) {
		return i
	}
	return i + 1
}

func flagBool(args []string, fallback bool, name string) bool {
	value := fallback
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || !strings.HasPrefix(arg, "-") || arg == "-" {
			if arg == "--" {
				break
			}
			continue
		}
		got, inline := flagName(arg)
		if got == name && scannerBoolFlags[name] {
			if inline {
				if parsed, err := strconv.ParseBool(arg[strings.IndexByte(arg, '=')+1:]); err == nil {
					value = parsed
				}
			} else {
				value = true
			}
		}
		i = advanceFlag(args, i)
	}
	return value
}

func flagString(args []string, fallback string, names ...string) string {
	if value, ok := flagStringSet(args, names...); ok {
		return value
	}
	return fallback
}

func flagStringSet(args []string, names ...string) (string, bool) {
	value := ""
	set := false
	wanted := map[string]bool{}
	for _, name := range names {
		wanted[name] = true
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || !strings.HasPrefix(arg, "-") || arg == "-" {
			if arg == "--" {
				break
			}
			continue
		}
		got, inline := flagName(arg)
		if wanted[got] {
			switch {
			case inline:
				value, set = arg[strings.IndexByte(arg, '=')+1:], true
			case !scannerBoolFlags[got] && i+1 < len(args):
				value, set = args[i+1], true
			}
		}
		i = advanceFlag(args, i)
	}
	return value, set
}

func pathInsideProjectFromWorkingDirectory(projectPath, outputPath string) bool {
	absolute, err := filepath.Abs(outputPath)
	if err != nil {
		return false
	}
	return pathInsideProject(projectPath, absolute)
}

func projectWriteLockTimeout() time.Duration {
	const defaultTimeout = 30 * time.Second
	raw := strings.TrimSpace(os.Getenv("REPLAN_LOCK_TIMEOUT_SECONDS"))
	if raw == "" {
		return defaultTimeout
	}
	seconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || seconds <= 0 {
		return defaultTimeout
	}
	return time.Duration(seconds * float64(time.Second))
}

type projectWriteLock struct {
	file *os.File
}

func acquireProjectWriteLock(projectPath string, timeout time.Duration) (*projectWriteLock, error) {
	metadataDir := filepath.Join(projectPath, ".replan")
	if info, err := os.Stat(metadataDir); err != nil || !info.IsDir() {
		// Preserve the command's existing project-not-found or validation error;
		// do not create metadata in a path that is not already a project.
		return nil, nil
	}
	lockPath := filepath.Join(projectPath, filepath.FromSlash(projectWriteLockRelativePath))
	file, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		bootstrap, bootstrapErr := acquireProjectBootstrapLock(metadataDir, timeout, false)
		if bootstrapErr != nil {
			return nil, bootstrapErr
		}
		defer bootstrap.close()
		file, err = os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	}
	return acquireProjectFileLock(lockPath, file, err, timeout, false)
}

func acquireProjectReadLock(projectPath string, timeout time.Duration) (*projectWriteLock, error) {
	lockPath := filepath.Join(projectPath, filepath.FromSlash(projectWriteLockRelativePath))
	file, err := os.Open(lockPath)
	if errors.Is(err, os.ErrNotExist) {
		// Serialize with first lock creation where directory locks are
		// supported. If a writer won, switch to the persistent file lock.
		bootstrap, bootstrapErr := acquireProjectBootstrapLock(filepath.Dir(lockPath), timeout, true)
		if bootstrapErr != nil {
			return nil, bootstrapErr
		}
		file, err = os.Open(lockPath)
		if errors.Is(err, os.ErrNotExist) {
			return bootstrap, nil
		}
		bootstrap.close()
	}
	return acquireProjectFileLock(lockPath, file, err, timeout, true)
}

func acquireProjectFileLock(lockPath string, file *os.File, err error, timeout time.Duration, shared bool) (*projectWriteLock, error) {
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", lockPath, err)
	}
	deadline := time.Now().Add(timeout)
	for {
		locked, lockErr := tryProjectFileLock(file, shared)
		if lockErr != nil {
			_ = file.Close()
			return nil, fmt.Errorf("lock %s: %w", lockPath, lockErr)
		}
		if locked {
			return &projectWriteLock{file: file}, nil
		}
		if !time.Now().Before(deadline) {
			_ = file.Close()
			return nil, errProjectLockTimeout
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (lock *projectWriteLock) close() {
	if lock == nil || lock.file == nil {
		return
	}
	_ = unlockProjectFile(lock.file)
	_ = lock.file.Close()
}

func printProjectLocked(stdout, stderr *os.File, intent projectWriteIntent, lockErr error) int {
	lockPath := filepath.Join(intent.projectPath, filepath.FromSlash(projectWriteLockRelativePath))
	message := fmt.Sprintf("project write lock %s is unavailable: %v", lockPath, lockErr)
	if intent.format == "json" {
		env := envelope{OK: false, Command: intent.command, ProjectPath: intent.projectPath, Result: nil, Warnings: []app.Diagnostic{}, Errors: []app.Diagnostic{{Code: projectLockedCode, Message: message, Severity: "error"}}}
		if err := printEnvelope(stdout, "json", env); err != nil {
			fmt.Fprintf(stderr, "failed to write output: %v\n", err)
			return exitGeneralError
		}
	} else {
		fmt.Fprintln(stderr, message)
	}
	return exitConflict
}
