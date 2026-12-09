// Package server exposes the Vibe bridge as an MCP server.
package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/LorenzFon/VibeAmp/internal/vibe"
)

const (
	analyzeDescription = `Asks Mistral Vibe, a second coding agent, to read code in the bridge workspace and answer a question about it, such as a review, an explanation, a bug hunt, or a design assessment. Read-only: Vibe reads files and lists directories, but cannot edit files, run commands, or search file contents, so name the files or directories to start from in paths. Vibe answers with findings and file:line references.

The call waits for the result. Pass its session_id back with the same workdir to ask a follow-up.`

	codeDescription = `Hands an implementation or refactoring task to Mistral Vibe, a second coding agent. Vibe edits files in the bridge workspace and may run shell commands such as builds and tests. Use it for a self-contained change that Vibe can carry out from the prompt alone, such as implementing a described feature, writing tests, or a mechanical refactor. Set refactor to true when behavior must stay unchanged.

Vibe is instructed to leave edits uncommitted. Review the working tree before building on the result. Only one vibe_code run can be active at a time.

The call waits for the result. If Vibe stops at a limit, inspect the partial changes and resume using the returned session_id and the same workdir.`

	usageDescription = `Reports the bridge's state: the Vibe CLI version, how it authenticates, the workspace that paths are relative to, whether it is read-only, how many delegations are running, and the runs, tokens, and cost this bridge recorded today, in the last 7 days, and in total.

Use it to check that the bridge works before a first delegation, or to see how much of the Mistral plan's Vibe allowance this bridge used. The remaining plan quota is only shown in the Mistral console under Code > Vibe.`
)

type bridge struct {
	runner *vibe.Runner
}

// New builds the MCP server. A read-only bridge does not offer vibe_code.
func New(runner *vibe.Runner, version string) *mcp.Server {
	b := &bridge{runner: runner}
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "vibe",
		Title:   "Mistral Vibe bridge",
		Version: version,
	}, nil)
	defaults := fmt.Sprintf("Omit for the bridge default (%d turns, %d seconds).", orDefault(runner.MaxTurns, 12), int(orDefaultDuration(runner.TimeLimit, 15*time.Minute).Seconds()))

	mcp.AddTool(server, &mcp.Tool{
		Name:        "vibe_analyze",
		Title:       "Analyze code with Mistral Vibe",
		Description: analyzeDescription,
		InputSchema: inputSchema[analyzeInput](defaults),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, b.analyze)
	if !runner.ReadOnly {
		mcp.AddTool(server, &mcp.Tool{
			Name:        "vibe_code",
			Title:       "Change code with Mistral Vibe",
			Description: codeDescription,
			InputSchema: inputSchema[codeInput](defaults),
			Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true)},
		}, b.code)
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "vibe_usage",
		Title:       "Vibe bridge status and usage",
		Description: usageDescription,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: ptr(false)},
	}, b.usage)
	return server
}

// runOptions are the inputs both delegation tools share.
type runOptions struct {
	Workdir          string `json:"workdir,omitempty" jsonschema:"subdirectory of the bridge workspace to run in, such as services/api; omit to use the workspace root"`
	SessionID        string `json:"session_id,omitempty" jsonschema:"session_id from an earlier vibe_analyze or vibe_code result, to continue that conversation; omit to start a new session"`
	Model            string `json:"model,omitempty" jsonschema:"Vibe model alias, such as mistral-medium-3.5; omit for the bridge default; ignored when resuming a session"`
	Thinking         string `json:"thinking,omitempty" jsonschema:"how much the model thinks before answering; omit for the model default"`
	MaxTurns         int    `json:"max_turns,omitempty" jsonschema:"cap on Vibe's assistant turns, 1 to 60"`
	TimeLimitSeconds int    `json:"time_limit_seconds,omitempty" jsonschema:"wall-clock cap in seconds, 30 to 3600; when it is reached, Vibe stops and the result holds a session_id to resume"`
}

