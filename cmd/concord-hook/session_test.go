package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Kminhas21/concord/gen/concord/v1/concordv1connect"
	"github.com/Kminhas21/concord/internal/coordination"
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

func (s *session) hook(subcommand string, in []byte) (int, string, string) {
	s.t.Helper()
	return runHook(s.t, s.dir, subcommand, in, "CONCORD_ADDR="+s.url, "CONCORD_TOKEN=",
		"TMPDIR="+s.tmp, "TMP="+s.tmp, "TEMP="+s.tmp)
}

func (s *session) read(path string) {
	s.t.Helper()
	s.hook("post-tool-use", payload(s.t, "PostToolUse", "Read", map[string]any{
		"agent_id": s.actor, "tool_input": map[string]any{"file_path": filepath.Join(s.dir, path)},
	}))
}

// beforeShell and afterShell are the hooks around one shell command.
func (s *session) beforeShell(id string) {
	s.t.Helper()
	s.hook("pre-tool-use", payload(s.t, "PreToolUse", "Bash", map[string]any{"agent_id": s.actor, "tool_use_id": id}))
}

func (s *session) afterShell(id string) {
	s.t.Helper()
	s.hook("post-tool-use", payload(s.t, "PostToolUseFailure", "Bash", map[string]any{
		"agent_id": s.actor, "tool_use_id": id, "hook_event_name": "PostToolUse",
	}))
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
	code, stdout, stderr := s.hook("pre-tool-use", payload(s.t, "PreToolUse", "Bash", map[string]any{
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
