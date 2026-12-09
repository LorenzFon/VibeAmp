package vibe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// entry is one journal record from `vibe --output streaming` or `json`. Message records carry
// a role; effect records carry the tool call instead.
type entry struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Role      string `json:"role"`
	SessionID string `json:"sessionId"`
	Content   []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Detail struct {
		ToolName string `json:"toolName"`
	} `json:"detail"`
	State struct {
		Status         string `json:"status"`
		Decision       string `json:"decision"`
		ApprovalSource string `json:"approvalSource"`
	} `json:"state"`
}

type exportFile struct {
	Outcome     string       `json:"outcome"`
	StopReason  *string      `json:"stop_reason"`
	Error       *string      `json:"error"`
	SessionID   string       `json:"session_id"`
	Usage       Usage        `json:"usage"`
	CostUSD     float64      `json:"cost_usd"`
	Steps       int          `json:"steps"`
	ExitCode    int          `json:"exit_code"`
	VibeVersion string       `json:"vibe_version"`
	Config      exportConfig `json:"config"`
}

type exportConfig struct {
	ActiveModel string `json:"active_model"`
}

// parseMessages reads the journal Vibe prints: a JSON array (`--output json`)
// or one entry per line (`--output streaming`). A line that repeats an entry
// id replaces the earlier version of that entry.
func parseMessages(data []byte) []entry {
	data = []byte(strings.TrimSpace(string(data)))
	if len(data) == 0 {
		return nil
	}
	if data[0] == '[' {
		var entries []entry
		if err := json.Unmarshal(data, &entries); err != nil {
			return nil
		}
		return entries
	}
	var entries []entry
	index := map[string]int{}
	for _, line := range strings.Split(string(data), "\n") {
		var e entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if i, ok := index[e.ID]; ok && e.ID != "" {
			entries[i] = e
			continue
		}
		index[e.ID] = len(entries)
		entries = append(entries, e)
	}
	return entries
}

// progressWriter reports tool names without forwarding command lines or file content.
type progressWriter struct {
	report  func(string)
	partial []byte
}

func (w *progressWriter) Write(p []byte) (int, error) {
	w.partial = append(w.partial, p...)
	for {
		i := bytes.IndexByte(w.partial, '\n')
		if i < 0 {
			return len(p), nil
		}
		var e entry
		if json.Unmarshal(w.partial[:i], &e) == nil && e.Type == "effect" && e.Detail.ToolName != "" {
			w.report(e.Detail.ToolName)
		}
		w.partial = w.partial[i+1:]
	}
}

func applyMessages(result Result, entries []entry) Result {
	denied := map[string]bool{}
	for _, e := range entries {
		if e.SessionID != "" {
			result.SessionID = e.SessionID
		}
		switch {
		case e.Type == "message" && e.Role == "assistant":
			var parts []string
			for _, c := range e.Content {
				if c.Type == "text" && strings.TrimSpace(c.Text) != "" {
					parts = append(parts, c.Text)
				}
			}
			if len(parts) > 0 {
				// Resumed sessions replay the whole conversation; the last
				// assistant message is the answer to this run.
				result.Answer = strings.Join(parts, "\n")
			}
		case e.Type == "effect":
			result.ToolCalls++
			if e.State.Decision != "" && e.State.Decision != "execute" {
				denied[e.Detail.ToolName] = true
			}
		}
	}
	for name := range denied {
		result.DeniedTools = append(result.DeniedTools, name)
	}
	sort.Strings(result.DeniedTools)
	if len(result.DeniedTools) > 0 {
		msg := fmt.Sprintf("vibe was denied these tool calls: %s", strings.Join(result.DeniedTools, ", "))
		if result.Task == TaskAnalyze {
			msg += " (analysis is read-only; pass more paths if the answer lacks context)"
		}
		result.Warnings = append(result.Warnings, msg)
	}
	return result
}

func applyExport(result Result, exp exportFile) Result {
	if exp.SessionID != "" {
		result.SessionID = exp.SessionID
	}
	if exp.Config.ActiveModel != "" {
		result.Model = exp.Config.ActiveModel
	}
	if exp.Usage.TotalTokens > 0 || exp.Usage.InputTokens > 0 || exp.Usage.OutputTokens > 0 {
		result.Usage = exp.Usage
	}
	result.CostUSD = exp.CostUSD
	result.Steps = exp.Steps
	if exp.Outcome != "" {
		result.Outcome = exp.Outcome
	}
	if exp.StopReason != nil && *exp.StopReason != "" {
		result.StopReason = *exp.StopReason
		result.Warnings = append(result.Warnings, "vibe stopped early: "+*exp.StopReason)
	}
	if exp.Error != nil && *exp.Error != "" {
		result.Warnings = append(result.Warnings, "vibe reported: "+*exp.Error)
	}
	if result.Outcome == "" && result.Answer != "" {
		result.Outcome = "finished"
	}
	return result
}
