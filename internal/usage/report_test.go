package usage

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jeefy/convergence/internal/testhome"
)

func fixtureHome(t *testing.T) (string, Window) {
	t.Helper()
	home := testhome.New(t)
	for _, key := range []string{"CLAUDE_CONFIG_DIR", "COPILOT_HOME", "XDG_DATA_HOME"} {
		t.Setenv(key, "")
	}
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	return home, Window{Start: start, End: start.Add(time.Hour)}
}

func writeFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAgentUsageAndPrivacy(t *testing.T) {
	home, w := fixtureHome(t)
	project := filepath.Join(home, ".claude", "projects", "example")
	writeFixture(t, filepath.Join(project, "session.jsonl"), `{"type":"user","message":{"content":"PRIVATE"}}
{"type":"assistant","timestamp":"2025-01-01T00:00:00Z","cwd":"/PRIVATE/demo","requestId":"PRIVATE","sessionId":"a","message":{"model":"<example>","id":"m","usage":{"input_tokens":4,"output_tokens":1}}}
{"type":"assistant","timestamp":"2025-01-01T00:00:01Z","cwd":"/PRIVATE/demo","requestId":"PRIVATE","sessionId":"a","message":{"model":"<example>","id":"m","usage":{"input_tokens":4,"output_tokens":12,"cache_creation_input_tokens":8,"cache_read_input_tokens":15}}}
{"type":"assistant","timestamp":"2025-01-01T01:00:00Z","message":{"id":"out","model":"outside","usage":{"input_tokens":100}}}
{"type":"assistant","timestamp":"2025-01-01T00:20:00Z","message":{"id":"fake","model":"<synthetic>","usage":{}}}`)
	writeFixture(t, filepath.Join(project, "session", "subagents", "worker.jsonl"), `{"type":"assistant","timestamp":"2025-01-01T00:30:00Z","cwd":"/PRIVATE/demo","sessionId":"a","agentId":"worker","message":{"model":"<example>","id":"sub","usage":{"input_tokens":5,"output_tokens":2}}}`)
	writeFixture(t, filepath.Join(home, ".paseo", "agents", "demo", "agent.json"), `{"createdAt":"2025-01-01T00:45:00Z","cwd":"/PRIVATE/demo","title":"PRIVATE","provider":"claude","config":{"model":"<example>"},"labels":{"paseo.parent-agent-id":"PRIVATE"}}`)
	r, err := Collect(t.Context(), w, "", "", ClaudeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Sources) != 2 || len(r.Skipped) != 4 {
		t.Fatalf("unexpected sources: %+v", r)
	}
	claude, paseo := r.Sources[0], r.Sources[1]
	if claude.Total != (Counts{Events: 2, SubagentEvents: 1, Input: 32, CacheRead: 15, Output: 14}) ||
		len(claude.Rows) != 1 || claude.Rows[0].Project != "demo" || !reflect.DeepEqual(claude.Fanout, &Fanout{Sessions: 1, Agents: 1, Requests: 1}) {
		t.Fatalf("unexpected Claude counts: %+v", claude)
	}
	if paseo.Total != (Counts{Events: 1, SubagentEvents: 1}) {
		t.Fatalf("launch counted as model usage: %+v", paseo)
	}
	var out bytes.Buffer
	if err := r.HTML(&out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "<example>") || !strings.Contains(out.String(), "&lt;example&gt;") {
		t.Fatal("HTML did not escape model labels")
	}
	if err := r.Text(&out); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(&out).Encode(r); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "PRIVATE") {
		t.Fatal("report leaked a prompt, title, ID or full path")
	}
}

