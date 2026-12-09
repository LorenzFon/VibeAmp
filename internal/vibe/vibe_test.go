package vibe

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseTask(t *testing.T) {
	for _, name := range []string{"code", "refactor", "analyze", "ANALYZE", " refactor "} {
		if _, err := ParseTask(name); err != nil {
			t.Errorf("ParseTask(%q) = %v, want nil", name, err)
		}
	}
	if _, err := ParseTask("review"); err == nil {
		t.Fatal("ParseTask(review) = nil error, want error")
	}
}

func TestResolveWorkdir(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Workspace: root}

	got, err := r.resolveWorkdir("pkg")
	if err != nil {
		t.Fatalf("resolveWorkdir(pkg): %v", err)
	}
	if got != filepath.Join(root, "pkg") {
		t.Fatalf("resolveWorkdir(pkg) = %q", got)
	}
	if _, err := r.resolveWorkdir(""); err != nil {
		t.Fatalf("resolveWorkdir(root): %v", err)
	}
	if _, err := r.resolveWorkdir("../"); err == nil {
		t.Fatal("resolveWorkdir(../) = nil error, want escape error")
	}
	if _, err := r.resolveWorkdir(root); err == nil {
		t.Fatal("resolveWorkdir(absolute) = nil error, want error")
	}
	if _, err := r.resolveWorkdir("missing"); err == nil {
		t.Fatal("resolveWorkdir(missing) = nil error, want error")
	}
}

func TestArgsAnalyzeIsReadOnly(t *testing.T) {
	r := &Runner{Bin: "vibe", Model: "mistral-medium-3.5"}
	args := r.args(Request{Task: TaskAnalyze, Prompt: "x"}, "/w", "/e", 5, time.Minute)
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--disabled-tools edit", "--disabled-tools write_file", "--disabled-tools bash", "--approval-policy ask",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("analyze args missing %q: %s", want, joined)
		}
	}
	for _, unwanted := range []string{"--auto-approve", "--trust"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("analyze args must not contain %q: %s", unwanted, joined)
		}
	}
}

func TestArgsCodeAutoApproves(t *testing.T) {
	r := &Runner{Bin: "vibe"}
	args := r.args(Request{Task: TaskCode, Prompt: "x", SessionID: "s1", Thinking: "high"}, "/w", "/e", 5, time.Minute)
	joined := strings.Join(args, " ")
	for _, want := range []string{"--auto-approve", "--trust", "--resume s1", "--thinking high", "--output streaming", "-p"} {
		if !strings.Contains(joined, want) {
			t.Errorf("code args missing %q: %s", want, joined)
		}
	}
}

func TestArgsKeepPromptOutOfArgv(t *testing.T) {
	r := &Runner{Bin: "vibe"}
	args := r.args(Request{Task: TaskAnalyze, Prompt: "--trust"}, "/w", "/e", 5, time.Minute)
	if args[len(args)-1] != "-p" {
		t.Fatalf("args must end with a bare -p, got %v", args[len(args)-2:])
	}
}

func TestAcquireLimitsConcurrencyAndWrites(t *testing.T) {
	r := &Runner{MaxConcurrent: 2}
	a, err := r.acquire(TaskAnalyze)
	if err != nil {
		t.Fatal(err)
	}
	w, err := r.acquire(TaskCode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.acquire(TaskAnalyze); !errors.Is(err, ErrBusy) {
		t.Fatalf("third run = %v, want ErrBusy", err)
	}
	a()
	if _, err := r.acquire(TaskRefactor); !errors.Is(err, ErrBusy) {
		t.Fatalf("second writer = %v, want ErrBusy", err)
	}
	// The failed writer must not leak its slot.
	b, err := r.acquire(TaskAnalyze)
	if err != nil {
		t.Fatalf("slot leaked after failed writer: %v", err)
	}
	b()
	w()
	c, err := r.acquire(TaskCode)
	if err != nil {
		t.Fatalf("writer after release = %v", err)
	}
	c()
}

func TestRunRejectsReadOnlyWrites(t *testing.T) {
	r := &Runner{Workspace: t.TempDir(), ReadOnly: true}
	_, err := r.Run(t.Context(), Request{Task: TaskCode, Prompt: "change it"})
	if !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Run(code) on read-only bridge = %v, want ErrReadOnly", err)
	}
	_, err = r.Run(t.Context(), Request{Task: TaskAnalyze, Prompt: ""})
	if err == nil {
		t.Fatal("Run without prompt = nil error, want error")
	}
}

