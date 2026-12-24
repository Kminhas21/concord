// Command concord-hook is the thin client Claude Code invokes as a hook. Each
// subcommand reads hook JSON on stdin, makes one RPC to the concord daemon, and
// sets its exit code. Correctness hooks (pre-tool-use) fail open when the daemon
// is unreachable so a crashed daemon never bricks editing; advisory hooks always
// exit 0.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	concordv1 "github.com/Kminhas21/concord/gen/concord/v1"
	"github.com/Kminhas21/concord/gen/concord/v1/concordv1connect"
	"github.com/Kminhas21/concord/internal/hashing"
	"github.com/Kminhas21/concord/internal/hook"
	"github.com/Kminhas21/concord/internal/rpcaddr"
)

func daemonURL() string {
	addr := os.Getenv("CONCORD_ADDR")
	if addr == "" {
		addr = rpcaddr.Default
	}
	if strings.Contains(addr, "://") {
		return addr
	}
	return "http://" + addr
}

// bearerTransport adds the team token (ADR-0011) to every request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// rpcBudget bounds all RPCs of one hook process together, so a daemon that
// accepts connections but never answers does not stall the agent. gitBudget
// bounds one git call. The sample settings' hook timeout backs both up.
const (
	rpcBudget = 2 * time.Second
	gitBudget = 5 * time.Second
)

func newClient() concordv1connect.CoordinationServiceClient {
	hc := http.DefaultClient
	// Trimmed: a Kubernetes Secret value often ends in a newline.
	if tok := strings.TrimSpace(os.Getenv("CONCORD_TOKEN")); tok != "" {
		// concord never redirects; refuse to follow so the token is not re-sent to another host.
		hc = &http.Client{Transport: bearerTransport{tok}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return concordv1connect.NewCoordinationServiceClient(hc, daemonURL())
}

var (
	rootOnce sync.Once
	rootVal  string
)

// repoRoot returns the git working-tree root of the hook's working directory,
// or "" when not in a git repo. Memoized for the process.
func repoRoot() string {
	rootOnce.Do(func() {
		out, err := runGit(context.Background(), ".", "", "rev-parse", "--show-toplevel")
		if err == nil {
			rootVal = strings.TrimSpace(out)
		}
	})
	return rootVal
}

// caseInsensitiveFS is true on filesystems where paths differing only in case
// name the same file (Windows, macOS).
var caseInsensitiveFS = runtime.GOOS == "windows" || runtime.GOOS == "darwin"

// canonical is the daemon key for a path, so every ingestion point (edit tools'
// absolute file_path, git status' root-relative paths) agrees on one key for one
// file.
func canonical(p string) string {
	return hook.CanonicalPath(repoRoot(), p, caseInsensitiveFS)
}

func readInput() (hook.Input, error) {
	var in hook.Input
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return in, err
	}
	if len(data) == 0 {
		return in, nil
	}
	err = json.Unmarshal(data, &in)
	return in, err
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: concord-hook <pre-tool-use|post-tool-use|subagent-start>")
		os.Exit(2)
	}
	in, err := readInput()
	if err != nil {
		// Never block on our own parse failure.
		if os.Args[1] == "pre-tool-use" {
			failOpen(fmt.Sprintf("cannot read the hook input, edit UNPROTECTED: %v", err))
		}
		fmt.Fprintln(os.Stderr, "concord-hook: reading input:", err)
		os.Exit(0)
	}

	ctx := context.Background()
	switch os.Args[1] {
	case "pre-tool-use":
		preToolUse(ctx, in)
	case "post-tool-use":
		postToolUse(ctx, in)
	case "subagent-start":
		subagentStart(ctx, in)
	default:
		fmt.Fprintln(os.Stderr, "concord-hook: unknown subcommand:", os.Args[1])
		os.Exit(0)
	}
}

// failOpen lets the edit proceed unchecked, and says so. Claude Code shows a
// systemMessage to the user but hides the stderr of a hook that exits 0. There is
// no permissionDecision, so the normal permission flow is unchanged.
func failOpen(warning string) {
	warning = "concord: " + warning
	fmt.Fprintln(os.Stderr, warning)
	_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"systemMessage": warning})
	os.Exit(0)
}