func TestClaudeSessionBudgets(t *testing.T) {
	home, w := fixtureHome(t)
	limits := ClaudeLimits{Requests: 1, Agents: 1, Input: 10}
	for _, src := range []string{"", "copilot"} {
		if _, err := Collect(t.Context(), w, src, "", limits); err == nil || !strings.Contains(strings.ToLower(err.Error()), "claude") {
			t.Fatalf("expected error for unavailable Claude budget, got %v", err)
		}
	}
	writeFixture(t, filepath.Join(home, ".claude", "projects", "test.jsonl"), `{"type":"assistant","timestamp":"2025-01-01T00:00:01Z","sessionId":"PRIVATE","requestId":"r","agentId":"a","message":{"id":"1","usage":{"input_tokens":2,"cache_read_input_tokens":9}}}
{"type":"assistant","timestamp":"2025-01-01T00:00:02Z","sessionId":"PRIVATE","requestId":"r","agentId":"a","message":{"id":"2","usage":{}}}
{"type":"assistant","timestamp":"2025-01-01T00:00:03Z","sessionId":"PRIVATE","requestId":"s","agentId":"b","message":{"id":"3","usage":{}}}
{"type":"assistant","timestamp":"2025-01-01T00:00:04Z","sessionId":"other","requestId":"t","agentId":"c","message":{"id":"4","usage":{"input_tokens":10}}}
{"type":"assistant","timestamp":"2025-01-01T00:00:05Z","sessionId":"other","message":{"id":"5","usage":{"input_tokens":8}}}
{"type":"assistant","timestamp":"2025-01-01T00:00:06Z","message":{"id":"6","usage":{"input_tokens":100}}}`)
	r, err := Collect(t.Context(), w, "claude", "", limits)
	if err != nil {
		t.Fatal(err)
	}
	f := r.Sources[0].Fanout
	want := []Budget{{"requests", 1, 2, 1}, {"agents", 1, 2, 1}, {"input_tokens_per_message", 10, 11, 1}}
	if f.Sessions != 2 || !reflect.DeepEqual(f.Budgets, want) {
		t.Fatalf("unexpected session counts: %+v", f)
	}
	for _, render := range []func(io.Writer) error{r.Text, r.HTML} {
		var out bytes.Buffer
		if err := render(&out); err != nil || !strings.Contains(out.String(), "1 of 2 sessions over 10") || strings.Contains(out.String(), "PRIVATE") {
			t.Fatalf("unexpected budget output: %v %s", err, out.String())
		}
	}
}

func TestUsageStoreErrors(t *testing.T) {
	home, w := fixtureHome(t)
	for _, source := range []string{"", "gateway", "claude", "invalid"} {
		if _, err := Collect(t.Context(), w, source, "", ClaudeLimits{}); err == nil {
			t.Errorf("missing store or invalid source %q was not reported", source)
		}
	}
	writeFixture(t, filepath.Join(home, ".claude", "projects", "broken.jsonl"), "{}\n{")
	if _, err := Collect(t.Context(), w, "", "", ClaudeLimits{}); err == nil || !strings.Contains(err.Error(), "broken.jsonl:2") {
		t.Fatalf("expected transcript error, got %v", err)
	}
}

func TestSQLiteUsage(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("sqlite3 CLI not installed")
	}
	home, w := fixtureHome(t)
	for path, schema := range map[string]string{
		".copilot/session-store.db": `
CREATE TABLE sessions(id,cwd);
CREATE TABLE assistant_usage_events(id,event_id,session_id,model,agent_id,parent_tool_call_id,input_tokens,cache_read_tokens,output_tokens,created_at);
INSERT INTO sessions VALUES('s','/private/code');
INSERT INTO assistant_usage_events VALUES
(1,'e','s','test','a',NULL,45,20,5,'2025-01-01T00:00:00Z'),
(2,'e','s','test','a',NULL,45,20,5,'2025-01-01T00:00:00Z'),
(3,'other','s','test',NULL,NULL,45,20,5,'2025-01-01T01:00:00Z');`,
		".local/share/opencode/opencode.db": `
CREATE TABLE session(id,directory,parent_id);
CREATE TABLE message(session_id,time_created,data);
INSERT INTO session VALUES('s','/private/code','parent');
INSERT INTO message VALUES
('s',1735689600000,'{"role":"user"}'),
('s',1735689600000,'{"role":"assistant","providerID":"p","modelID":"test","tokens":{"input":22,"cache":{"read":20,"write":3},"output":5}}'),
('s',1735693200000,'{"role":"assistant"}');`,
		".hermes/state.db": `
CREATE TABLE sessions(source,model,api_call_count,parent_session_id,input_tokens,cache_read_tokens,cache_write_tokens,output_tokens,started_at);
INSERT INTO sessions VALUES ('webhook','test',1,'parent',22,20,3,5,1735689600.5),
('webhook','test',2,'parent',22,20,3,5,1735689599);`,
	} {
		db := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("sqlite3", "-init", os.DevNull, db, schema).CombinedOutput(); err != nil {
			t.Fatalf("fixture: %s: %v", out, err)
		}
	}
	r, err := Collect(t.Context(), w, "", "", ClaudeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Sources) != 3 {
		t.Fatalf("missing SQLite source: %+v", r)
	}
	for _, s := range r.Sources {
		if s.Total != (Counts{Events: 1, SubagentEvents: 1, Input: 45, CacheRead: 20, Output: 5}) {
			t.Errorf("incorrect time bounds, deduplication or cache accounting: %+v", s)
		}
	}
}