func TestChildEnvHidesBridgeToken(t *testing.T) {
	got := strings.Join(childEnv([]string{"A=1", "VIBE_MCP_TOKEN=secret", "B=2"}), ",")
	if got != "A=1,B=2" {
		t.Fatalf("childEnv = %q", got)
	}
}

func TestValidatePaths(t *testing.T) {
	for _, ok := range [][]string{{"internal/server"}, {"a/../b"}, {""}, nil} {
		if err := validatePaths(ok); err != nil {
			t.Errorf("validatePaths(%v) = %v, want nil", ok, err)
		}
	}
	for _, bad := range [][]string{{"/etc/passwd"}, {"../outside"}, {"a/../../outside"}} {
		if err := validatePaths(bad); err == nil {
			t.Errorf("validatePaths(%v) = nil, want error", bad)
		}
	}
}

func TestBuildPromptCarriesRulesAndPaths(t *testing.T) {
	got := buildPrompt(Request{Task: TaskRefactor, Prompt: "split the parser", Paths: []string{"internal/parser"}}, "/workspace")
	for _, want := range []string{"refactoring agent", "internal/parser", "split the parser", "Do not commit"} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt missing %q:\n%s", want, got)
		}
	}
}

func TestParseMessages(t *testing.T) {
	// Copied from a real `vibe --output json` run: a user message, a tool
	// effect, and the assistant answer.
	data := []byte(`[
	  {"type":"message","role":"user","sessionId":"s-1","content":[{"type":"text","text":"Read main.rs"}]},
	  {"type":"effect","sessionId":"s-1","detail":{"toolName":"file_system.read_file"},"state":{"status":"completed","decision":"execute"}},
	  {"type":"effect","sessionId":"s-1","detail":{"toolName":"file_system.bash"},"state":{"status":"denied","decision":"deny"}},
	  {"type":"message","role":"assistant","sessionId":"s-1","content":[{"type":"text","text":"first"},{"type":"text","text":"second"}]}
	]`)
	entries := parseMessages(data)
	if len(entries) != 4 {
		t.Fatalf("parseMessages = %d entries, want 4", len(entries))
	}
	res := applyMessages(Result{}, entries)
	if res.SessionID != "s-1" {
		t.Errorf("session = %q", res.SessionID)
	}
	if res.Answer != "first\nsecond" {
		t.Errorf("answer = %q", res.Answer)
	}
	if res.ToolCalls != 2 {
		t.Errorf("tool calls = %d, want 2", res.ToolCalls)
	}
	if len(res.DeniedTools) != 1 || res.DeniedTools[0] != "file_system.bash" {
		t.Errorf("denied = %v", res.DeniedTools)
	}
}

func TestParseMessagesStreamingKeepsLatestEntry(t *testing.T) {
	// --output streaming prints one entry per line; a repeated id is an
	// update of the same entry and must not count twice.
	data := []byte(`{"id":"e1","type":"effect","sessionId":"s","detail":{"toolName":"file_system.bash"},"state":{"status":"running"}}
{"id":"a1","type":"message","role":"assistant","sessionId":"s","content":[{"type":"text","text":"draft"}]}
{"id":"e1","type":"effect","sessionId":"s","detail":{"toolName":"file_system.bash"},"state":{"status":"failed","decision":"deny"}}
{"id":"a2","type":"message","role":"assistant","sessionId":"s","content":[{"type":"text","text":"final"}]}
`)
	res := applyMessages(Result{Task: TaskAnalyze}, parseMessages(data))
	if res.Answer != "final" || res.ToolCalls != 1 {
		t.Errorf("answer = %q, tool calls = %d; want final and 1", res.Answer, res.ToolCalls)
	}
	if len(res.DeniedTools) != 1 || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "pass more paths") {
		t.Errorf("denied = %v, warnings = %v", res.DeniedTools, res.Warnings)
	}
}

