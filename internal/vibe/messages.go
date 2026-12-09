package vibe

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// entry is one journal record from `vibe --output json`. Message records carry
// a role; effect records carry the tool call instead.
type entry struct {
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

func parseMessages(data []byte) []entry {
	data = []byte(strings.TrimSpace(string(data)))
	if len(data) == 0 || data[0] != '[' {
		return nil
	}
	var entries []entry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil
	}
	return entries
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
		result.Warnings = append(result.Warnings,
			fmt.Sprintf("vibe was denied these tool calls: %s", strings.Join(result.DeniedTools, ", ")))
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
