// Package vibe runs the Mistral Vibe Code CLI in programmatic mode and reports
// what a run produced.
package vibe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Task is the kind of work a delegation asks Vibe to carry out.
type Task string

const (
	// TaskCode implements a change in the working tree.
	TaskCode Task = "code"
	// TaskRefactor changes code without changing its behavior.
	TaskRefactor Task = "refactor"
	// TaskAnalyze inspects code without editing files or running shell commands.
	TaskAnalyze Task = "analyze"
)

// ParseTask validates a task name coming from a tool call.
func ParseTask(s string) (Task, error) {
	switch t := Task(strings.ToLower(strings.TrimSpace(s))); t {
	case TaskCode, TaskRefactor, TaskAnalyze:
		return t, nil
	default:
		return "", fmt.Errorf("unknown task %q: use code, refactor, or analyze", s)
	}
}

// ErrReadOnly is returned when a writing task is requested from a bridge that
// runs with VIBE_READ_ONLY enabled.
var ErrReadOnly = errors.New("this bridge runs read-only (VIBE_READ_ONLY): only analyze tasks are allowed")

// Runner executes the Vibe CLI inside a workspace.
type Runner struct {
	// Bin is the vibe executable. Defaults to "vibe".
	Bin string
	// Workspace is the root the bridge may work in. Workdirs resolve inside it.
	Workspace string
	// Home is Vibe's config and credential directory (VIBE_HOME).
	Home string
	// StateDir holds the usage ledger and temporary run directories.
	StateDir string
	// Model is the default model alias for new sessions.
	Model string
	// ReadOnly refuses tasks that may modify the workspace.
	ReadOnly bool
	// MaxTurns is the default assistant turn cap.
	MaxTurns int
	// TimeLimit is the default wall-clock cap for one run.
	TimeLimit time.Duration
	// MaxConcurrent caps simultaneous runs. Zero means 5.
	MaxConcurrent int

	once    sync.Once
	slots   chan struct{}
	writeMu sync.Mutex
}

// ErrBusy is returned when the bridge is already running its maximum number of
// delegations, or a writing run is active in the workspace. The two cases
// wrap it with their own next step.
var ErrBusy = errors.New("vibe bridge is busy")

var (
	errSlotsFull   = fmt.Errorf("%w: all run slots (VIBE_MAX_CONCURRENT) are in use; retry when a running delegation has returned", ErrBusy)
	errWriteActive = fmt.Errorf("%w: another vibe_code run is changing the workspace; retry after it returns, or use vibe_analyze, which can run alongside it", ErrBusy)
)

func (r *Runner) initSlots() {
	r.once.Do(func() {
		n := r.MaxConcurrent
		if n <= 0 {
			n = 5
		}
		r.slots = make(chan struct{}, n)
	})
}

// running reports how many delegations hold a run slot right now.
func (r *Runner) running() int {
	r.initSlots()
	return len(r.slots)
}

// acquire reserves a run slot, and the workspace write lock for tasks that
// edit files. It fails fast instead of queueing, so clients get an answer.
func (r *Runner) acquire(task Task) (release func(), err error) {
	r.initSlots()
	select {
	case r.slots <- struct{}{}:
	default:
		return nil, errSlotsFull
	}
	if task == TaskAnalyze {
		return func() { <-r.slots }, nil
	}
	if !r.writeMu.TryLock() {
		<-r.slots
		return nil, errWriteActive
	}
	return func() { r.writeMu.Unlock(); <-r.slots }, nil
}

// Request describes one delegation to Vibe.
type Request struct {
	Task      Task
	Prompt    string
	Paths     []string
	Workdir   string
	Model     string
	Thinking  string
	MaxTurns  int
	TimeLimit time.Duration
	SessionID string
	// Progress, when set, receives tool names from Vibe's streaming journal.
	Progress func(string)
}

// Usage is the token usage Vibe reports for a run.
type Usage struct {
	InputTokens       int `json:"input_tokens"`
	OutputTokens      int `json:"output_tokens"`
	CachedInputTokens int `json:"cached_input_tokens,omitempty"`
	TotalTokens       int `json:"total_tokens"`
}

