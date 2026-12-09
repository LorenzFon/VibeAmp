package vibe

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// RunRecord is one line in the usage ledger.
type RunRecord struct {
	Time            time.Time `json:"time"`
	Task            string    `json:"task"`
	SessionID       string    `json:"session_id,omitempty"`
	Model           string    `json:"model,omitempty"`
	Outcome         string    `json:"outcome,omitempty"`
	InputTokens     int       `json:"input_tokens"`
	OutputTokens    int       `json:"output_tokens"`
	TotalTokens     int       `json:"total_tokens"`
	CostUSD         float64   `json:"cost_usd"`
	DurationSeconds float64   `json:"duration_seconds"`
	ExitCode        int       `json:"exit_code"`
	Error           string    `json:"error,omitempty"`
}

// Totals aggregates runs over a period.
type Totals struct {
	Runs         int     `json:"runs"`
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	TotalTokens  int     `json:"total_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

func (t *Totals) add(r RunRecord) {
	t.Runs++
	t.InputTokens += r.InputTokens
	t.OutputTokens += r.OutputTokens
	t.TotalTokens += r.TotalTokens
	t.CostUSD += r.CostUSD
}

// UsageReport describes the bridge's environment and recorded consumption.
type UsageReport struct {
	Version      string      `json:"version"`
	Auth         string      `json:"auth"`
	Workspace    string      `json:"workspace"`
	ReadOnly     bool        `json:"read_only"`
	DefaultModel string      `json:"default_model,omitempty"`
	Running      int         `json:"running"`
	MaxRunning   int         `json:"max_running"`
	Today        Totals      `json:"today"`
	Last7Days    Totals      `json:"last_7_days"`
	Total        Totals      `json:"total"`
	Recent       []RunRecord `json:"recent,omitempty"`
	Note         string      `json:"note"`
}

func (r *Runner) ledgerPath() string {
	return filepath.Join(r.StateDir, "vibe-mcp", "usage.jsonl")
}

func (r *Runner) record(rec RunRecord) error {
	path := r.ledgerPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return err
}

// Usage reports the CLI version, the credential source, and what this bridge
// has spent through `vibe -p`. Vibe exposes no headless endpoint for the
// remaining plan quota.
func (r *Runner) Usage(ctx context.Context) UsageReport {
	report := UsageReport{
		Version:      r.version(ctx),
		Auth:         r.credentialSource(),
		Workspace:    r.Workspace,
		ReadOnly:     r.ReadOnly,
		DefaultModel: r.Model,
		Running:      r.running(),
		MaxRunning:   cap(r.slots),
		Note: "Runs go through the Vibe CLI in headless mode (`vibe -p`) and count against the Vibe plan allowance. " +
			"Vibe has no headless endpoint for the remaining quota; see the plan gauge in the Mistral console under Code > Vibe. " +
			"These numbers cover runs of this bridge only.",
	}
	records := r.readLedger()
	now := time.Now().UTC()
	weekAgo := now.AddDate(0, 0, -7)
	for _, rec := range records {
		report.Total.add(rec)
		if rec.Time.UTC().After(weekAgo) {
			report.Last7Days.add(rec)
		}
		if rec.Time.UTC().Format("2006-01-02") == now.Format("2006-01-02") {
			report.Today.add(rec)
		}
	}
	for i := len(records) - 1; i >= 0 && len(report.Recent) < 5; i-- {
		report.Recent = append(report.Recent, records[i])
	}
	return report
}

func (r *Runner) version(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, r.Bin, "--version").Output()
	if err != nil {
		return "unavailable"
	}
	return strings.TrimSpace(string(out))
}

func (r *Runner) credentialSource() string {
	if os.Getenv("MISTRAL_API_KEY") != "" {
		return "MISTRAL_API_KEY environment variable"
	}
	if r.Home != "" {
		if data, err := os.ReadFile(filepath.Join(r.Home, ".env")); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "MISTRAL_API_KEY=") {
					return "vibe home .env"
				}
			}
		}
	}
	return "not configured"
}

func (r *Runner) readLedger() []RunRecord {
	f, err := os.Open(r.ledgerPath())
	if err != nil {
		return nil
	}
	defer f.Close()
	var records []RunRecord
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		var rec RunRecord
		if err := json.Unmarshal(scanner.Bytes(), &rec); err == nil {
			records = append(records, rec)
		}
	}
	return records
}

// Summarize renders the usage report for a tool result.
func (u UsageReport) Summarize() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s · auth %s\n", u.Version, u.Auth)
	fmt.Fprintf(&b, "workspace %s · read-only %s", u.Workspace, yesNo(u.ReadOnly))
	if u.DefaultModel != "" {
		fmt.Fprintf(&b, " · default model %s", u.DefaultModel)
	}
	fmt.Fprintf(&b, "\nrunning now %d of %d", u.Running, u.MaxRunning)
	b.WriteString("\n\n")
	row := func(label string, t Totals) {
		fmt.Fprintf(&b, "%-9s %3d runs  %d in / %d out tokens  $%.4f\n", label, t.Runs, t.InputTokens, t.OutputTokens, t.CostUSD)
	}
	row("today", u.Today)
	row("last 7d", u.Last7Days)
	row("total", u.Total)
	if len(u.Recent) > 0 {
		b.WriteString("\nrecent:\n")
		for _, rec := range u.Recent {
			fmt.Fprintf(&b, "- %s %s · %s · %d tokens · $%.4f\n",
				rec.Time.Format("2006-01-02 15:04"), rec.Task, rec.Outcome, rec.TotalTokens, rec.CostUSD)
		}
	}
	b.WriteString("\n")
	b.WriteString(u.Note)
	return b.String()
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}
