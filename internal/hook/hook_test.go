package hook_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Kminhas21/concord/internal/hashing"
	"github.com/Kminhas21/concord/internal/hook"
)

func TestActorIDPrefersAgentID(t *testing.T) {
	if got := (hook.Input{AgentID: "agent-7", SessionID: "sess-1"}).ActorID(); got != "agent-7" {
		t.Fatalf("ActorID = %q, want agent-7", got)
	}
	if got := (hook.Input{SessionID: "sess-1"}).ActorID(); got != "sess-1" {
		t.Fatalf("ActorID = %q, want sess-1 (fallback)", got)
	}
}

func TestInputParsesToolFields(t *testing.T) {
	raw := `{"session_id":"s","agent_id":"a","tool_name":"Edit","tool_input":{"file_path":"src/x.go"}}`
	var in hook.Input
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	if in.ToolName != "Edit" || in.ToolInput.FilePath != "src/x.go" || in.ActorID() != "a" {
		t.Fatalf("parsed unexpectedly: %+v", in)
	}
}

func TestEditPathFallsBackToNotebookPath(t *testing.T) {
	// Most edit tools use file_path.
	if got := (hook.Input{ToolInput: hook.ToolInput{FilePath: "src/a.go"}}).EditPath(); got != "src/a.go" {
		t.Fatalf("EditPath (file_path) = %q, want src/a.go", got)
	}
	// NotebookEdit passes notebook_path instead of file_path.
	var nb hook.Input
	if err := json.Unmarshal([]byte(`{"tool_name":"NotebookEdit","tool_input":{"notebook_path":"nb.ipynb"}}`), &nb); err != nil {
		t.Fatal(err)
	}
	if got := nb.EditPath(); got != "nb.ipynb" {
		t.Fatalf("EditPath (notebook_path) = %q, want nb.ipynb — NotebookEdit would bypass the version check", got)
	}
}

func TestToolClassification(t *testing.T) {
	if !hook.IsEditTool("Write") || hook.IsEditTool("Read") {
		t.Fatal("edit-tool classification wrong")
	}
	if !hook.IsShellTool("Bash") || !hook.IsShellTool("PowerShell") || hook.IsShellTool("Edit") {
		t.Fatal("shell-tool classification wrong")
	}
}

func TestRepoRelative(t *testing.T) {
	cases := []struct{ root, in, want string }{
		{"/repo", "/repo/src/a.go", "src/a.go"},
		{`C:\repo`, `C:\repo\src\a.go`, "src/a.go"},   // backslashes normalized
		{"/repo", "/other/x.go", "/other/x.go"},       // outside root: unchanged
		{"", "/abs/x.go", "/abs/x.go"},                // no root: unchanged
		{"/repo", "already/rel.go", "already/rel.go"}, // already relative: unchanged
		{"/repo", "/repo", "."},
	}
	for _, c := range cases {
		if got := hook.RepoRelative(c.root, c.in); got != c.want {
			t.Errorf("RepoRelative(%q,%q) = %q, want %q", c.root, c.in, got, c.want)
		}
	}
}

func TestFoldCase(t *testing.T) {
	if got := hook.FoldCase("Src/A.go", true); got != "src/a.go" {
		t.Errorf("FoldCase(insensitive) = %q, want src/a.go", got)
	}
	if got := hook.FoldCase("Src/A.go", false); got != "Src/A.go" {
		t.Errorf("FoldCase(sensitive) = %q, want Src/A.go", got)
	}
}

func TestRecordReads(t *testing.T) {
	for _, v := range []string{"1", "true", "TRUE", "yes", "on", " on "} {
		if !hook.RecordReads(v) {
			t.Fatalf("RecordReads(%q) = false, want true", v)
		}
	}
	for _, v := range []string{"", "0", "false", "no", "off", "maybe"} {
		if hook.RecordReads(v) {
			t.Fatalf("RecordReads(%q) = true, want false", v)
		}
	}
}

func TestExtractPredictedPaths(t *testing.T) {
	prompt := "Refactor src/auth/login.go and update pkg/db/schema.go; see e.g. the notes. Also touch src/auth/login.go again."
	got := hook.ExtractPredictedPaths(prompt)
	want := []string{"src/auth/login.go", "pkg/db/schema.go"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractPredictedPaths = %v, want %v", got, want)
	}
}

func TestExtractPredictedPathsKeepsAbsoluteAndDotPaths(t *testing.T) {
	prompt := `Fix C:\repo\src\a.go, C:/repo/b/c.go, /repo/d/e.go, ./f/g.go and .github/ci.yml. See https://x.example/doc.`
	got := hook.ExtractPredictedPaths(prompt)
	want := []string{`C:\repo\src\a.go`, "C:/repo/b/c.go", "/repo/d/e.go", "f/g.go", ".github/ci.yml", "//x.example/doc"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractPredictedPaths = %q, want %q", got, want)
	}
}

