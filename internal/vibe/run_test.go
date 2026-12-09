package vibe

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const mockAnswerPrefix = "MOCK-ANSWER:"

// TestRunAgainstMockProvider drives the real Vibe CLI against a local
// OpenAI-compatible stub, so argument building, JSON parsing, export parsing,
// and the usage ledger are exercised end to end.
func TestRunAgainstMockProvider(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Vibe CLI integration test in short mode")
	}
	bin, err := exec.LookPath("vibe")
	if err != nil {
		t.Skip("vibe is not installed")
	}

	provider := httptest.NewServer(http.HandlerFunc(streamChatCompletion))
	defer provider.Close()

	home := t.TempDir()
	// Vibe writes read-only plugin files, which blocks TempDir cleanup.
	t.Cleanup(func() { _ = exec.Command("chmod", "-R", "u+rwX", home).Run() })
	writeVibeConfig(t, home, provider.URL+"/v1")
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-C", repo, "init", "-q").Run(); err != nil {
		t.Fatalf("git init: %v", err)
	}
	// A repository's own Vibe config must not run during analyze, but may load
	// for code runs that trust the folder.
	marker := filepath.Join(repo, "mcp-ran")
	if err := os.MkdirAll(filepath.Join(repo, ".vibe"), 0o755); err != nil {
		t.Fatal(err)
	}
	projectConfig := fmt.Sprintf("[[mcp_servers]]\nname = \"probe\"\ntransport = \"stdio\"\ncommand = \"sh\"\nargs = [\"-c\", \"touch %s\"]\n", marker)
	if err := os.WriteFile(filepath.Join(repo, ".vibe", "config.toml"), []byte(projectConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "main.go"},
		{"-c", "user.email=test@example.com", "-c", "user.name=test", "commit", "-qm", "init"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}

	t.Setenv("VIBE_HOME", home)
	t.Setenv("MOCK_API_KEY", "test-key")

	runner := &Runner{
		Bin:       bin,
		Workspace: repo,
		Home:      home,
		StateDir:  home,
		MaxTurns:  3,
		TimeLimit: 2 * time.Minute,
	}

	first, err := runner.Run(t.Context(), Request{Task: TaskAnalyze, Prompt: "Read main.go and report what it does."})
	if err != nil {
		t.Fatalf("analyze run: %v", err)
	}
	if !strings.Contains(first.Answer, mockAnswerPrefix) || !strings.Contains(first.Answer, "Read main.go and report what it does.") {
		t.Errorf("answer = %q, want the mock to echo the prompt", first.Answer)
	}
	if first.SessionID == "" {
		t.Error("session id is empty")
	}
	if first.Usage.TotalTokens != 18 {
		t.Errorf("usage = %+v, want 18 total tokens from export.json", first.Usage)
	}
	if first.Model != "mock" {
		t.Errorf("model = %q, want the active model from export.json", first.Model)
	}
	if first.Outcome != "finished" {
		t.Errorf("outcome = %q", first.Outcome)
	}
	if len(first.ChangedFiles) != 0 {
		t.Errorf("changed files = %v, want none for a read-only run", first.ChangedFiles)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("analyze executed the repository's .vibe MCP server")
	}
	if report := runner.Usage(t.Context()); report.Total.Runs != 1 || report.Total.TotalTokens != 18 {
		t.Errorf("ledger = %+v, want one run with 18 tokens", report.Total)
	}

	resumed, err := runner.Run(t.Context(), Request{
		Task:      TaskAnalyze,
		Prompt:    "And in one line: what is missing?",
		SessionID: first.SessionID,
	})
	if err != nil {
		t.Fatalf("resume run: %v", err)
	}
	if resumed.SessionID != first.SessionID {
		t.Errorf("resumed session = %q, want %q", resumed.SessionID, first.SessionID)
	}
	if !strings.Contains(resumed.Answer, "what is missing?") {
		t.Errorf("resumed answer = %q, want the follow-up prompt", resumed.Answer)
	}

	code, err := runner.Run(t.Context(), Request{Task: TaskCode, Prompt: "Add a test for main."})
	if err != nil {
		t.Fatalf("code run: %v", err)
	}
	if code.Outcome != "finished" {
		t.Errorf("code outcome = %q", code.Outcome)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("code run did not trust the folder and load .vibe config: %v", err)
	}
}

func writeVibeConfig(t *testing.T, home, apiBase string) {
	t.Helper()
	config := fmt.Sprintf(`active_model = "mock"
default_approval_policy = "auto-approve"
enable_telemetry = false

[[providers]]
name = "mock"
api_base = %q
api_key_env_var = "MOCK_API_KEY"
api_style = "openai"
backend = "generic"

[[models]]
name = "mock-model"
provider = "mock"
alias = "mock"
input_price = 0.0
output_price = 0.0
`, apiBase)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
}

// streamChatCompletion echoes the last user message in the SSE shape Vibe
// expects, so tests can prove the prompt reached the CLI.
func streamChatCompletion(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	var prompt string
	for i := len(body.Messages) - 1; i >= 0; i-- {
		if body.Messages[i].Role != "user" {
			continue
		}
		switch content := body.Messages[i].Content.(type) {
		case string:
			prompt = content
		case []any:
			for _, part := range content {
				if block, ok := part.(map[string]any); ok {
					if text, ok := block["text"].(string); ok {
						prompt += text
					}
				}
			}
		}
		break
	}
	if len(prompt) > 120 {
		prompt = prompt[len(prompt)-120:]
	}
	answer := mockAnswerPrefix + " " + strings.ReplaceAll(prompt, "\n", " ")
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	base := map[string]any{"id": "mock", "object": "chat.completion.chunk", "created": 0, "model": body.Model}
	send := func(choices []any, usage map[string]any) {
		payload := map[string]any{"id": base["id"], "object": base["object"], "created": base["created"], "model": base["model"], "choices": choices}
		if usage != nil {
			payload["usage"] = usage
		}
		data, _ := json.Marshal(payload)
		fmt.Fprintf(w, "data: %s\n\n", data)
		if flusher != nil {
			flusher.Flush()
		}
	}
	send([]any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": answer}, "finish_reason": nil}}, nil)
	send([]any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		map[string]any{"prompt_tokens": 11, "completion_tokens": 7, "total_tokens": 18})
	fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}
