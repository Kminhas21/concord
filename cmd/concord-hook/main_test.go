package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/Kminhas21/concord/internal/auth"
	"github.com/Kminhas21/concord/internal/hook"
	"github.com/Kminhas21/concord/internal/rpcaddr"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	concordv1 "github.com/Kminhas21/concord/gen/concord/v1"
	"github.com/Kminhas21/concord/gen/concord/v1/concordv1connect"
	"github.com/Kminhas21/concord/internal/coordination"
	"github.com/Kminhas21/concord/internal/hashing"
	"github.com/Kminhas21/concord/internal/store"
	"github.com/Kminhas21/concord/test"
)

func mustGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func hashOf(t *testing.T, path string) string {
	t.Helper()
	h, exists, err := hashing.HashFile(path)
	if err != nil || !exists {
		t.Fatalf("hash %s: exists=%v err=%v", path, exists, err)
	}
	return h
}

func TestDaemonURL(t *testing.T) {
	for _, c := range []struct{ addr, want string }{
		{"", "http://" + rpcaddr.Default},
		{"host:1234", "http://host:1234"},
		{"https://x.example", "https://x.example"},
	} {
		t.Setenv("CONCORD_ADDR", c.addr)
		if got := daemonURL(); got != c.want {
			t.Errorf("CONCORD_ADDR=%q: got %q, want %q", c.addr, got, c.want)
		}
	}
}

func TestNewClientSendsTrimmedBearerOnlyWhenSet(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("CONCORD_ADDR", srv.URL)
	ping := func() {
		_, _ = newClient().Ping(context.Background(), connect.NewRequest(&concordv1.PingRequest{}))
	}
	t.Setenv("CONCORD_TOKEN", "")
	ping()
	t.Setenv("CONCORD_TOKEN", "s3cret\n")
	ping()
	if len(got) != 2 || got[0] != "" || got[1] != "Bearer s3cret" {
		t.Fatalf("Authorization headers = %q, want [\"\" \"Bearer s3cret\"]", got)
	}
}

// TestHookHelper is the re-exec target: it runs the real hook entrypoint so the
// tests can observe its exit code and stderr.
func TestHookHelper(t *testing.T) {
	if os.Getenv("CONCORD_HOOK_HELPER") != "1" {
		t.Skip("re-exec helper")
	}
	os.Args = []string{"concord-hook", os.Getenv("CONCORD_HOOK_SUBCOMMAND")}
	main()
}

// runHook runs one concord-hook process in dir with the given stdin.
func runHook(t *testing.T, dir, subcommand string, stdin []byte, env ...string) (code int, stdout, stderr string) {
	t.Helper()
	// Bounded so that a hook that never returns fails the test instead of hanging it.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHookHelper$")
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "CONCORD_HOOK_HELPER=1", "CONCORD_HOOK_SUBCOMMAND="+subcommand), env...)
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), out.String(), errOut.String()
}

// runPreToolUse runs the pre-edit check on path.
func runPreToolUse(t *testing.T, addr, token, path string) (code int, stdout, stderr string) {
	t.Helper()
	in, _ := json.Marshal(map[string]any{
		"session_id": "s", "tool_name": "Edit", "tool_input": map[string]any{"file_path": path},
	})
	return runHook(t, "", "pre-tool-use", in, "CONCORD_ADDR="+addr, "CONCORD_TOKEN="+token)
}