// Result is everything one Vibe run produced.
type Result struct {
	Task         Task
	Answer       string
	SessionID    string
	Model        string
	Usage        Usage
	CostUSD      float64
	Steps        int
	Outcome      string
	StopReason   string
	ToolCalls    int
	DeniedTools  []string
	ChangedFiles []string
	Duration     time.Duration
	Warnings     []string
}

// RunError reports a run that failed before producing a usable result.
type RunError struct {
	ExitCode int
	Stderr   string
	Err      error
}

func (e *RunError) Error() string {
	detail := e.Stderr
	if detail == "" && e.Err != nil {
		detail = e.Err.Error()
	}
	if detail == "" {
		detail = "no output"
	}
	msg := fmt.Sprintf("vibe exited with code %d: %s", e.ExitCode, detail)
	if hint := runErrorHint(e.Stderr); hint != "" {
		msg += " (" + hint + ")"
	}
	return msg
}

func (e *RunError) Unwrap() error { return e.Err }

func runErrorHint(stderr string) string {
	s := strings.ToLower(stderr)
	switch {
	case strings.Contains(s, "session not found"):
		return "check session_id, workdir and the Vibe home volume; omit session_id to start a new session"
	case strings.Contains(s, "missing") && strings.Contains(s, "api_key"):
		return "set MISTRAL_API_KEY to a key from chat.mistral.ai/code/extensions"
	case strings.Contains(s, "unauthorized"), strings.Contains(s, "401"), strings.Contains(s, "invalid api key"):
		return "the Mistral API key was rejected; create a new one under Code > Vibe CLI"
	default:
		return ""
	}
}

// Run executes one Vibe session and returns its answer and metrics.
func (r *Runner) Run(ctx context.Context, req Request) (Result, error) {
	if err := r.validate(req); err != nil {
		return Result{}, err
	}
	release, err := r.acquire(req.Task)
	if err != nil {
		return Result{}, err
	}
	defer release()
	workdir, err := r.resolveWorkdir(req.Workdir)
	if err != nil {
		return Result{}, err
	}
	if err := validatePaths(req.Paths); err != nil {
		return Result{}, err
	}
	turns, limit, err := r.limits(req)
	if err != nil {
		return Result{}, err
	}
	runsDir := filepath.Join(r.StateDir, "vibe-mcp", "runs")
	if err := os.MkdirAll(runsDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("create run directory: %w", err)
	}
	runDir, err := os.MkdirTemp(runsDir, "run-")
	if err != nil {
		return Result{}, fmt.Errorf("create run directory: %w", err)
	}
	defer os.RemoveAll(runDir)

	prompt := buildPrompt(req, workdir)
	exportDir := filepath.Join(runDir, "export")

	// Let Vibe stop itself at the time limit and write its export, then give it
	// a grace period before the process is killed.
	runCtx, cancel := context.WithTimeout(ctx, limit+90*time.Second)
	defer cancel()

	args := r.args(req, workdir, exportDir, turns, limit)
	cmd := exec.CommandContext(runCtx, r.Bin, args...)
	cmd.Dir = workdir
	// Let Vibe stop like --time-limit does, so it can write its export and a
	// resumable session instead of losing the run to SIGKILL.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 30 * time.Second
	cmd.Env = childEnv(os.Environ())
	// The prompt goes through stdin (`vibe -p` without text, as documented).
	// That keeps it out of argv: no flag parsing of a leading "-", no NUL or
	// size limit, and no exposure in process listings.
	cmd.Stdin = strings.NewReader(prompt)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	if req.Progress != nil {
		cmd.Stdout = io.MultiWriter(&stdout, &progressWriter{report: req.Progress})
	}
	cmd.Stderr = &stderr

	before := snapshotWorktree(workdir)
	started := time.Now()
	runErr := cmd.Run()
	result := Result{Task: req.Task, Duration: time.Since(started)}

	export, _ := readExport(exportDir)
	messages := parseMessages(stdout.Bytes())
	result = applyMessages(result, messages)
	result = applyExport(result, export)
	after := snapshotWorktree(workdir)
	changed := changedSince(before, after)
	result.ChangedFiles = displayFiles(workdir, after.root, changed)
	if after.root == "" && req.Task != TaskAnalyze {
		result.Warnings = append(result.Warnings, "workspace is not a git repository; changed files are not reported")
	}
	if runErr != nil && result.Outcome == "" {
		result.Outcome = "failed"
	}

	exitCode := 0
	if runErr != nil {
		exitCode = -1
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
	}
	record := RunRecord{
		Time:            started.UTC(),
		Task:            string(req.Task),
		SessionID:       result.SessionID,
		Model:           result.Model,
		Outcome:         result.Outcome,
		InputTokens:     result.Usage.InputTokens,
		OutputTokens:    result.Usage.OutputTokens,
		TotalTokens:     result.Usage.TotalTokens,
		CostUSD:         result.CostUSD,
		DurationSeconds: result.Duration.Seconds(),
		ExitCode:        exitCode,
	}
	if runErr != nil {
		record.Error = trimStderr(stderr.String())
	}
	if err := r.record(record); err != nil {
		result.Warnings = append(result.Warnings, "could not write usage ledger: "+err.Error())
	}

	if runErr != nil {
		// A run that hit a limit still leaves an answer and a resumable
		// session, so report it as a result instead of an error.
		if exitCode == 3 && result.SessionID != "" {
			result.Warnings = append(result.Warnings, "vibe stopped before finishing; resume with the session_id to continue")
			return result, nil
		}
		// A cancelled context (client timeout or stop) may also have produced
		// a session through the SIGTERM handler.
		if result.SessionID != "" && (ctx.Err() != nil || runCtx.Err() != nil) {
			result.Warnings = append(result.Warnings, "vibe was stopped; resume with the session_id to continue")
			return result, nil
		}
		return result, &RunError{ExitCode: exitCode, Stderr: trimStderr(stderr.String()), Err: runErr}
	}
	return result, nil
}