func TestProgressWriterReportsEffectsAcrossWrites(t *testing.T) {
	var got []string
	w := &progressWriter{report: func(s string) { got = append(got, s) }}
	line := `{"id":"e1","type":"effect","detail":{"toolName":"file_system.read_file","display":{"summary":"Reading main.go"}}}` + "\n"
	msg := `{"id":"m1","type":"message","role":"assistant"}` + "\n"
	// A line split across writes must be reported once, when it completes.
	w.Write([]byte(line[:20]))
	w.Write([]byte(line[20:] + msg))
	if len(got) != 1 || got[0] != "file_system.read_file" {
		t.Fatalf("progress = %q", got)
	}
}

func TestApplyExportPrefersExportSession(t *testing.T) {
	reason := "max_turns"
	msg := "budget reached"
	res := applyExport(Result{Answer: "hi"}, exportFile{
		Outcome:    "stopped",
		StopReason: &reason,
		Error:      &msg,
		SessionID:  "s-2",
		Usage:      Usage{InputTokens: 3, OutputTokens: 4, TotalTokens: 7},
		CostUSD:    0.01,
		Config:     exportConfig{ActiveModel: "mistral-medium-3.5"},
	})
	if res.SessionID != "s-2" || res.Model != "mistral-medium-3.5" || res.Usage.TotalTokens != 7 {
		t.Fatalf("applyExport = %+v", res)
	}
	if res.StopReason != "max_turns" || len(res.Warnings) != 2 {
		t.Fatalf("stop reason/warnings = %q / %v", res.StopReason, res.Warnings)
	}
}

func TestTrimStderrDropsKeyringNoise(t *testing.T) {
	got := trimStderr("Reading API keys from the system keyring (set them as environment variables to skip this)\nError: Missing MOCK_API_KEY\n")
	if got != "Error: Missing MOCK_API_KEY" {
		t.Fatalf("trimStderr = %q", got)
	}
}

func TestSummarize(t *testing.T) {
	report := UsageReport{
		Version:   "vibe 3.2.1",
		Auth:      "MISTRAL_API_KEY environment variable",
		Workspace: "/workspace",
		Today:     Totals{Runs: 2, InputTokens: 10, OutputTokens: 5},
		Note:      "note",
	}
	got := report.Summarize()
	for _, want := range []string{"vibe 3.2.1", "MISTRAL_API_KEY", "today", "2 runs", "note"} {
		if !strings.Contains(got, want) {
			t.Errorf("Summarize missing %q:\n%s", want, got)
		}
	}
}