type analyzeInput struct {
	Prompt string   `json:"prompt" jsonschema:"the question, written for an agent that has not seen this conversation: what to look at, what to look for, and what the answer should contain"`
	Paths  []string `json:"paths,omitempty" jsonschema:"files or directories to read first, relative to workdir, such as [\"internal/server\", \"go.mod\"]; directories are expanded into a file list"`
	runOptions
}

type codeInput struct {
	Prompt   string   `json:"prompt" jsonschema:"the task, written for an agent that has not seen this conversation: the goal, the relevant files and constraints, and how to verify the change"`
	Paths    []string `json:"paths,omitempty" jsonschema:"files or directories to focus on, relative to workdir"`
	Refactor bool     `json:"refactor,omitempty" jsonschema:"true when behavior must stay unchanged: Vibe preserves public interfaces and updates callers and tests"`
	runOptions
}

// inputSchema infers a tool's input schema and adds what struct tags cannot
// express: the thinking levels Vibe accepts and the configured defaults.
func inputSchema[T any](defaults string) *jsonschema.Schema {
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		panic(err)
	}
	schema.Properties["prompt"].MinLength = ptr(1)
	schema.Properties["thinking"].Description += ". Standard levels: off, low, medium, high, xhigh, max."
	schema.Properties["max_turns"].Minimum, schema.Properties["max_turns"].Maximum = ptr(1.0), ptr(60.0)
	schema.Properties["time_limit_seconds"].Minimum, schema.Properties["time_limit_seconds"].Maximum = ptr(30.0), ptr(3600.0)
	for _, name := range []string{"max_turns", "time_limit_seconds"} {
		if p := schema.Properties[name]; p != nil {
			p.Description += ". " + defaults
		}
	}
	return schema
}

type runOutput struct {
	Answer          string     `json:"answer"`
	Task            string     `json:"task"`
	SessionID       string     `json:"session_id"`
	Model           string     `json:"model,omitempty"`
	Outcome         string     `json:"outcome,omitempty"`
	StopReason      string     `json:"stop_reason,omitempty"`
	Usage           vibe.Usage `json:"usage"`
	CostUSD         float64    `json:"cost_usd"`
	DurationSeconds float64    `json:"duration_seconds"`
	ToolCalls       int        `json:"tool_calls"`
	ChangedFiles    []string   `json:"changed_files,omitempty"`
	Warnings        []string   `json:"warnings,omitempty"`
}

func (b *bridge) analyze(ctx context.Context, req *mcp.CallToolRequest, in analyzeInput) (*mcp.CallToolResult, runOutput, error) {
	return b.run(ctx, req, vibe.TaskAnalyze, in.Prompt, in.Paths, in.runOptions)
}

func (b *bridge) code(ctx context.Context, req *mcp.CallToolRequest, in codeInput) (*mcp.CallToolResult, runOutput, error) {
	task := vibe.TaskCode
	if in.Refactor {
		task = vibe.TaskRefactor
	}
	return b.run(ctx, req, task, in.Prompt, in.Paths, in.runOptions)
}

func (b *bridge) run(ctx context.Context, req *mcp.CallToolRequest, task vibe.Task, prompt string, paths []string, opts runOptions) (*mcp.CallToolResult, runOutput, error) {
	vreq := vibe.Request{
		Task:      task,
		Prompt:    prompt,
		Paths:     paths,
		Workdir:   opts.Workdir,
		Model:     opts.Model,
		Thinking:  opts.Thinking,
		MaxTurns:  opts.MaxTurns,
		TimeLimit: time.Duration(opts.TimeLimitSeconds) * time.Second,
		SessionID: opts.SessionID,
	}
	stop := reportProgress(ctx, req, &vreq)
	res, err := b.runner.Run(ctx, vreq)
	stop()
	out := runOutput{
		Answer:          res.Answer,
		Task:            string(res.Task),
		SessionID:       res.SessionID,
		Model:           res.Model,
		Outcome:         res.Outcome,
		StopReason:      res.StopReason,
		Usage:           res.Usage,
		CostUSD:         res.CostUSD,
		DurationSeconds: res.Duration.Seconds(),
		ToolCalls:       res.ToolCalls,
		ChangedFiles:    res.ChangedFiles,
		Warnings:        res.Warnings,
	}
	if err != nil {
		var runErr *vibe.RunError
		if errors.As(err, &runErr) {
			if task != vibe.TaskAnalyze {
				err = fmt.Errorf("%w\nInspect the working tree before retrying; the run may have edited files.", err)
			}
			if res.SessionID != "" {
				err = fmt.Errorf("%w\nResume with session_id %q and the same workdir.", err, res.SessionID)
			}
		}
		return nil, runOutput{}, err
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: formatResult(res)}},
	}, out, nil
}

