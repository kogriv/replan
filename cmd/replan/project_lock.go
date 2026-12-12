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
	write       bool
	command     string
	projectPath string
	format      string
	clean       bool // Require a settled journal even for exclusive artifact publication.
}

// Only real state writes recover. Ordinary previews (including live imports)
// stay unlocked. Planning previews instead require a consistent read.
func lockProjectMutation(command, projectPath, format string, write bool, stdout, stderr *os.File) (*projectWriteLock, int) {
	intent := projectWriteIntent{command: command, projectPath: projectPath, format: strings.ToLower(format), write: write && !bindingsLayerActive()}
	if !intent.write {
		switch command {
		case "estimate calibrate", "estimate apply", "tracking suggest", "taskjuggler import-result":
			intent.clean = true
		default:
			return nil, exitSuccess
		}
	}
	return lockProjectCommand(stdout, stderr, intent)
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