func TestChangedSince(t *testing.T) {
	repo := t.TempDir()
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.email=t@e", "-c", "user.name=t", "add", "."},
		{"-c", "user.email=t@e", "-c", "user.name=t", "commit", "--allow-empty", "-qm", "init"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	// A tracked file that is already dirty before the run and is edited again
	// must be reported even though its status code stays the same.
	if err := os.WriteFile(filepath.Join(sub, "a.txt"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "add", "sub/a.txt").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	if out, err := exec.Command("git", "-C", repo, "-c", "user.email=t@e", "-c", "user.name=t", "commit", "-qm", "add a").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(sub, "a.txt"), []byte("dirty"), 0o644); err != nil {
		t.Fatal(err)
	}

	before := snapshotWorktree(sub)
	if err := os.WriteFile(filepath.Join(sub, "a.txt"), []byte("dirty and longer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sub, "newdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "newdir", "x.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	after := snapshotWorktree(sub)
	got := changedSince(before, after)
	want := []string{"sub/a.txt", "sub/newdir/x.txt"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("changedSince = %v, want %v", got, want)
	}
	if shown := displayFiles(sub, after.root, got); strings.Join(shown, ",") != "a.txt,newdir/x.txt" {
		t.Fatalf("displayFiles = %v", shown)
	}

	// A file that was already dirty and untouched is not reported.
	first := snapshotWorktree(sub)
	second := snapshotWorktree(sub)
	if got := changedSince(first, second); len(got) != 0 {
		t.Fatalf("unchanged tree reported %v", got)
	}
}

func TestParseStatusZ(t *testing.T) {
	data := []byte("R  new name.go\x00old name.go\x00 M spaces.txt\x00?? dir/x.txt\x00")
	got := parseStatusZ(data)
	want := []statusEntry{
		{status: "R ", path: "new name.go"},
		{status: " M", path: "spaces.txt"},
		{status: "??", path: "dir/x.txt"},
	}
	if len(got) != len(want) {
		t.Fatalf("parseStatusZ = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestFocusFilesSkipsGeneratedDirs(t *testing.T) {
	workdir := t.TempDir()
	for _, file := range []string{"server.go", "sub/handler.go", ".git/config", "node_modules/pkg/index.js"} {
		path := filepath.Join(workdir, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, truncated := focusFiles(workdir, []string{".", "server.go"})
	if truncated {
		t.Fatal("small tree reported as truncated")
	}
	got := strings.Join(files, ",")
	if got != "server.go,sub/handler.go" {
		t.Fatalf("focusFiles = %s", got)
	}
}

func TestBuildPromptListsAnalyzeFiles(t *testing.T) {
	workdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workdir, "main.go"), []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}
	prompt := buildPrompt(Request{Task: TaskAnalyze, Prompt: "review it", Paths: []string{"."}}, workdir)
	for _, want := range []string{"Files under the focus paths", "- main.go", "cannot edit files"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestRunRecoversSessionAfterCancel(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "vibe")
	script := `#!/bin/sh
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--output-dir" ]; then out="$2"; shift; fi
  shift
done
trap 'mkdir -p "$out"; printf "%s" "{\"session_id\":\"sess-term\",\"outcome\":\"interrupted\"}" > "$out/export.json"; exit 3' TERM
while :; do sleep 1; done
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(dir, "workspace")
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{Bin: bin, Workspace: workspace, Home: dir, StateDir: dir}

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	res, err := runner.Run(ctx, Request{Task: TaskAnalyze, Prompt: "review"})
	if err != nil {
		t.Fatalf("cancelled run returned error: %v", err)
	}
	if res.SessionID != "sess-term" {
		t.Fatalf("session = %q, want the export written after SIGTERM", res.SessionID)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("cancelled run should warn that it can be resumed")
	}
}

// stdinEchoVibe is a stand-in CLI that writes its stdin to export.json's
// session id field, proving what reached the process.
func writeStdinStub(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "vibe")
	script := `#!/bin/sh
out=""; args="$*"
while [ $# -gt 0 ]; do
  if [ "$1" = "--output-dir" ]; then out="$2"; shift; fi
  shift
done
mkdir -p "$out"
prompt=$(cat | tr '\n' ' ' | tr -d '"')
printf '{"outcome":"finished","session_id":"s","usage":{"total_tokens":1}}' > "$out/export.json"
printf '[{"type":"message","role":"assistant","sessionId":"s","content":[{"type":"text","text":"ARGS[%s] STDIN[%s]"}]}]' "$args" "$prompt"
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestRunSendsPromptOnStdin(t *testing.T) {
	dir := t.TempDir()
	workspace := filepath.Join(dir, "workspace")
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Bin: writeStdinStub(t, dir), Workspace: workspace, Home: dir, StateDir: dir}

	// A leading dash, a NUL byte, and a prompt past any argv limit.
	for name, prompt := range map[string]string{
		"dash": "--trust now",
		"nul":  "before\x00after",
		"huge": strings.Repeat("y", 300<<10),
	} {
		t.Run(name, func(t *testing.T) {
			res, err := r.Run(t.Context(), Request{Task: TaskAnalyze, Prompt: prompt, SessionID: "prev"})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			argsPart, stdinPart, _ := strings.Cut(res.Answer, " STDIN[")
			if strings.Contains(argsPart, strings.TrimSpace(prompt[:6])) && name != "huge" {
				t.Errorf("prompt leaked into argv: %.200s", argsPart)
			}
			if !strings.Contains(argsPart, "--resume prev") || !strings.HasSuffix(argsPart, "-p") && !strings.Contains(argsPart, " -p]") {
				t.Errorf("argv = %.300s, want --resume and a bare -p", argsPart)
			}
			if !strings.Contains(stdinPart, "Task:") {
				t.Errorf("stdin did not carry the prompt: %.200s", stdinPart)
			}
			if name == "dash" && !strings.Contains(stdinPart, "--trust now") {
				t.Errorf("stdin = %.200s", stdinPart)
			}
		})
	}
}

func TestPromptNeverStartsWithDash(t *testing.T) {
	for _, task := range []Task{TaskCode, TaskRefactor, TaskAnalyze} {
		got := buildPrompt(Request{Task: task, Prompt: "-x"}, "/w")
		if got == "" || got[0] == '-' {
			t.Errorf("%s prompt starts with %q", task, got[:1])
		}
	}
}