const heartbeat = 15 * time.Second

// reportProgress sends MCP progress notifications while a run lasts, when the
// client asked for them with a progress token: one per tool call Vibe
// completes, and a heartbeat with the elapsed time so clients that reset
// their timeout on progress keep waiting. The returned func stops it.
func reportProgress(ctx context.Context, req *mcp.CallToolRequest, vreq *vibe.Request) func() {
	if req == nil || req.Session == nil || req.Params == nil {
		return func() {}
	}
	token := req.Params.GetProgressToken()
	if token == nil {
		return func() {}
	}
	progressCtx, cancel := context.WithCancel(ctx)
	steps := make(chan string, 1)
	vreq.Progress = func(step string) {
		select {
		case steps <- step:
		default: // A slow client must not block Vibe's stdout.
		}
	}
	count := 0
	started := time.Now()
	task := vreq.Task
	notify := func(step string) {
		count++
		msg := fmt.Sprintf("vibe %s running for %s", task, time.Since(started).Round(time.Second))
		if step != "" {
			msg += " · " + step
		}
		_ = req.Session.NotifyProgress(progressCtx, &mcp.ProgressNotificationParams{
			ProgressToken: token,
			Progress:      float64(count),
			Message:       msg,
		})
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(heartbeat)
		defer ticker.Stop()
		notify("started")
		for progressCtx.Err() == nil {
			select {
			case <-progressCtx.Done():
				return
			case step := <-steps:
				notify(step)
			case <-ticker.C:
				notify("")
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (b *bridge) usage(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, vibe.UsageReport, error) {
	report := b.runner.Usage(ctx)
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: report.Summarize()}},
	}, report, nil
}

func formatResult(res vibe.Result) string {
	var b strings.Builder
	answer := strings.TrimSpace(res.Answer)
	if answer == "" {
		answer = "Vibe finished without an answer."
	}
	b.WriteString(answer)
	b.WriteString("\n\n---\n")

	meta := fmt.Sprintf("vibe %s", res.Task)
	if res.Model != "" {
		meta += " · " + res.Model
	}
	meta += " · " + res.Duration.Round(time.Second).String()
	if res.Usage.TotalTokens > 0 {
		meta += fmt.Sprintf(" · tokens %d in / %d out", res.Usage.InputTokens, res.Usage.OutputTokens)
	}
	meta += fmt.Sprintf(" · $%.4f", res.CostUSD)
	if res.Outcome != "" {
		meta += " · " + res.Outcome
	}
	b.WriteString(meta)
	b.WriteString("\n")
	if res.SessionID != "" {
		b.WriteString("session_id `" + res.SessionID + "` (pass it back to continue this conversation)\n")
	}

	if len(res.ChangedFiles) > 0 {
		b.WriteString("changed, uncommitted: ")
		b.WriteString(joinFiles(res.ChangedFiles, 12))
		b.WriteString("\n")
	} else if res.Task != vibe.TaskAnalyze && len(res.Warnings) == 0 {
		b.WriteString("no Git changes detected\n")
	}
	for _, warning := range res.Warnings {
		b.WriteString("warning: ")
		b.WriteString(warning)
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func joinFiles(files []string, max int) string {
	if len(files) <= max {
		return strings.Join(files, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(files[:max], ", "), len(files)-max)
}

func ptr[T any](v T) *T { return &v }

func orDefault(v, fallback int) int {
	if v > 0 {
		return v
	}
	return fallback
}

func orDefaultDuration(v, fallback time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return fallback
}