func (r *Runner) validate(req Request) error {
	if _, err := ParseTask(string(req.Task)); err != nil {
		return err
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return errors.New("prompt is required")
	}
	if r.ReadOnly && req.Task != TaskAnalyze {
		return ErrReadOnly
	}
	if req.MaxTurns < 0 {
		return errors.New("max_turns must not be negative")
	}
	if req.TimeLimit < 0 {
		return errors.New("time_limit_seconds must not be negative")
	}
	return nil
}

func (r *Runner) limits(req Request) (turns int, limit time.Duration, err error) {
	turns = req.MaxTurns
	if turns == 0 {
		turns = r.MaxTurns
	}
	if turns == 0 {
		turns = 12
	}
	if turns > 60 {
		turns = 60
	}
	limit = req.TimeLimit
	if limit == 0 {
		limit = r.TimeLimit
	}
	if limit == 0 {
		limit = 15 * time.Minute
	}
	if limit < 30*time.Second {
		return 0, 0, errors.New("time_limit_seconds must be at least 30")
	}
	if limit > time.Hour {
		return 0, 0, errors.New("time_limit_seconds must be at most 3600")
	}
	return turns, limit, nil
}

func (r *Runner) resolveWorkdir(rel string) (string, error) {
	root, err := filepath.EvalSymlinks(r.Workspace)
	if err != nil {
		return "", fmt.Errorf("workspace %s: %w", r.Workspace, err)
	}
	candidate := root
	if rel != "" {
		if filepath.IsAbs(rel) {
			return "", fmt.Errorf("workdir %q must be relative to the workspace", rel)
		}
		candidate = filepath.Join(root, rel)
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("workdir %q: %w", rel, err)
	}
	if resolved != root && !strings.HasPrefix(resolved, root+string(os.PathSeparator)) {
		return "", fmt.Errorf("workdir %q is outside the workspace", rel)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("workdir %q: %w", rel, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workdir %q is not a directory", rel)
	}
	return resolved, nil
}

// childEnv hides the bridge's own bearer token from Vibe. It is not a hard
// boundary: a code run can still read the container's files and processes.
func childEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, "VIBE_MCP_TOKEN=") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// validatePaths keeps prompt paths inside the workdir: Vibe would otherwise
// treat an absolute or ../ path as a hint to work outside the repository.
func validatePaths(paths []string) error {
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if filepath.IsAbs(p) {
			return fmt.Errorf("path %q must be relative to the working directory", p)
		}
		cleaned := filepath.Clean(p)
		if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("path %q is outside the working directory", p)
		}
	}
	return nil
}

