// Package server exposes the Vibe bridge as an MCP server.
package server

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/LorenzFon/VibeAmp/internal/vibe"
)

const (
	delegateDescription = `Delegate a coding, refactoring, or analysis task to Mistral Vibe, Mistral's coding agent. Vibe runs in the shared workspace and its usage counts against the connected Mistral plan's Vibe Code quota.

Use it for work worth handing to a second agent: implementing a feature, refactoring a module, or analyzing and reviewing code. Pick the task:
- "code": implements the change and may run shell commands. Never commits or pushes.
- "refactor": changes code without changing behavior, and updates callers and tests.
- "analyze": read-only. Vibe gets no file-editing and no shell tools, cannot search the repository, and reads only the files you pass in paths. Directories in paths are expanded into a file list. Vibe reports findings with file and line references.

Pass paths to focus the run on specific files; analyze depends on them. The result contains Vibe's answer, the session id, token usage and cost, and the files the working tree changed. To continue a delegation, call again with session_id.`

	usageDescription = `Report the Vibe bridge's state and what it has consumed: the Vibe CLI version, how it is authenticated, the workspace, and the runs, tokens, and cost this bridge recorded today, in the last 7 days, and in total.

Use it to check that the bridge is wired up and to see how much of the Mistral Vibe Code quota this bridge used. The remaining plan quota is shown in the Mistral console under Code > Vibe; Vibe has no headless endpoint for it.`
)

type bridge struct {
	runner *vibe.Runner
}

// New builds the MCP server with the delegate and usage tools.
func New(runner *vibe.Runner, version string) *mcp.Server {
	b := &bridge{runner: runner}
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "vibe",
		Title:   "Mistral Vibe bridge",
		Version: version,
	}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "vibe_delegate",
		Title:       "Delegate to Mistral Vibe",
		Description: delegateDescription,
	}, b.delegate)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "vibe_usage",
		Title:       "Vibe bridge usage",
		Description: usageDescription,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, b.usage)
	return server
}

type delegateInput struct {
	Task             string   `json:"task" jsonschema:"code implements a change, refactor keeps behavior unchanged, analyze is read-only"`
	Prompt           string   `json:"prompt" jsonschema:"what Vibe should do, in enough detail to work independently"`
	Paths            []string `json:"paths,omitempty" jsonschema:"files or directories to focus on, relative to the working directory"`
	Workdir          string   `json:"workdir,omitempty" jsonschema:"subdirectory of the workspace to work in; defaults to the workspace root"`
	Model            string   `json:"model,omitempty" jsonschema:"Vibe model alias, such as mistral-medium-3.5; defaults to the bridge setting"`
	Thinking         string   `json:"thinking,omitempty" jsonschema:"thinking level: off, low, medium, high, xhigh, or max"`
	MaxTurns         int      `json:"max_turns,omitempty" jsonschema:"assistant turn cap between 1 and 60; defaults to 12"`
	TimeLimitSeconds int      `json:"time_limit_seconds,omitempty" jsonschema:"wall-clock cap in seconds between 30 and 3600; defaults to 900"`
	SessionID        string   `json:"session_id,omitempty" jsonschema:"resume this Vibe session and continue its conversation"`
}

type delegateOutput struct {
	Answer          string     `json:"answer"`
	Task            string     `json:"task"`
	SessionID       string     `json:"session_id"`
	Model           string     `json:"model,omitempty"`
	Outcome         string     `json:"outcome,omitempty"`
	StopReason      string     `json:"stop_reason,omitempty"`
	Usage           vibe.Usage `json:"usage"`
	CostUSD         float64    `json:"cost_usd"`
	Steps           int        `json:"steps"`
	DurationSeconds float64    `json:"duration_seconds"`
	ToolCalls       int        `json:"tool_calls"`
	DeniedTools     []string   `json:"denied_tools,omitempty"`
	ChangedFiles    []string   `json:"changed_files,omitempty"`
	DiffStat        string     `json:"diff_stat,omitempty"`
	Warnings        []string   `json:"warnings,omitempty"`
}

func (b *bridge) delegate(ctx context.Context, _ *mcp.CallToolRequest, in delegateInput) (*mcp.CallToolResult, delegateOutput, error) {
	task, err := vibe.ParseTask(in.Task)
	if err != nil {
		return nil, delegateOutput{}, err
	}
	res, err := b.runner.Run(ctx, vibe.Request{
		Task:      task,
		Prompt:    in.Prompt,
		Paths:     in.Paths,
		Workdir:   in.Workdir,
		Model:     in.Model,
		Thinking:  in.Thinking,
		MaxTurns:  in.MaxTurns,
		TimeLimit: time.Duration(in.TimeLimitSeconds) * time.Second,
		SessionID: in.SessionID,
	})
	out := delegateOutput{
		Answer:          res.Answer,
		Task:            string(res.Task),
		SessionID:       res.SessionID,
		Model:           res.Model,
		Outcome:         res.Outcome,
		StopReason:      res.StopReason,
		Usage:           res.Usage,
		CostUSD:         res.CostUSD,
		Steps:           res.Steps,
		DurationSeconds: res.Duration.Seconds(),
		ToolCalls:       res.ToolCalls,
		DeniedTools:     res.DeniedTools,
		ChangedFiles:    res.ChangedFiles,
		DiffStat:        res.DiffStat,
		Warnings:        res.Warnings,
	}
	if err != nil {
		return nil, out, err
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: formatResult(res)}},
	}, out, nil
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
	if res.SessionID != "" {
		meta += " · session `" + res.SessionID + "`"
	}
	if res.Model != "" {
		meta += " · " + res.Model
	}
	meta += " · " + res.Duration.Round(time.Second).String()
	b.WriteString(meta)
	b.WriteString("\n")

	if res.Usage.TotalTokens > 0 {
		fmt.Fprintf(&b, "tokens %d in / %d out · $%.4f", res.Usage.InputTokens, res.Usage.OutputTokens, res.CostUSD)
	} else {
		fmt.Fprintf(&b, "cost $%.4f", res.CostUSD)
	}
	if res.ToolCalls > 0 {
		fmt.Fprintf(&b, " · %d tool calls", res.ToolCalls)
	}
	if res.Outcome != "" {
		b.WriteString(" · ")
		b.WriteString(res.Outcome)
	}
	b.WriteString("\n")

	if len(res.ChangedFiles) > 0 {
		b.WriteString("changed: ")
		b.WriteString(joinFiles(res.ChangedFiles, 12))
		if res.DiffStat != "" {
			b.WriteString("\n\n```\n")
			b.WriteString(res.DiffStat)
			b.WriteString("\n```")
		}
		b.WriteString("\n")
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