func TestPreToolUseThroughAuth(t *testing.T) {
	addr := test.StartDragonfly(t)
	rs := store.NewRedisStore(addr, time.Minute)
	mux := http.NewServeMux()
	p, h := concordv1connect.NewCoordinationServiceHandler(coordination.NewService(rs, rs),
		connect.WithInterceptors(auth.Interceptor("s3cret", func(context.Context) {})))
	mux.Handle(p, h)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// The hook's actor reads the file at v1, then it changes on disk: a stale edit.
	file := filepath.Join(t.TempDir(), "f.go")
	if err := os.WriteFile(file, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	actor := hook.Input{SessionID: "s"}.ActorID()
	t.Setenv("CONCORD_ADDR", srv.URL)
	t.Setenv("CONCORD_TOKEN", "s3cret")
	if _, err := newClient().RecordRead(context.Background(), connect.NewRequest(&concordv1.RecordReadRequest{
		ActorId: actor, Path: canonical(file), Hash: hashOf(t, file),
	})); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runPreToolUse(t, srv.URL, "wrong", file)
	wantUnprotected(t, code, stdout, stderr, "concord: auth rejected — edits UNPROTECTED, check CONCORD_TOKEN")

	// A blocked stale edit speaks to the agent through stderr and exit 2 only.
	code, stdout, stderr = runPreToolUse(t, srv.URL, "s3cret\n", file)
	if code != 2 || stdout != "" || !strings.Contains(stderr, "changed since you last read it") {
		t.Errorf("right token, stale edit: exit=%d stdout=%q stderr=%q, want 2 (blocked)", code, stdout, stderr)
	}
}

// wantUnprotected asserts a fail-open the user can see: the edit proceeds under
// the normal permission flow, and stdout is one JSON object whose systemMessage
// carries the warning (Claude Code hides the stderr of a hook that exits 0).
func wantUnprotected(t *testing.T, code int, stdout, stderr, want string) {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Errorf("stdout %q is not one JSON object: %v (stderr %q)", stdout, err, stderr)
	}
	msg, _ := out["systemMessage"].(string)
	if code != 0 || len(out) != 1 || !strings.Contains(msg, "UNPROTECTED") || !strings.Contains(msg, want) || !strings.Contains(stderr, msg) {
		t.Errorf("exit=%d stdout=%q stderr=%q, want 0 and only a systemMessage with UNPROTECTED and %q", code, stdout, stderr, want)
	}
}

// brokenStore answers every check the way the daemon does when Dragonfly fails.
type brokenStore struct {
	concordv1connect.UnimplementedCoordinationServiceHandler
}

func (brokenStore) CheckEdit(context.Context, *connect.Request[concordv1.CheckEditRequest]) (*connect.Response[concordv1.CheckEditResponse], error) {
	return nil, connect.NewError(connect.CodeInternal, errors.New("dial tcp: connection refused"))
}

func TestFailOpenWarnsTheUser(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f.go")
	if err := os.WriteFile(file, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(concordv1connect.NewCoordinationServiceHandler(brokenStore{}))
	broken := httptest.NewServer(mux)
	t.Cleanup(broken.Close)
	gone := httptest.NewServer(nil)
	gone.Close()

	for _, tc := range []struct{ name, url, path, want string }{
		{"daemon unreachable", gone.URL, file, "version check unavailable"},
		{"daemon hung", hungDaemon(t), file, "version check unavailable"},
		{"store failure", broken.URL, file, "connection refused"},
		{"unhashable file", broken.URL, filepath.Dir(file), "cannot read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runPreToolUse(t, tc.url, "", tc.path)
			wantUnprotected(t, code, stdout, stderr, tc.want)
		})
	}
	t.Run("unreadable hook input", func(t *testing.T) {
		code, stdout, stderr := runHook(t, "", "pre-tool-use", []byte("{"))
		wantUnprotected(t, code, stdout, stderr, "hook input")
	})
}

// A redirect must not carry the team token to another host (ADR-0011 hardening).
func TestNewClientDoesNotForwardBearerOnRedirect(t *testing.T) {
	var leaked string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization")
	}))
	t.Cleanup(other.Close)
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	t.Cleanup(first.Close)
	t.Setenv("CONCORD_ADDR", first.URL)
	t.Setenv("CONCORD_TOKEN", "s3cret")
	_, _ = newClient().Ping(context.Background(), connect.NewRequest(&concordv1.PingRequest{}))
	if leaked != "" {
		t.Fatalf("redirect target received Authorization %q, want none", leaked)
	}
}