func (r *Runner) args(req Request, workdir, exportDir string, turns int, limit time.Duration) []string {
	args := []string{
		"--workdir", workdir,
		// One journal entry per line, so tool calls can be reported as
		// progress while the run is still going.
		"--output", "streaming",
		"--output-dir", exportDir,
		"--max-turns", strconv.Itoa(turns),
		"--time-limit", strconv.Itoa(int(limit.Seconds())),
	}
	if model := firstNonEmpty(req.Model, r.Model); model != "" {
		args = append(args, "--model", model)
	}
	if thinking := strings.TrimSpace(req.Thinking); thinking != "" {
		args = append(args, "--thinking", thinking)
	}
	if req.SessionID != "" {
		args = append(args, "--resume", req.SessionID)
	}
	switch req.Task {
	case TaskCode, TaskRefactor:
		// Trusting the folder lets Vibe load project configuration and skills.
		// Analyze runs untrusted on purpose: a repository's .vibe/config.toml
		// can start MCP servers and must not run during a read-only task.
		args = append(args, "--trust", "--auto-approve")
	case TaskAnalyze:
		// read_file stays available; edits and shell commands do not.
		for _, tool := range []string{"edit", "write_file", "bash"} {
			args = append(args, "--disabled-tools", tool)
		}
		args = append(args, "--approval-policy", "ask")
	}
	// Headless mode: `vibe -p` reads the prompt from stdin. It comes last so
	// the optional -p value cannot swallow another flag.
	return append(args, "-p")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func buildPrompt(req Request, workdir string) string {
	var b strings.Builder
	b.WriteString(taskInstructions[req.Task])
	b.WriteString("\n\nWorking directory: ")
	b.WriteString(workdir)
	if len(req.Paths) > 0 {
		b.WriteString("\nFocus on: ")
		b.WriteString(strings.Join(req.Paths, ", "))
		if req.Task == TaskAnalyze {
			if files, truncated := focusFiles(workdir, req.Paths); len(files) > 0 {
				b.WriteString("\n\nFiles under the focus paths")
				if truncated {
					b.WriteString(" (first 200; pass narrower paths to see more)")
				}
				b.WriteString(":")
				for _, file := range files {
					b.WriteString("\n- ")
					b.WriteString(file)
				}
			}
		}
	}
	b.WriteString("\n\nTask:\n")
	b.WriteString(strings.TrimSpace(req.Prompt))
	b.WriteString("\n")
	return b.String()
}

const maxFocusFiles = 200

// focusFiles expands the analyze paths into a file list, because Vibe has no
// search tool once the shell is disabled. Heavy generated directories are
// skipped and the list is capped.
func focusFiles(workdir string, paths []string) ([]string, bool) {
	skip := map[string]bool{
		".git": true, ".amp": true, "node_modules": true, "vendor": true,
		"bin": true, "dist": true, "build": true, "target": true,
		"__pycache__": true, ".venv": true, "venv": true, ".next": true, "coverage": true,
	}
	seen := map[string]bool{}
	var files []string
	truncated := false
	add := func(rel string) bool {
		if seen[rel] {
			return true
		}
		if len(files) >= maxFocusFiles {
			truncated = true
			return false
		}
		seen[rel] = true
		files = append(files, rel)
		return true
	}

	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		abs := filepath.Join(workdir, filepath.FromSlash(p))
		info, err := os.Stat(abs)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			if rel, err := filepath.Rel(workdir, abs); err == nil {
				add(filepath.ToSlash(rel))
			}
			continue
		}
		_ = filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if path != abs && skip[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(workdir, path)
			if err != nil {
				return nil
			}
			if !add(filepath.ToSlash(rel)) {
				return filepath.SkipAll
			}
			return nil
		})
	}
	sort.Strings(files)
	return files, truncated
}