// preToolUse runs the version check on edit tools, stashes the prompt of a
// delegation for the subagent it starts, and on shell tools snapshots
// the working tree's dirty-file hashes so the PostToolUse sweep can attribute
// the command's own writes. It exits 2 to block a stale edit, and fails open
// (exit 0, with a visible warning) if the check could not run.
func preToolUse(ctx context.Context, in hook.Input) {
	if hook.IsShellTool(in.ToolName) {
		snapshotDirtyState(ctx, in)
		os.Exit(0)
	}
	if hook.IsDelegation(in.ToolName) {
		stashDelegation(in)
		os.Exit(0)
	}
	raw := in.EditPath()
	if !hook.IsEditTool(in.ToolName) || raw == "" {
		os.Exit(0)
	}
	currentHash, _, err := hashing.HashFile(raw) // hash the real file on disk
	if err != nil {
		failOpen(fmt.Sprintf("cannot read the file, edit UNPROTECTED: %v", err))
	}
	key := canonical(raw)
	ctx, cancel := context.WithTimeout(ctx, rpcBudget)
	defer cancel()
	resp, err := newClient().CheckEdit(ctx, connect.NewRequest(&concordv1.CheckEditRequest{
		ActorId:     in.ActorID(),
		Path:        key,
		CurrentHash: currentHash,
	}))
	if connect.CodeOf(err) == connect.CodeUnauthenticated {
		// A bad credential must not block the team (ADR-0011).
		failOpen("auth rejected — edits UNPROTECTED, check CONCORD_TOKEN")
	}
	if err != nil {
		failOpen(fmt.Sprintf("version check unavailable, edit UNPROTECTED: %v", err))
	}
	if !resp.Msg.GetAllowed() {
		fmt.Fprintln(os.Stderr, resp.Msg.GetMessage())
		os.Exit(2)
	}
	os.Exit(0)
}

// postToolUse records footprint and advances read-hashes. It is advisory and
// always exits 0.
func postToolUse(ctx context.Context, in hook.Input) {
	// Here because it runs often: a denied delegation's prompt must not linger.
	removeOld("concord-delegation-*", delegationMaxAge)
	c := newClient()
	actor := in.ActorID()
	switch {
	case in.ToolName == "Read":
		raw := in.ToolInput.FilePath
		key := canonical(raw)
		ctx, cancel := context.WithTimeout(ctx, rpcBudget)
		defer cancel()
		recordRead(ctx, c, actor, key, raw)
		// Exploration dedup: opt in with CONCORD_RECORD_READS to also add reads
		// to the actual footprint (SPEC user story 16).
		if hook.RecordReads(os.Getenv("CONCORD_RECORD_READS")) {
			appendActual(ctx, c, actor, key)
		}
	case hook.IsEditTool(in.ToolName):
		// Advance the actor's own read-hash to the post-edit content so it is not
		// blocked on its own change, and record the write in the footprint.
		raw := in.EditPath()
		key := canonical(raw)
		ctx, cancel := context.WithTimeout(ctx, rpcBudget)
		defer cancel()
		recordRead(ctx, c, actor, key, raw)
		appendActual(ctx, c, actor, key)
	case hook.IsShellTool(in.ToolName):
		reconcileShellWrites(ctx, c, in)
	}
	os.Exit(0)
}

// subagentStart registers the predicted footprint from the delegation prompt
// stashed for this subagent. With none (a resumed subagent, say) it makes no RPC.
// Best-effort; always exits 0.
func subagentStart(ctx context.Context, in hook.Input) {
	if in.AgentID == "" {
		os.Exit(0)
	}
	prompt := takeDelegation(in)
	if prompt == "" {
		os.Exit(0)
	}
	paths := hook.ExtractPredictedPaths(prompt)
	for i, p := range paths {
		paths[i] = canonical(p)
	}
	ctx, cancel := context.WithTimeout(ctx, rpcBudget)
	defer cancel()
	_, _ = newClient().RegisterPredicted(ctx, connect.NewRequest(&concordv1.RegisterPredictedRequest{
		ActorId: in.AgentID, IntentText: prompt, PredictedPaths: paths,
	}))
	os.Exit(0)
}

// delegationMaxAge bounds how long a stashed prompt waits for its subagent, so
// one whose Agent call was denied is not taken for a later one.
const delegationMaxAge = 2 * time.Minute

// stashDelegation leaves an Agent call's prompt for the SubagentStart hook.
// Names sort by time, so subagents of one type take them in delegation order.
func stashDelegation(in hook.Input) {
	removeOld("concord-delegation-*", delegationMaxAge)
	if in.ToolInput.Prompt == "" {
		return
	}
	name := fmt.Sprintf("%s%020d-%d.txt", in.DelegationPrefix(), time.Now().UnixNano(), os.Getpid())
	path := filepath.Join(os.TempDir(), name)
	// Renamed into place so a concurrent take never reads half a prompt.
	if os.WriteFile(path+".tmp", []byte(in.ToolInput.Prompt), 0o600) == nil {
		_ = os.Rename(path+".tmp", path)
	}
}