func TestReconcileTargets(t *testing.T) {
	before := map[string]string{
		"victim.go":    "human2", // a human's edit the command left alone
		"rewritten.go": "old3",
		"unhashed.go":  hook.UnknownHash,
		"removed.go":   "", // already deleted; the command recreated it
	}
	after := map[string]string{
		"victim.go":    "human2",
		"rewritten.go": "new4",
		"unhashed.go":  "new",
		"removed.go":   "new",
		"clean.go":     "new6",
		"chmod.go":     "blob7", // clean before, only its mode changed
		"created.go":   "fresh5",
		"deleted.go":   "",
	}
	committed := map[string][]string{
		"clean.go":     {"blob6", "crlf6"},
		"chmod.go":     {"blob7"},
		"deleted.go":   {"blob8"},
		"rewritten.go": {"blob3"}, // dirty before: the committed form is not the prior
	}
	want := []hook.Rewrite{
		{Path: "chmod.go", NewHash: "blob7", PriorHashes: []string{"blob7"}},
		{Path: "clean.go", NewHash: "new6", PriorHashes: []string{"blob6", "crlf6"}, AllowUnread: true},
		{Path: "created.go", NewHash: "fresh5", PriorHashes: []string{""}, AllowUnread: true},
		{Path: "deleted.go", NewHash: "", PriorHashes: []string{"blob8"}, AllowUnread: true},
		{Path: "removed.go", NewHash: "new", PriorHashes: []string{""}, AllowUnread: true},
		{Path: "rewritten.go", NewHash: "new4", PriorHashes: []string{"old3"}},
	}
	if got := hook.ReconcileTargets(before, after, committed); !reflect.DeepEqual(got, want) {
		t.Fatalf("ReconcileTargets = %+v, want %+v", got, want)
	}
}

func TestSnapshotName(t *testing.T) {
	a := hook.SnapshotName("agent-7", "toolu_1")
	// Stable for one command, distinct per actor and per command, and a
	// filesystem-safe base name (no separators) so it lives cleanly in the temp dir.
	if a != hook.SnapshotName("agent-7", "toolu_1") {
		t.Fatal("SnapshotName is not stable for one command")
	}
	if a == hook.SnapshotName("agent-8", "toolu_1") || a == hook.SnapshotName("agent-7", "toolu_2") {
		t.Fatal("SnapshotName collides across actors or commands")
	}
	if strings.ContainsAny(a, `/\`) {
		t.Fatalf("SnapshotName %q contains a path separator", a)
	}
	// An actor id with path-hostile characters still yields a safe name.
	if got := hook.SnapshotName("sess/../..\\x:y", "../a"); strings.ContainsAny(got, `/\:`) {
		t.Fatalf("SnapshotName did not sanitize hostile actor id: %q", got)
	}
}

func TestParseGitStatus(t *testing.T) {
	// Record layouts from git-status(1), porcelain v2 with -z: paths are verbatim.
	out := strings.Join([]string{
		"# branch.oid 1f4c",
		"# branch.head main",
		"1 .M N... 100644 100644 100644 aaa aaa cmd/main.go",
		"1 D. N... 100644 000000 000000 aaa 000 old name.go",
		"u UU N... 100644 100644 100644 100644 aaa bbb ccc merge -> d.go",
		"? new/caf\u00e9 \"x\".go",
		"",
	}, "\x00")
	head, got := hook.ParseGitStatus(out)
	want := []string{"cmd/main.go", "old name.go", "merge -> d.go", "new/caf\u00e9 \"x\".go"}
	if head != "1f4c" || !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseGitStatus = %q %#v, want 1f4c %#v", head, got, want)
	}
	if head, got := hook.ParseGitStatus("# branch.oid (initial)\x00"); head != "" || got != nil {
		t.Fatalf("ParseGitStatus before the first commit = %q %v, want none", head, got)
	}
}

func TestOnlyCommits(t *testing.T) {
	for _, tc := range []struct {
		reflog string
		want   bool
	}{
		{"c2 commit: b\nc1 commit (amend): a\nc0 pull: Fast-forward", true},
		{"c2 commit: b\nc1 pull: Fast-forward\nc0 commit: a", false},
		{"c1 commit (merge): Merge branch 'theirs'\nc0 commit: a", false},
		{"c2 commit: b", false}, // the old HEAD is not in the reflog
		{"", false},
	} {
		if got := hook.OnlyCommits("c0", tc.reflog); got != tc.want {
			t.Errorf("OnlyCommits(%q) = %v, want %v", tc.reflog, got, tc.want)
		}
	}
}

func TestCommittedHashes(t *testing.T) {
	batch := "aaa blob 4\na\nb\n\nhead:no such missing\nbbb blob 3\nx\r\n\nccc blob 0\n\n"
	got := hook.CommittedHashes([]string{"lf", "no such", "crlf", "empty"}, []byte(batch))
	want := map[string][]string{
		"lf":    {hashing.Hash([]byte("a\nb\n")), hashing.Hash([]byte("a\r\nb\r\n"))},
		"crlf":  {hashing.Hash([]byte("x\r\n"))},
		"empty": {hashing.Hash(nil)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CommittedHashes = %v, want %v", got, want)
	}
}

func TestCanonicalPath(t *testing.T) {
	for _, c := range []struct {
		root, in    string
		insensitive bool
		want        string
	}{
		{"C:/Work/Repo", `c:\work\repo\Src\A.go`, true, "src/a.go"},
		{"C:/Work/Repo", "C:/WORK/Repo/src/a.go", true, "src/a.go"},
		{"C:/Work/Repo", "Src/A.go", true, "src/a.go"},
		{"C:/Work/Repo", "C:/Work/Repository/A.go", true, "c:/work/repository/a.go"},
		{"/work/Repo", "/work/Repo/Src/A.go", false, "Src/A.go"},
		{"/work/Repo", "/work/repo/Src/A.go", false, "/work/repo/Src/A.go"},
	} {
		if got := hook.CanonicalPath(c.root, c.in, c.insensitive); got != c.want {
			t.Errorf("CanonicalPath(%q, %q, %v) = %q, want %q", c.root, c.in, c.insensitive, got, c.want)
		}
	}
}
