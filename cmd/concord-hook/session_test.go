package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	concordv1 "github.com/Kminhas21/concord/gen/concord/v1"
	"github.com/Kminhas21/concord/gen/concord/v1/concordv1connect"
	"github.com/Kminhas21/concord/internal/coordination"
	"github.com/Kminhas21/concord/internal/hook"
	"github.com/Kminhas21/concord/internal/store"
	"github.com/Kminhas21/concord/test"
)

// startDaemon serves concord over HTTP, backed by a real Dragonfly.
func startDaemon(t *testing.T) string {
	t.Helper()
	rs := store.NewRedisStore(test.StartDragonfly(t), time.Minute)
	mux := http.NewServeMux()
	mux.Handle(concordv1connect.NewCoordinationServiceHandler(coordination.NewService(rs, rs)))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// payload returns a hook payload captured from Claude Code 2.1.358 (with
// identifying values replaced) for an event and tool, with fields overridden.
func payload(t *testing.T, event, tool string, override map[string]any) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(testdata, "claude-code-2.1.358.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		var m map[string]any
		if json.Unmarshal(line, &m) != nil || m["hook_event_name"] != event {
			continue
		}
		if name, _ := m["tool_name"].(string); name != tool {
			continue
		}
		for k, v := range override {
			m[k] = v
		}
		out, _ := json.Marshal(m)
		return out
	}
	t.Fatalf("no captured %s payload for tool %q", event, tool)
	return nil
}

var testdata, _ = filepath.Abs("testdata")

// session is one actor working in a git repository with the hooks wired.
type session struct {
	t     *testing.T
	url   string
	dir   string
	tmp   string
	actor string
}

// newSession creates a repository with foo.go ("v1\n") committed.
func newSession(t *testing.T, url string) *session {
	t.Helper()
	// Resolved so it equals git's spelling (macOS /private, Windows short names).
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &session{t: t, url: url, dir: dir, tmp: t.TempDir(), actor: "actor-" + t.Name()}
	s.git("init", "-q", "-b", "main")
	s.git("config", "user.email", "t@t")
	s.git("config", "user.name", "t")
	s.git("config", "core.autocrlf", "false")
	s.write("foo.go", "v1\n")
	s.commit()
	return s
}

func (s *session) git(args ...string) { s.t.Helper(); mustGit(s.t, s.dir, args...) }

func (s *session) commit() {
	s.t.Helper()
	s.git("add", "-A")
	s.git("commit", "-qm", "c")
}