// takeDelegation takes the oldest prompt stashed for in's agent type, or "".
func takeDelegation(in hook.Input) string {
	removeOld("concord-delegation-*", delegationMaxAge)
	files, _ := filepath.Glob(filepath.Join(os.TempDir(), in.DelegationPrefix()+"*.txt"))
	for _, f := range files { // Glob sorts, and names sort by time
		// Exclusive creation has one winner on every platform; removing or
		// renaming the prompt itself can succeed twice on Windows.
		taken, err := os.OpenFile(f+".taken", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			continue
		}
		_ = taken.Close()
		prompt, err := os.ReadFile(f)
		_ = os.Remove(f) // before the marker, so a latecomer finds no prompt
		_ = os.Remove(f + ".taken")
		if err == nil {
			return string(prompt)
		}
	}
	return ""
}

// recordRead hashes the file at fsPath and records it under the daemon key
// (which is the canonical, repo-relative form of the same path).
func recordRead(ctx context.Context, c concordv1connect.CoordinationServiceClient, actor, key, fsPath string) {
	if key == "" {
		return
	}
	h, exists, err := hashing.HashFile(fsPath)
	if err != nil || !exists {
		return
	}
	_, _ = c.RecordRead(ctx, connect.NewRequest(&concordv1.RecordReadRequest{
		ActorId: actor, Path: key, Hash: h,
	}))
}

func appendActual(ctx context.Context, c concordv1connect.CoordinationServiceClient, actor, path string) {
	if path == "" {
		return
	}
	_, _ = c.AppendActual(ctx, connect.NewRequest(&concordv1.AppendActualRequest{
		ActorId: actor, Path: path,
	}))
}

// snapshotPath is the temp file holding the snapshot of one shell command,
// between its PreToolUse and PostToolUse hooks.
func snapshotPath(in hook.Input) string {
	return filepath.Join(os.TempDir(), hook.SnapshotName(in.ActorID(), in.ToolUseID))
}

// removeOld deletes temp files left by tool calls that never completed (denied
// or interrupted).
func removeOld(pattern string, maxAge time.Duration) {
	files, _ := filepath.Glob(filepath.Join(os.TempDir(), pattern))
	for _, f := range files {
		if info, err := os.Stat(f); err == nil && time.Since(info.ModTime()) > maxAge {
			_ = os.Remove(f)
		}
	}
}

// runGit runs git in root and returns its output.
func runGit(ctx context.Context, root, stdin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitBudget)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	cmd.WaitDelay = time.Second // a grandchild holding the output pipe must not outlive the budget
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	return string(out), err
}

// snapshot is the working tree just before a shell command: the commit it was
// based on and the hashes of its dirty files, keyed by root-relative path.
type snapshot struct {
	Root  string            `json:"root"`
	Head  string            `json:"head"`
	Dirty map[string]string `json:"dirty"`
}

// takeSnapshot scans the working tree. ok is false when git status failed,
// which must not be mistaken for a clean tree.
func takeSnapshot(ctx context.Context, root string) (s snapshot, ok bool) {
	out, err := runGit(ctx, root, "", "status", "--porcelain=v2", "--branch", "--no-ahead-behind", "--no-renames", "-uall", "-z")
	if err != nil {
		return s, false
	}
	head, paths := hook.ParseGitStatus(out)
	return snapshot{Root: root, Head: head, Dirty: hashFiles(root, paths)}, true
}

// hashBudget bounds hashing per scan, so a repository with a huge untracked tree
// does not stall every shell call. Files past it are not reconciled; git lists
// tracked changes first, so untracked files are the ones to go.
const hashBudget = 2 * time.Second

// hashFiles maps each path to its on-disk hash: "" when the file does not
// exist, hook.UnknownHash when it cannot be read or the budget ran out.
func hashFiles(root string, paths []string) map[string]string {
	m := make(map[string]string, len(paths))
	deadline := time.Now().Add(hashBudget)
	for _, p := range paths {
		if time.Now().After(deadline) {
			m[p] = hook.UnknownHash
			continue
		}
		h, _, err := hashing.HashFile(filepath.Join(root, p))
		if err != nil {
			h = hook.UnknownHash
		}
		m[p] = h
	}
	return m
}

