package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/LorenzFon/VibeAmp/internal/vibe"
)

// fakeVibe answers like the CLI does, without calling a model.
const fakeVibe = `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "vibe 9.9.9"
  exit 0
fi
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--output-dir" ]; then out="$2"; shift; fi
  shift
done
mkdir -p "$out"
cat > "$out/export.json" <<'JSON'
{"outcome":"finished","session_id":"sess-test","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15},"cost_usd":0.002,"steps":2,"exit_code":0,"config":{"active_model":"mock"}}
JSON
cat <<'JSON'
[{"type":"message","role":"assistant","sessionId":"sess-test","content":[{"type":"text","text":"fake answer"}]}]
JSON
`

func newTestSession(t *testing.T, readOnly bool) (*mcp.ClientSession, *vibe.Runner) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "vibe")
	if err := os.WriteFile(bin, []byte(fakeVibe), 0o755); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(dir, "workspace")
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &vibe.Runner{
		Bin:       bin,
		Workspace: workspace,
		Home:      dir,
		StateDir:  dir,
		ReadOnly:  readOnly,
	}
	srv := New(runner, "test")

	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, runner
}

func TestToolsAreRegistered(t *testing.T) {
	cs, _ := newTestSession(t, false)
	var names []string
	for tool, err := range cs.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
		if tool.Description == "" {
			t.Errorf("tool %s has no description", tool.Name)
		}
		if tool.Name == "vibe_delegate" {
			schema, _ := json.Marshal(tool.InputSchema)
			for _, want := range []string{`"task"`, `"prompt"`, `"required"`} {
				if !strings.Contains(string(schema), want) {
					t.Errorf("delegate schema missing %s: %s", want, schema)
				}
			}
		}
	}
	if len(names) != 2 || names[0] != "vibe_delegate" || names[1] != "vibe_usage" {
		t.Fatalf("tools = %v", names)
	}
}

func TestDelegateReturnsAnswerAndMetrics(t *testing.T) {
	cs, _ := newTestSession(t, false)
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "vibe_delegate",
		Arguments: map[string]any{"task": "analyze", "prompt": "look at the code"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("tool error: %+v", res.Content)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{"fake answer", "session `sess-test`", "tokens 10 in / 5 out", "$0.0020"} {
		if !strings.Contains(text, want) {
			t.Errorf("result text missing %q:\n%s", want, text)
		}
	}
	out, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("structured content = %T", res.StructuredContent)
	}
	if out["session_id"] != "sess-test" || out["answer"] != "fake answer" {
		t.Errorf("structured content = %v", out)
	}
	usage, _ := json.Marshal(out["usage"])
	if !strings.Contains(string(usage), `"total_tokens":15`) {
		t.Errorf("usage = %s", usage)
	}
}

func TestDelegateRejectsUnknownTask(t *testing.T) {
	cs, _ := newTestSession(t, false)
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "vibe_delegate",
		Arguments: map[string]any{"task": "review", "prompt": "x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatalf("unknown task was accepted: %+v", res.Content)
	}
	if text := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, "unknown task") {
		t.Errorf("error text = %q", text)
	}
}

func TestDelegateReadOnlyRefusesWrites(t *testing.T) {
	cs, _ := newTestSession(t, true)
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "vibe_delegate",
		Arguments: map[string]any{"task": "code", "prompt": "x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "read-only") {
		t.Fatalf("read-only bridge result: %+v", res)
	}
}

func TestUsageReportsVersionAndTotals(t *testing.T) {
	cs, _ := newTestSession(t, false)
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "vibe_usage"})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("tool error: %+v", res.Content)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{"vibe 9.9.9", "today", "last 7d", "total", "no headless endpoint"} {
		if !strings.Contains(text, want) {
			t.Errorf("usage text missing %q:\n%s", want, text)
		}
	}
	out := res.StructuredContent.(map[string]any)
	if out["version"] != "vibe 9.9.9" {
		t.Errorf("version = %v", out["version"])
	}
}

func TestFormatResultJoinsChangedFiles(t *testing.T) {
	text := formatResult(vibe.Result{
		Task:         vibe.TaskCode,
		Answer:       "done",
		SessionID:    "s",
		ChangedFiles: []string{"a.go", "b.go"},
		DiffStat:     " a.go | 2 ++",
	})
	for _, want := range []string{"done", "changed: a.go, b.go", "a.go | 2 ++"} {
		if !strings.Contains(text, want) {
			t.Errorf("formatted result missing %q:\n%s", want, text)
		}
	}
}
