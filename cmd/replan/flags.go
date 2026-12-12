package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kogriv/replan/internal/app"
	"github.com/kogriv/replan/internal/domain"
)

type repeatedStringFlag []string

func (values *repeatedStringFlag) String() string { return strings.Join(*values, ",") }

func (values *repeatedStringFlag) Set(value string) error {
	*values = append(*values, value)
	return nil
}

func newCLIFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.Func("bindings", "path to a read-only OpenProject private bindings layer (overrides REPLAN_OPENPROJECT_BINDINGS_LAYER)", func(value string) error {
		return os.Setenv("REPLAN_OPENPROJECT_BINDINGS_LAYER", value)
	})
	return fs
}

// setCommandUsage gives a command's own help the same positional synopsis as
// the general usage list while keeping flag definitions in one place.
func setCommandUsage(fs *flag.FlagSet, synopsis string) {
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: %s\n\nFlags:\n", synopsis)
		fs.PrintDefaults()
	}
}

func refuseBindingsOutputInsideProject(command, projectPath, outputPath string, stdout, stderr *os.File) (int, bool) {
	if !bindingsLayerActive() || !pathInsideProject(projectPath, outputPath) {
		return exitSuccess, false
	}
	env := envelope{
		OK:          false,
		Command:     command,
		ProjectPath: projectPath,
		Warnings:    []app.Diagnostic{},
		Errors: []app.Diagnostic{{
			Code:     bindingsOutputCode,
			Message:  "the read-only OpenProject bindings layer cannot write output inside the project; choose an output path outside the project, drop --bindings, or unset REPLAN_OPENPROJECT_BINDINGS_LAYER",
			Severity: "error",
		}},
	}
	if err := printEnvelope(stdout, "json", env); err != nil {
		fmt.Fprintf(stderr, "failed to write output: %v\n", err)
		return exitGeneralError, true
	}
	return exitInvalidUsage, true
}

func refuseScenarioReportWrite(command, projectPath, scenarioID, outputPath string, stdout, stderr *os.File) (int, bool) {
	if scenarioID == "" || !pathInsideProject(projectPath, outputPath) {
		return exitSuccess, false
	}
	env := envelope{
		OK:          false,
		Command:     command,
		ProjectPath: projectPath,
		Warnings:    []app.Diagnostic{},
		Errors: []app.Diagnostic{{
			Code:     "scenario_report_write",
			Message:  "a scenario report is a what-if and cannot be written inside the project as the plan; choose an output path outside the project",
			Severity: "error",
			Target:   app.Target{Kind: "scenario", ID: scenarioID},
		}},
	}
	if err := printEnvelope(stdout, "json", env); err != nil {
		fmt.Fprintf(stderr, "failed to write output: %v\n", err)
		return exitGeneralError, true
	}
	return exitInvalidUsage, true
}

// refuseBindingsExportInsideProject checks export files, whose relative paths
// resolve against the working directory rather than the project.
func refuseBindingsExportInsideProject(command, projectPath string, stdout, stderr *os.File, paths ...string) (int, bool) {
	for _, path := range paths {
		if path == "" {
			continue
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			absolute = path
		}
		if code, done := refuseBindingsOutputInsideProject(command, projectPath, absolute, stdout, stderr); done {
			return code, true
		}
	}
	return exitSuccess, false
}