// snapshotDirtyState records the working tree just before a shell command
// runs. On git failure it writes nothing, so the post-command sweep, finding no
// snapshot, reconciles nothing: correctness before the convenience of avoiding a
// false self-block.
func snapshotDirtyState(ctx context.Context, in hook.Input) {
	removeOld("concord-shell-*", 24*time.Hour)
	root := repoRoot()
	if root == "" {
		return // not a git repo: the reconcile sweep is a no-op anyway (accepted gap)
	}
	before, ok := takeSnapshot(ctx, root)
	if !ok {
		return
	}
	b, err := json.Marshal(before)
	if err != nil {
		return
	}
	_ = os.WriteFile(snapshotPath(in), b, 0o600)
}

// readSnapshot loads the before-command snapshot. ok is false when none exists
// (the PreToolUse shell hook did not run, or git failed then) or it is
// unreadable.
func readSnapshot(path string) (s snapshot, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return s, false
	}
	return s, json.Unmarshal(b, &s) == nil
}

// shellRewrites returns the files the shell command between before and now
// changed. Files are the command's own when their content changed in the working
// tree or in a commit it made; content that arrived with a moved HEAD (a pull,
// a checkout) is someone else's and is left out, so it must be read first.
func shellRewrites(ctx context.Context, before snapshot) []hook.Rewrite {
	now, ok := takeSnapshot(ctx, before.Root)
	if !ok {
		return nil
	}
	after := now.Dirty
	var recheck []string
	for p := range before.Dirty {
		if _, dirty := after[p]; !dirty {
			recheck = append(recheck, p) // reverted or committed by the command
		}
	}
	var foreign []string
	if now.Head != before.Head {
		if before.Head == "" {
			return nil // shortcut: a repository's first commit is not attributed; the actor re-reads
		}
		reflog, err := runGit(ctx, before.Root, "", "log", "-g", "-n", "100", "--format=%H %gs", "HEAD", "--")
		if err != nil {
			return nil
		}
		diff, err := runGit(ctx, before.Root, "", "diff", "--name-only", "--no-renames", "-z", before.Head, now.Head, "--")
		if err != nil {
			return nil
		}
		moved := strings.FieldsFunc(diff, func(r rune) bool { return r == 0 })
		if hook.OnlyCommits(before.Head, reflog) {
			recheck = append(recheck, moved...)
		} else {
			foreign = moved
		}
	}
	for p, h := range hashFiles(before.Root, recheck) {
		after[p] = h
	}
	for _, p := range foreign {
		delete(after, p)
	}

	var clean []string
	for p, h := range after {
		_, wasDirty := before.Dirty[p]
		switch {
		case h == hook.UnknownHash || strings.Contains(p, "\n"): // cat-file takes one object per line
			delete(after, p)
		case !wasDirty && before.Head != "":
			clean = append(clean, p)
		}
	}
	var committed map[string][]string
	if len(clean) > 0 {
		objects := before.Head + ":" + strings.Join(clean, "\n"+before.Head+":") + "\n"
		batch, err := runGit(ctx, before.Root, objects, "cat-file", "--batch")
		if err != nil {
			return nil
		}
		committed = hook.CommittedHashes(clean, []byte(batch))
	}
	return hook.ReconcileTargets(before.Dirty, after, committed)
}

// reconcileShellWrites reports the files the actor's shell command wrote, so
// the daemon can advance the actor's read-hash where it was current before the
// command (ADR-0008). Without a snapshot it reconciles nothing. Silently does
// nothing outside a git working tree.
func reconcileShellWrites(ctx context.Context, c concordv1connect.CoordinationServiceClient, in hook.Input) {
	actor := in.ActorID()
	snap := snapshotPath(in)
	before, ok := readSnapshot(snap)
	_ = os.Remove(snap) // one snapshot per command
	// In another repository the same relative path names a different file.
	if !ok || before.Root != repoRoot() {
		return
	}
	rewrites := shellRewrites(ctx, before)
	ctx, cancel := context.WithTimeout(ctx, rpcBudget)
	defer cancel()
	for _, w := range rewrites {
		_, _ = c.ReconcileFileChange(ctx, connect.NewRequest(&concordv1.ReconcileFileChangeRequest{
			ActorId: actor, Path: canonical(w.Path), NewHash: w.NewHash, PriorHashes: w.PriorHashes, AllowUnread: w.AllowUnread,
		}))
	}
	// Footprints second: if the budget runs out, the advisory part is what is lost.
	for _, w := range rewrites {
		appendActual(ctx, c, actor, canonical(w.Path))
	}
}