func (s *session) write(path, content string) {
	s.t.Helper()
	full := filepath.Join(s.dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

func (s *session) remove(path string) {
	s.t.Helper()
	if err := os.Remove(filepath.Join(s.dir, path)); err != nil {
		s.t.Fatal(err)
	}
}

// sampleHook returns the concord-hook subcommand and timeout the sample settings
// wire for an event and tool, or "" when they wire none.
func sampleHook(t *testing.T, event, tool string) (subcommand string, timeout int) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(testdata, "../../../docs/hooks/settings.sample.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Hooks map[string][]struct {
			Matcher string
			Hooks   []struct {
				Command string
				Timeout int
			}
		}
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	for _, m := range settings.Hooks[event] {
		if m.Matcher == "" || slices.Contains(strings.Split(m.Matcher, "|"), tool) {
			return strings.TrimPrefix(m.Hooks[0].Command, "concord-hook "), m.Hooks[0].Timeout
		}
	}
	return "", 0
}

// hook delivers a payload the way Claude Code would under the sample settings.
func (s *session) hook(in []byte) (code int, stdout, stderr string) {
	s.t.Helper()
	var p struct {
		Event string `json:"hook_event_name"`
		Tool  string `json:"tool_name"`
	}
	if err := json.Unmarshal(in, &p); err != nil {
		s.t.Fatal(err)
	}
	subcommand, _ := sampleHook(s.t, p.Event, p.Tool)
	if subcommand == "" {
		return 0, "", ""
	}
	return runHook(s.t, s.dir, subcommand, in, "CONCORD_ADDR="+s.url, "CONCORD_TOKEN=",
		"TMPDIR="+s.tmp, "TMP="+s.tmp, "TEMP="+s.tmp)
}

func (s *session) read(path string) {
	s.t.Helper()
	s.hook(payload(s.t, "PostToolUse", "Read", map[string]any{
		"agent_id": s.actor, "tool_input": map[string]any{"file_path": filepath.Join(s.dir, path)},
	}))
}

// beforeShell and afterShell are the hooks around one shell command.
func (s *session) beforeShell(id string) {
	s.t.Helper()
	s.hook(payload(s.t, "PreToolUse", "Bash", map[string]any{"agent_id": s.actor, "tool_use_id": id}))
}

func (s *session) afterShell(id string) {
	s.t.Helper()
	s.hook(payload(s.t, "PostToolUseFailure", "Bash", map[string]any{
		"agent_id": s.actor, "tool_use_id": id, "hook_event_name": "PostToolUse",
	}))
}

func (s *session) afterFailedShell(id string) {
	s.t.Helper()
	s.hook(payload(s.t, "PostToolUseFailure", "Bash", map[string]any{"agent_id": s.actor, "tool_use_id": id}))
}

func (s *session) shell(command func()) {
	s.t.Helper()
	s.beforeShell("toolu_1")
	command()
	s.afterShell("toolu_1")
}

// wantEdit asserts whether the pre-edit check lets the actor edit path.
func (s *session) wantEdit(path string, allowed bool) {
	s.t.Helper()
	code, stdout, stderr := s.hook(payload(s.t, "PreToolUse", "Bash", map[string]any{
		"agent_id": s.actor, "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(s.dir, path)},
	}))
	want := 2
	if allowed {
		want = 0
	}
	// A fail-open also exits 0, so a check that did not run must not count.
	if code != want || (allowed && stdout+stderr != "") {
		s.t.Errorf("edit of %s: exit=%d, want %d (stdout=%q stderr=%q)", path, code, want, stdout, stderr)
	}
}

// TestShellWritesAdvanceOnlyACurrentActor drives the reconcile sweep through
// the real hook process (ADR-0008, User Story 3).
func TestShellWritesAdvanceOnlyACurrentActor(t *testing.T) {
	url := startDaemon(t)
	for name, tc := range map[string]func(s *session){
		"stale before the command stays blocked": func(s *session) {
			s.read("foo.go")
			s.write("foo.go", "human\n")
			s.shell(func() { s.write("foo.go", "human formatted\n") })
			s.wantEdit("foo.go", false)
		},
		"a file the command left alone stays blocked, its own write does not": func(s *session) {
			s.write("bar.go", "v1\n")
			s.commit()
			s.read("foo.go")
			s.write("foo.go", "human\n")
			s.shell(func() { s.write("bar.go", "v2\n") })
			s.wantEdit("foo.go", false)
			s.wantEdit("bar.go", true)
		},
		"current on a clean file": func(s *session) {
			s.read("foo.go")
			s.shell(func() { s.write("foo.go", "v2\n") })
			s.wantEdit("foo.go", true)
		},
		"current on a dirty file": func(s *session) {
			s.write("foo.go", "dirty\n")
			s.read("foo.go")
			s.shell(func() { s.write("foo.go", "dirty formatted\n") })
			s.wantEdit("foo.go", true)
		},
		"never read and dirty before": func(s *session) {
			s.write("foo.go", "human\n")
			s.shell(func() { s.write("foo.go", "human formatted\n") })
			s.wantEdit("foo.go", false)
		},
		"never read and only its mode changed": func(s *session) {
			s.shell(func() { s.git("update-index", "--chmod=+x", "foo.go") })
			s.wantEdit("foo.go", false)
		},
		"stale on a clean file, a human's commit": func(s *session) {
			s.read("foo.go")
			s.write("foo.go", "human\n")
			s.commit()
			s.shell(func() { s.write("foo.go", "human formatted\n") })
			s.wantEdit("foo.go", false)
		},
		"clean file checked out with CRLF": func(s *session) {
			s.git("config", "core.autocrlf", "true")
			s.remove("foo.go")
			s.git("checkout", "-q", "--", "foo.go")
			s.read("foo.go")
			s.shell(func() { s.write("foo.go", "v2\r\n") })
			s.wantEdit("foo.go", true)
		},
		"the command rewrites and commits": func(s *session) {
			s.read("foo.go")
			s.shell(func() { s.write("foo.go", "v2\n"); s.commit() })
			s.wantEdit("foo.go", true)
		},
		"stale, the command rewrites and commits": func(s *session) {
			s.read("foo.go")
			s.write("foo.go", "human\n")
			s.shell(func() { s.write("foo.go", "human formatted\n"); s.commit() })
			s.wantEdit("foo.go", false)
		},
		"the command reverts a dirty file": func(s *session) {
			s.write("foo.go", "dirty\n")
			s.read("foo.go")
			s.shell(func() { s.git("checkout", "-q", "--", "foo.go") })
			s.wantEdit("foo.go", true)
		},
		"the command brings in someone else's commit": func(s *session) {
			s.git("checkout", "-q", "-b", "theirs")
			s.write("foo.go", "theirs\n")
			s.commit()
			s.git("checkout", "-q", "main")
			s.read("foo.go")
			s.shell(func() { s.git("merge", "-q", "--ff-only", "theirs") })
			s.wantEdit("foo.go", false)
		},
		"the command moves a file a human changed": func(s *session) {
			s.write("foo.go", "human\n")
			s.shell(func() { s.git("mv", "foo.go", "moved.go") })
			s.wantEdit("moved.go", false)
		},
		"the command copies a file a human changed": func(s *session) {
			s.write("bar.go", "v1\n")
			s.commit()
			s.write("foo.go", "human\n")
			s.shell(func() { s.write("copy.go", "human\n"); s.write("bar.go", "human\n"); s.write("new.go", "new\n") })
			s.wantEdit("copy.go", false)
			s.wantEdit("bar.go", false) // a clean file the copy replaced
			s.wantEdit("new.go", true)
		},
		"an empty file next to a human's empty file": func(s *session) {
			s.write("human.go", "")
			s.shell(func() { s.write("new.go", "") })
			s.wantEdit("new.go", true)
		},
		"the command moves to another repository": func(s *session) {
			s.beforeShell("toolu_1")
			other := newSession(s.t, s.url)
			s.dir = other.dir
			s.write("human.go", "human\n")
			s.afterShell("toolu_1")
			s.wantEdit("human.go", false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc(newSession(t, url))
		})
	}
}

// TestOwnShellWritesDoNotBlock covers the shell writes the sweep used to miss
// (issue #22), and the foreign changes that must keep blocking.
func TestOwnShellWritesDoNotBlock(t *testing.T) {
	url := startDaemon(t)
	for name, tc := range map[string]func(s *session){
		"a file created in a new directory": func(s *session) {
			s.shell(func() { s.write("new/deep/x.go", "x\n") })
			s.wantEdit("new/deep/x.go", true)
		},
		"a human's file in an untracked directory": func(s *session) {
			s.write("new/human.go", "human\n")
			s.shell(func() { s.write("new/x.go", "x\n") })
			s.wantEdit("new/x.go", true)
			s.wantEdit("new/human.go", false)
		},
		"an ignored file": func(s *session) {
			s.write(".gitignore", "out/\n")
			s.shell(func() { s.write("out/x.go", "x\n") })
			s.wantEdit("out/x.go", false)
		},
		"recreating a file its command deleted": func(s *session) {
			s.read("foo.go")
			s.shell(func() { s.remove("foo.go") })
			s.wantEdit("foo.go", true)
			s.write("foo.go", "human\n")
			s.wantEdit("foo.go", false)
		},
		"recreating a file its command deleted and committed": func(s *session) {
			s.read("foo.go")
			s.shell(func() { s.remove("foo.go"); s.commit() })
			s.wantEdit("foo.go", true)
		},
		"recreating an untracked file its command deleted": func(s *session) {
			s.write("new.go", "x\n")
			s.read("new.go")
			s.shell(func() { s.remove("new.go") })
			s.wantEdit("new.go", true)
		},
		"a rename": func(s *session) {
			s.read("foo.go")
			s.shell(func() { s.git("mv", "foo.go", "with space.go") })
			s.wantEdit("foo.go", true)
			s.wantEdit("with space.go", true)
		},
		"a file someone else deleted": func(s *session) {
			s.read("foo.go")
			s.remove("foo.go")
			s.shell(func() { s.write("bar.go", "x\n") })
			s.wantEdit("foo.go", false)
		},
		"a file someone else changed before the command deleted it": func(s *session) {
			s.read("foo.go")
			s.write("foo.go", "human\n")
			s.shell(func() { s.remove("foo.go") })
			s.wantEdit("foo.go", false)
		},
		"a command that exits non-zero": func(s *session) {
			s.read("foo.go")
			s.beforeShell("toolu_1")
			s.write("foo.go", "v2\n")
			s.afterFailedShell("toolu_1")
			s.wantEdit("foo.go", true)
		},
		"overlapping commands": func(s *session) {
			s.beforeShell("toolu_1")
			s.write("one.go", "1\n")
			s.beforeShell("toolu_2")
			s.write("two.go", "2\n")
			s.afterShell("toolu_1")
			s.afterShell("toolu_2")
			s.wantEdit("one.go", true)
			s.wantEdit("two.go", true)
		},
		"the snapshot of a command that never ran is not reused": func(s *session) {
			s.beforeShell("denied")
			s.write("human.go", "human\n")
			s.afterShell("toolu_2") // its own snapshot failed
			s.wantEdit("human.go", false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc(newSession(t, url))
		})
	}
}

// Reading through one spelling of the path and editing through another is one
// file on Windows and macOS (issue #26).
func TestPathCasingSharesOneKey(t *testing.T) {
	if !caseInsensitiveFS {
		t.Skip("case-sensitive filesystem")
	}
	s := newSession(t, startDaemon(t))
	s.read("foo.go")
	for _, spell := range []func(string) string{strings.ToLower, strings.ToUpper, filepath.ToSlash} {
		other := *s
		other.dir = spell(s.dir)
		other.wantEdit("foo.go", true)
	}
}

// hungDaemon accepts connections and never answers.
func hungDaemon(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0") // the kernel completes the handshake; nothing ever reads
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return "http://" + l.Addr().String()
}

func TestHungDaemonDoesNotStallTheHook(t *testing.T) {
	const limit = 8 * time.Second // the 2s RPC budget plus process and git startup on a busy machine
	s := newSession(t, hungDaemon(t))
	timed := func(name string, hook func()) {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			hook()
			if took := time.Since(start); took > limit {
				t.Errorf("took %s, want under %s", took, limit)
			}
		})
	}
	timed("pre-edit check", func() {
		code, _, stderr := s.hook(payload(t, "PostToolUse", "Read", map[string]any{
			"hook_event_name": "PreToolUse", "tool_name": "Edit",
			"tool_input": map[string]any{"file_path": filepath.Join(s.dir, "foo.go")},
		}))
		if code != 0 || !strings.Contains(stderr, "version check unavailable") {
			t.Errorf("exit=%d stderr=%q, want a fail-open", code, stderr)
		}
	})
	timed("advisory hook with many RPCs", func() {
		s.shell(func() {
			for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
				s.write(name, "x")
			}
		})
	})
}