func pathInsideProject(projectPath, outputPath string) bool {
	projectAbs, err := filepath.Abs(projectPath)
	if err != nil {
		return false
	}
	outputAbs := outputPath
	if !filepath.IsAbs(outputAbs) {
		outputAbs = filepath.Join(projectAbs, outputAbs)
	}
	outputAbs, err = filepath.Abs(outputAbs)
	if err != nil {
		return false
	}
	projectResolved := resolvePathWithExistingAncestor(projectAbs)
	outputResolved := resolvePathWithExistingAncestor(outputAbs)
	rel, err := filepath.Rel(projectResolved, outputResolved)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolvePathWithExistingAncestor follows symlinks through the nearest
// existing ancestor and rejoins any suffix that the write has not created
// yet. A dangling link is read directly so its target still counts. A path
// that cannot be resolved stays lexical, so an unreadable component does not
// hide a path that is already inside the project by name.
func resolvePathWithExistingAncestor(path string) string {
	return resolvePathWithExistingAncestorDepth(filepath.Clean(path), 0)
}

func resolvePathWithExistingAncestorDepth(cleaned string, depth int) string {
	if depth > 64 {
		return cleaned
	}
	var missing []string
	current := cleaned
	for {
		info, err := os.Lstat(current)
		if err == nil {
			if resolved, evalErr := filepath.EvalSymlinks(current); evalErr == nil {
				return joinMissing(resolved, missing)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				target, readErr := os.Readlink(current)
				if readErr != nil {
					return cleaned
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(current), target)
				}
				return resolvePathWithExistingAncestorDepth(joinMissing(target, missing), depth+1)
			}
			return cleaned
		}
		if !errors.Is(err, os.ErrNotExist) {
			return cleaned
		}
		parent := filepath.Dir(current)
		if parent == current {
			return cleaned
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

func joinMissing(resolved string, missing []string) string {
	for i := len(missing) - 1; i >= 0; i-- {
		resolved = filepath.Join(resolved, missing[i])
	}
	return filepath.Clean(resolved)
}

// parseCommandFlags keeps flag package output on the channel that matches the
// result: help on stdout with exit 0, every other parse error on stderr with
// exit 8. Buffering avoids flag.Parse writing help to stderr before it returns
// flag.ErrHelp.
func parseCommandFlags(fs *flag.FlagSet, args []string, stdout, stderr *os.File) (int, bool) {
	var output bytes.Buffer
	fs.SetOutput(&output)
	err := fs.Parse(args)
	if err == nil {
		return exitSuccess, false
	}
	target := stderr
	code := exitInvalidUsage
	if errors.Is(err, flag.ErrHelp) {
		target = stdout
		code = exitSuccess
	}
	_, _ = target.Write(output.Bytes())
	return code, true
}

// Planning reads and artifact publishers require a settled journal. Read the
// actual bound values, including defaults and the last assignment to -p/--project.
func parsePlanningFlags(fs *flag.FlagSet, args []string, stdout, stderr *os.File) (*projectWriteLock, int, bool) {
	if code, done := parseCommandFlags(fs, args, stdout, stderr); done {
		return nil, code, true
	}
	project := fs.Lookup("project").Value.String()
	if project == "" {
		project = "."
	}
	format := "csv" // export csv has no format flag
	if f := fs.Lookup("format"); f != nil {
		format = strings.ToLower(f.Value.String())
	}
	intent := projectWriteIntent{command: fs.Name(), projectPath: project, format: format, clean: true}
	switch fs.Name() {
	case "report weekly":
		intent.write = fs.Lookup("write").Value.(flag.Getter).Get().(bool)
	case "report dashboard":
		output := fs.Lookup("output").Value.String()
		intent.write = output != "" && pathInsideProject(project, output)
	case "export json", "export csv", "export taskjuggler":
		for _, name := range []string{"output", "manifest"} {
			output := fs.Lookup(name).Value.String()
			if output != "" && pathInsideProjectFromWorkingDirectory(project, output) {
				intent.write = true
			}
		}
	case "taskjuggler run":
		output := strings.TrimSpace(fs.Lookup("output-dir").Value.String())
		intent.write = output == "" || pathInsideProjectFromWorkingDirectory(project, output)
	}
	intent.write = intent.write && !bindingsLayerActive()
	lock, code := lockProjectCommand(stdout, stderr, intent)
	return lock, code, code != exitSuccess
}

func addProjectFormatFlags(fs *flag.FlagSet, defaultFormat string) (*string, *string) {
	projectPath := fs.String("project", ".", "path to RePlan project")
	fs.StringVar(projectPath, "p", ".", "path to RePlan project")
	format := fs.String("format", defaultFormat, "output format: json, markdown, text")
	return projectPath, format
}

func splitSinglePositional(args []string, fs *flag.FlagSet) (string, []string) {
	positional := ""
	filtered := make([]string, 0, len(args))
	expectFlagValue := false
	for i, arg := range args {
		if expectFlagValue {
			filtered = append(filtered, arg)
			expectFlagValue = false
			continue
		}
		if arg == "--" {
			filtered = append(filtered, arg)
			if positional == "" && i+1 < len(args) {
				positional = args[i+1]
				filtered = append(filtered, args[i+2:]...)
				return positional, filtered
			}
			continue
		}
		if isFlagToken(arg) {
			filtered = append(filtered, arg)
			name, hasInlineValue := flagName(arg)
			if !hasInlineValue && flagRequiresValue(fs, name) {
				expectFlagValue = true
			}
			continue
		}
		if positional == "" {
			positional = arg
			continue
		}
		filtered = append(filtered, arg)
	}
	return positional, filtered
}

func isFlagToken(arg string) bool {
	return strings.HasPrefix(arg, "-") && arg != "-"
}

func flagName(arg string) (string, bool) {
	name := strings.TrimLeft(arg, "-")
	if i := strings.Index(name, "="); i >= 0 {
		return name[:i], true
	}
	return name, false
}

func flagRequiresValue(fs *flag.FlagSet, name string) bool {
	flagValue := fs.Lookup(name)
	if flagValue == nil {
		return false
	}
	boolFlag, ok := flagValue.Value.(interface{ IsBoolFlag() bool })
	return !ok || !boolFlag.IsBoolFlag()
}

func positionalArg(leading string, fs *flag.FlagSet) string {
	if leading != "" {
		return leading
	}
	if fs.NArg() == 0 {
		return ""
	}
	return fs.Arg(0)
}

func requireSinglePositional(fs *flag.FlagSet, leading, command, argument, projectPath, format string, required bool, stdout, stderr *os.File) (string, int, bool) {
	value := positionalArg(leading, fs)
	extra := fs.Args()
	if leading == "" && len(extra) > 0 {
		extra = extra[1:]
	}
	if required && value == "" {
		return "", printPositionalUsageError(stdout, stderr, format, command, projectPath, "missing_argument", fmt.Sprintf("%s needs the %s argument", command, strings.Trim(argument, "<>[]"))), true
	}
	if len(extra) > 0 {
		return "", printPositionalUsageError(stdout, stderr, format, command, projectPath, "unexpected_argument", fmt.Sprintf("%s got unexpected argument %q", command, extra[0])), true
	}
	return value, exitSuccess, false
}

func requireSinglePositionalOrFlag(fs *flag.FlagSet, leading, flagValue, command, argument, flagName, projectPath, format string, stdout, stderr *os.File) (string, int, bool) {
	positionalValue := positionalArg(leading, fs)
	extra := fs.Args()
	if leading == "" && len(extra) > 0 {
		extra = extra[1:]
	}
	if len(extra) > 0 {
		return "", printPositionalUsageError(stdout, stderr, format, command, projectPath, "unexpected_argument", fmt.Sprintf("%s got unexpected argument %q", command, extra[0])), true
	}
	if positionalValue != "" && flagValue != "" && positionalValue != flagValue {
		message := fmt.Sprintf("%s got conflicting values: positional argument %q and --%s %q", command, positionalValue, flagName, flagValue)
		return "", printPositionalUsageError(stdout, stderr, format, command, projectPath, "conflicting_argument", message), true
	}
	if positionalValue != "" {
		return positionalValue, exitSuccess, false
	}
	if flagValue != "" {
		return flagValue, exitSuccess, false
	}
	message := fmt.Sprintf("%s needs the %s as the argument or with --%s", command, strings.Trim(argument, "<>[]"), flagName)
	return "", printPositionalUsageError(stdout, stderr, format, command, projectPath, "missing_argument", message), true
}

func printPositionalUsageError(stdout, stderr *os.File, format, command, projectPath, code, message string) int {
	env := envelope{
		OK:          false,
		Command:     command,
		ProjectPath: projectPath,
		Result:      nil,
		Warnings:    []app.Diagnostic{},
		Errors: []app.Diagnostic{{
			Code:     code,
			Message:  message,
			Severity: "error",
		}},
	}
	if err := printEnvelope(stdout, strings.ToLower(format), env); err != nil {
		fmt.Fprintf(stderr, "failed to write output: %v\n", err)
		return exitGeneralError
	}
	return exitInvalidUsage
}

// validISOWeek reports whether week is a well-formed ISO week label such as
// 2026-W31. An empty string is not well-formed; callers that treat an empty
// week as "use the project default" must check emptiness separately.
func validISOWeek(week string) bool {
	_, _, ok := domain.ISOWeekRange(week)
	return ok
}

// printInvalidWeek emits a stable JSON envelope for a malformed --week value and
// returns the invalid-usage exit code.
func printInvalidWeek(stdout *os.File, command, projectPath, week string) int {
	env := envelope{
		OK:          false,
		Command:     command,
		ProjectPath: projectPath,
		Warnings:    []app.Diagnostic{},
		Errors: []app.Diagnostic{{
			Code:     "invalid_week",
			Message:  fmt.Sprintf("week %q is not a valid ISO week label; expected YYYY-Www such as 2026-W31", week),
			Severity: "error",
		}},
	}
	_ = printEnvelope(stdout, "json", env)
	return exitInvalidUsage
}