var taskInstructions = map[Task]string{
	TaskCode: `You are the implementation agent for this repository. Carry the task out directly in the working tree.
- Make the changes yourself instead of only describing them.
- Follow the conventions of the surrounding code and any AGENTS.md.
- Run the relevant build, tests, or linters when the repository provides them.
- Do not commit, push, or rewrite git history.
- Finish with a short summary of what changed and how you verified it.`,
	TaskRefactor: `You are the refactoring agent for this repository. Refactor as described while keeping behavior unchanged.
- Preserve public interfaces, error behavior, and observable output unless the task explicitly changes them.
- Update callers and tests in the same change.
- Run the relevant tests or build when the repository provides them.
- Do not commit, push, or rewrite git history.
- Finish with a summary of the refactor and the behavior you deliberately preserved.`,
	TaskAnalyze: `You are the analysis agent for this repository. Work read-only.
- You cannot edit files, run commands, or search file contents. Read files with read_file; read_file on a directory lists its entries.
- Start with the files the task names. If you could not find a file you needed, name it in your answer instead of guessing at its contents.
- Cite files and line numbers for every important claim.
- Separate verified findings from assumptions and open questions.
- Finish with concrete, prioritized recommendations.`,
}

func trimStderr(s string) string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Reading API keys from the system keyring") {
			continue
		}
		lines = append(lines, line)
	}
	out := strings.Join(lines, "\n")
	const max = 4000
	if len(out) > max {
		out = "…" + out[len(out)-max:]
	}
	return out
}

type fileState struct {
	status  string
	size    int64
	modTime time.Time
}

type worktree struct {
	root  string
	files map[string]fileState
}

type statusEntry struct {
	status string
	path   string
}

// parseStatusZ reads `git status --porcelain=v1 -z` output. Rename and copy
// entries carry the new path first and the source path in the next field.
func parseStatusZ(data []byte) []statusEntry {
	parts := bytes.Split(data, []byte{0})
	var entries []statusEntry
	for i := 0; i < len(parts); i++ {
		part := parts[i]
		if len(part) < 4 {
			continue
		}
		status := string(part[:2])
		path := string(part[3:])
		if status[0] == 'R' || status[0] == 'C' {
			i++
		}
		if path != "" {
			entries = append(entries, statusEntry{status: status, path: path})
		}
	}
	return entries
}

// snapshotWorktree records which files git reports as dirty, so a run only
// reports the files it touched even when the tree was already dirty. Paths are
// relative to the repository root, where git reports them.
func snapshotWorktree(dir string) worktree {
	wt := worktree{files: map[string]fileState{}}
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return wt
	}
	wt.root = strings.TrimSpace(string(out))
	if wt.root == "" {
		return wt
	}
	status, err := exec.Command("git", "-C", wt.root, "status", "--porcelain", "-z", "--untracked-files=all").Output()
	if err != nil {
		return wt
	}
	for _, entry := range parseStatusZ(status) {
		state := fileState{status: entry.status}
		if info, err := os.Stat(filepath.Join(wt.root, filepath.FromSlash(entry.path))); err == nil && info.Mode().IsRegular() {
			state.size, state.modTime = info.Size(), info.ModTime()
		}
		wt.files[entry.path] = state
	}

	return wt
}

func changedSince(before, after worktree) []string {
	var files []string
	for name, state := range after.files {
		prev, existed := before.files[name]
		if !existed || prev.status != state.status || prev.size != state.size || !prev.modTime.Equal(state.modTime) {
			files = append(files, name)
		}
	}
	sort.Strings(files)
	return files
}

// displayFiles turns repository-root paths into paths relative to the workdir
// the caller chose.
func displayFiles(workdir, root string, files []string) []string {
	if root == "" {
		return nil
	}
	out := make([]string, 0, len(files))
	for _, file := range files {
		rel, err := filepath.Rel(workdir, filepath.Join(root, filepath.FromSlash(file)))
		if err != nil {
			rel = file
		}
		out = append(out, filepath.ToSlash(rel))
	}
	return out
}

func readExport(dir string) (exportFile, error) {
	var exp exportFile
	data, err := os.ReadFile(filepath.Join(dir, "export.json"))
	if err != nil {
		return exp, err
	}
	err = json.Unmarshal(data, &exp)
	return exp, err
}