func TestSampleSettingsBoundEveryHook(t *testing.T) {
	for _, h := range [][2]string{
		{"PreToolUse", "Edit"}, {"PreToolUse", "Bash"}, {"PreToolUse", "Agent"}, {"PostToolUse", "Bash"},
		{"PostToolUseFailure", "Bash"}, {"SubagentStart", ""},
	} {
		if subcommand, timeout := sampleHook(t, h[0], h[1]); subcommand == "" || timeout < 1 || timeout > 30 {
			t.Errorf("%s %s: subcommand=%q timeout=%d, want a wired hook with a timeout of at most 30s", h[0], h[1], subcommand, timeout)
		}
	}
}

// delegate fires the PreToolUse hook of an Agent call. An empty agentType is
// omitted, as when the orchestrator names none.
func (s *session) delegate(promptID, toolUseID, agentType, prompt string) {
	s.t.Helper()
	input := map[string]any{"description": "d", "prompt": prompt}
	if agentType != "" {
		input["subagent_type"] = agentType
	}
	code, stdout, stderr := s.hook(payload(s.t, "PreToolUse", "Agent", map[string]any{
		"session_id": s.actor, "prompt_id": promptID, "tool_use_id": toolUseID, "tool_input": input,
	}))
	if code != 0 || stdout+stderr != "" {
		s.t.Errorf("delegation hook: exit=%d stdout=%q stderr=%q, want a silent 0", code, stdout, stderr)
	}
}

