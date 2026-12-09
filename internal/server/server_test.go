package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
{"id":"e1","type":"effect","sessionId":"sess-test","detail":{"toolName":"file_system.read_file","display":{"summary":"Reading main.go"}},"state":{"status":"completed","decision":"execute"}}
{"id":"m1","type":"message","role":"assistant","sessionId":"sess-test","content":[{"type":"text","text":"fake answer"}]}
JSON
sleep 0.1
`

func newTestSession(t *testing.T, readOnly bool) (*mcp.ClientSession, *vibe.Runner) {
	t.Helper()
	return newTestSessionWithClient(t, readOnly, nil)
}

func newTestSessionWithClient(t *testing.T, readOnly bool, opts *mcp.ClientOptions) (*mcp.ClientSession, *vibe.Runner) {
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
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, opts)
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
		if tool.Name == "vibe_code" {
			schema, _ := json.Marshal(tool.InputSchema)
			for _, want := range []string{`"required":["prompt"]`, `"refactor"`, `"session_id"`, `"maximum":3600`, `bridge default (12 turns, 900 seconds)`} {
				if !strings.Contains(string(schema), want) {
					t.Errorf("vibe_code schema missing %s: %s", want, schema)
				}
			}
		}
	}
	if strings.Join(names, ",") != "vibe_analyze,vibe_code,vibe_usage" {
		t.Fatalf("tools = %v", names)
	}
}

func TestReadOnlyBridgeHidesVibeCode(t *testing.T) {
	cs, _ := newTestSession(t, true)
	var names []string
	for tool, err := range cs.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
	}
	if strings.Join(names, ",") != "vibe_analyze,vibe_usage" {
		t.Fatalf("read-only tools = %v", names)
	}
}

func TestDelegateReportsProgress(t *testing.T) {
	var mu sync.Mutex
	var messages []string
	cs, _ := newTestSessionWithClient(t, false, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			mu.Lock()
			messages = append(messages, req.Params.Message)
			mu.Unlock()
		},
	})
	params := &mcp.CallToolParams{
		Name:      "vibe_analyze",
		Arguments: map[string]any{"prompt": "look"},
	}
	params.SetProgressToken("tok")
	res, err := cs.CallTool(t.Context(), params)
	if err != nil || res.IsError {
		t.Fatalf("call = %v %+v", err, res)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(messages) < 2 || !strings.Contains(strings.Join(messages, "\n"), "file_system.read_file") {
		t.Fatalf("progress messages = %q, want a start and the tool call", messages)
	}
}

func TestDelegateReturnsAnswerAndMetrics(t *testing.T) {
	cs, _ := newTestSession(t, false)
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "vibe_analyze",
		Arguments: map[string]any{"prompt": "look at the code"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("tool error: %+v", res.Content)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{"fake answer", "session_id `sess-test`", "tokens 10 in / 5 out", "$0.0020"} {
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

func TestDelegateRejectsUnknownArgument(t *testing.T) {
	cs, _ := newTestSession(t, false)
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "vibe_code",
		Arguments: map[string]any{"task": "code", "prompt": "x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatalf("unknown argument was accepted: %+v", res.Content)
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
	})
	for _, want := range []string{"done", "changed, uncommitted: a.go, b.go"} {
		if !strings.Contains(text, want) {
			t.Errorf("formatted result missing %q:\n%s", want, text)
		}
	}
}