func (s *session) startSubagent(promptID, agentID, agentType string) {
	s.t.Helper()
	code, stdout, stderr := s.hook(payload(s.t, "SubagentStart", "", map[string]any{
		"session_id": s.actor, "prompt_id": promptID, "agent_id": s.actor + agentID, "agent_type": agentType,
	}))
	if code != 0 || stdout+stderr != "" {
		s.t.Errorf("subagent start hook: exit=%d stdout=%q stderr=%q, want a silent 0", code, stdout, stderr)
	}
}

// intent returns what the registry holds for a subagent, queried for paths.
func (s *session) intent(agentID string, paths ...string) *concordv1.IntentMatch {
	s.t.Helper()
	c := concordv1connect.NewCoordinationServiceClient(http.DefaultClient, s.url)
	resp, err := c.QueryIntent(context.Background(), connect.NewRequest(&concordv1.QueryIntentRequest{Paths: paths}))
	if err != nil {
		s.t.Fatal(err)
	}
	for _, m := range resp.Msg.GetMatches() {
		if m.GetActorId() == s.actor+agentID {
			return m
		}
	}
	return nil
}

func (s *session) wantIntent(agentID, text string) {
	s.t.Helper()
	if got := s.intent(agentID).GetIntentText(); got != text {
		s.t.Errorf("intent of %s = %q, want %q", agentID, got, text)
	}
}

// TestDelegationRegistersPredictedFootprint pairs the Agent tool call, which
// carries the prompt, with SubagentStart, which carries the agent id (issue #23).
func TestDelegationRegistersPredictedFootprint(t *testing.T) {
	url := startDaemon(t)
	for name, tc := range map[string]func(s *session){
		"intent text and canonical paths under the subagent's id": func(s *session) {
			prompt := "Refactor src/Auth/login.go and " + filepath.Join(s.dir, "pkg", "db.go") + "."
			s.delegate("p1", "toolu_1", "Explore", prompt)
			s.startSubagent("p1", "a", "Explore")
			s.wantIntent("a", prompt)
			keys := []string{hook.FoldCase("src/Auth/login.go", caseInsensitiveFS), "pkg/db.go"}
			if m := s.intent("a", "pkg/db.go"); !slices.Equal(m.GetPaths(), keys) || !m.GetPathOverlap() {
				s.t.Errorf("predicted paths = %q overlap=%v, want %q overlapping", m.GetPaths(), m.GetPathOverlap(), keys)
			}
		},
		"a predicted write is not divergent": func(s *session) {
			s.delegate("p1", "toolu_1", "Explore", "Edit src/Auth/login.go")
			s.startSubagent("p1", "a", "Explore")
			sub := *s
			sub.actor += "a"
			sub.shell(func() { s.write("src/Auth/login.go", "x"); s.write("other/x.go", "x") })
			if got := s.intent("a").GetDivergentPaths(); !slices.Equal(got, []string{"other/x.go"}) {
				s.t.Errorf("divergent paths = %q, want only other/x.go", got)
			}
		},
		"parallel subagents of different types": func(s *session) {
			s.delegate("p1", "toolu_1", "Explore", "look around")
			s.delegate("p1", "toolu_2", "", "do the work")
			s.startSubagent("p1", "b", "general-purpose")
			s.startSubagent("p1", "a", "Explore")
			s.wantIntent("a", "look around")
			s.wantIntent("b", "do the work")
		},
		"subagents of one type start in delegation order": func(s *session) {
			s.delegate("p1", "toolu_2", "Explore", "first")
			s.delegate("p1", "toolu_1", "Explore", "second")
			s.startSubagent("p1", "a", "Explore")
			s.startSubagent("p1", "b", "Explore")
			s.wantIntent("a", "first")
			s.wantIntent("b", "second")
		},
		"subagents that start at once each take one delegation": func(s *session) {
			agents := []string{"a", "b", "c", "d"}
			for _, a := range agents {
				s.delegate("p1", "toolu_"+a, "Explore", "task "+a)
			}
			var wg sync.WaitGroup
			for _, a := range agents {
				wg.Add(1)
				go func() { defer wg.Done(); s.startSubagent("p1", a, "Explore") }()
			}
			wg.Wait()
			var got []string
			for _, a := range agents {
				got = append(got, s.intent(a).GetIntentText())
			}
			slices.Sort(got)
			if want := []string{"task a", "task b", "task c", "task d"}; !slices.Equal(got, want) {
				s.t.Errorf("intents = %q, want each of %q once", got, want)
			}
		},
		"no matching delegation": func(s *session) {
			s.delegate("p1", "toolu_1", "Explore", "look around")
			s.startSubagent("p1", "a", "Plan")
			s.startSubagent("p1", "b", "Explore")
			s.startSubagent("p1", "c", "Explore") // a resumed subagent
			if s.intent("a") != nil || s.intent("c") != nil {
				s.t.Error("a subagent without a delegation got an intent record")
			}
		},
		"a denied delegation from an earlier prompt": func(s *session) {
			s.delegate("p1", "toolu_1", "Explore", "denied")
			s.delegate("p2", "toolu_2", "Explore", "approved")
			s.startSubagent("p2", "a", "Explore")
			s.wantIntent("a", "approved")
		},
		"an expired delegation is deleted by the next hook of any tool": func(s *session) {
			s.delegate("p1", "toolu_1", "Explore", "secret")
			files, _ := filepath.Glob(filepath.Join(s.tmp, "concord-delegation-*"))
			if len(files) != 1 {
				s.t.Fatalf("%d stash files, want 1", len(files))
			}
			s.read("foo.go")
			if _, err := os.Stat(files[0]); err != nil {
				s.t.Error("a fresh delegation was deleted")
			}
			old := time.Now().Add(-time.Hour)
			if err := os.Chtimes(files[0], old, old); err != nil {
				s.t.Fatal(err)
			}
			s.read("foo.go")
			if _, err := os.Stat(files[0]); !os.IsNotExist(err) {
				s.t.Errorf("expired prompt still on disk (stat: %v)", err)
			}
		},
		"a denied delegation ages out": func(s *session) {
			s.delegate("p1", "toolu_1", "Explore", "denied")
			old := time.Now().Add(-time.Hour)
			files, _ := filepath.Glob(filepath.Join(s.tmp, "concord-*"))
			for _, f := range files {
				if err := os.Chtimes(f, old, old); err != nil {
					s.t.Fatal(err)
				}
			}
			s.startSubagent("p1", "a", "Explore")
			if len(files) != 1 || s.intent("a") != nil {
				s.t.Errorf("%d stash files, intent %v; want one, ignored", len(files), s.intent("a"))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc(newSession(t, url))
		})
	}
}
