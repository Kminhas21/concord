// Package hook holds the pure, client-side logic the concord-hook binary uses
// to translate Claude Code hook JSON into concord RPCs. It contains no network
// or filesystem calls, so it is unit-testable on its own.
package hook

import (
	"bytes"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Kminhas21/concord/internal/hashing"
)

// ToolInput is the subset of a tool call concord reads.
type ToolInput struct {
	FilePath string `json:"file_path"`
	// NotebookPath is the target of the NotebookEdit tool, which does not use
	// file_path.
	NotebookPath string `json:"notebook_path"`
	Command      string `json:"command"`
	// Prompt and SubagentType are set on the Agent tool.
	Prompt       string `json:"prompt"`
	SubagentType string `json:"subagent_type"`
}

// Input is the subset of Claude Code hook stdin JSON that concord consumes.
type Input struct {
	SessionID string    `json:"session_id"`
	PromptID  string    `json:"prompt_id"`
	AgentID   string    `json:"agent_id"`
	AgentType string    `json:"agent_type"`
	ToolName  string    `json:"tool_name"`
	ToolUseID string    `json:"tool_use_id"`
	ToolInput ToolInput `json:"tool_input"`
}

// ActorID resolves the identity concord keys on: a subagent's agent_id when
// present, otherwise the top-level session_id.
func (i Input) ActorID() string {
	if i.AgentID != "" {
		return i.AgentID
	}
	return i.SessionID
}

// EditPath returns the file an edit tool targets: file_path for most edit tools,
// falling back to notebook_path for NotebookEdit. Without this fallback,
// NotebookEdit edits would carry an empty path and silently skip the version
// check.
func (i Input) EditPath() string {
	if i.ToolInput.FilePath != "" {
		return i.ToolInput.FilePath
	}
	return i.ToolInput.NotebookPath
}

var editTools = map[string]bool{
	"Edit":         true,
	"Write":        true,
	"MultiEdit":    true,
	"NotebookEdit": true,
}

// IsEditTool reports whether name is an edit tool subject to the version check.
func IsEditTool(name string) bool { return editTools[name] }

var shellTools = map[string]bool{
	"Bash":       true,
	"PowerShell": true,
}

// IsShellTool reports whether name is a shell tool whose writes are reconciled
// via the git-status sweep.
func IsShellTool(name string) bool { return shellTools[name] }

// IsDelegation reports whether name is the tool that starts a subagent (Task is
// its older name).
func IsDelegation(name string) bool { return name == "Agent" || name == "Task" }

// DelegationPrefix is the base-filename prefix under which delegation prompts
// wait to be claimed by the subagent they start. PreToolUse knows the prompt but
// not the agent id, SubagentStart the reverse; session, user prompt and agent
// type are what both carry.
func (i Input) DelegationPrefix() string {
	agentType := i.AgentType
	if i.ToolInput.Prompt != "" { // the Agent call: agent_type is the caller's own
		agentType = i.ToolInput.SubagentType
		if agentType == "" {
			agentType = "general-purpose"
		}
	}
	return "concord-delegation-" + hashing.Hash([]byte(i.SessionID+"\x00"+i.PromptID+"\x00"+agentType)) + "-"
}

// RecordReads reports whether read footprint should be recorded, from the
// value of CONCORD_RECORD_READS. It is the opt-in for exploration dedup: off by
// default, so refactor/mechanical agents pay only for write footprint.
func RecordReads(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// RepoRelative maps a path to a form relative to the repo root, using
// forward slashes. A path already relative, or outside the root, or given no
// root, is returned normalized but unchanged. This gives every ingestion point
// (edit tools pass absolute paths; git status passes root-relative ones) one
// common path scale, so predicted and actual footprints compare correctly.
func RepoRelative(root, p string) string {
	p = strings.TrimRight(strings.ReplaceAll(p, `\`, "/"), "/")
	if root == "" {
		return p
	}
	root = strings.TrimRight(strings.ReplaceAll(root, `\`, "/"), "/")
	switch {
	case p == root:
		return "."
	case strings.HasPrefix(p, root+"/"):
		return p[len(root)+1:]
	default:
		return p
	}
}

// FoldCase lowercases a path key on case-insensitive filesystems (Windows,
// macOS) so that Foo.txt and foo.txt resolve to the same concord key; on
// case-sensitive filesystems the path is returned unchanged.
func FoldCase(p string, caseInsensitive bool) string {
	if caseInsensitive {
		return strings.ToLower(p)
	}
	return p
}

// CanonicalPath is the daemon key for a path: repo-relative, forward-slash, and
// case-folded on case-insensitive filesystems. Folding comes first: a tool may
// spell the root's drive letter or directories differently than git does.
func CanonicalPath(root, p string, caseInsensitive bool) string {
	return RepoRelative(FoldCase(root, caseInsensitive), FoldCase(p, caseInsensitive))
}

// pathLikeToken matches whitespace-free tokens that contain a slash (or
// backslash), with an optional drive letter — the conservative shape of a path in
// free-text prompts.
var pathLikeToken = regexp.MustCompile(`(?:\b[A-Za-z]:)?[A-Za-z0-9_.\-/\\]*[/\\][A-Za-z0-9_.\-/\\]+`)

// ExtractPredictedPaths pulls path-like tokens out of a delegation prompt for
// the predicted footprint. It is deliberately conservative (a token must
// contain a slash) since the predicted footprint is advisory; missing a path
// only weakens dedup, never correctness. Results are as written (an absolute path
// stays absolute, for CanonicalPath to resolve), de-duplicated in order.
func ExtractPredictedPaths(prompt string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, m := range pathLikeToken.FindAllString(prompt, -1) {
		m = strings.TrimPrefix(strings.TrimRight(m, `/\.`), "./")
		if m != "" && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

// SnapshotName is the base filename of one shell command's before-snapshot. It
// is keyed on the tool call as well as the actor, so overlapping commands keep
// separate snapshots and one left by a command that never ran is not picked up.
// Hashing yields a filesystem-safe name for any id.
func SnapshotName(actor, toolUseID string) string {
	return "concord-shell-" + hashing.Hash([]byte(actor+"\x00"+toolUseID)) + ".json"
}

// UnknownHash stands for a file that existed but was not hashed. It equals no
// real hash, so such a file is never reconciled.
const UnknownHash = "?"

// Rewrite is one file a shell command changed, as reported to the daemon.
type Rewrite struct {
	Path    string
	NewHash string // "" when the command deleted the file
	// PriorHashes are the forms the file may have had just before the command;
	// the daemon advances only an actor whose read-hash is one of them.
	PriorHashes []string
	// AllowUnread is set when the file was absent or git-clean before and did not
	// receive the content of a dirty file, so as far as the hashes show there was no
	// uncommitted change for the actor to have missed.
	AllowUnread bool
}

// ReconcileTargets attributes a shell command's writes by content delta. before
// holds the hashes of the files dirty just before the command, after the hashes
// of every file it may have written, and committed the possible on-disk hashes
// of files that were clean before (a file in neither did not exist). A file the
// command left untouched (a human's out-of-band edit, say) is excluded. The
// result is sorted for determinism.
func ReconcileTargets(before, after map[string]string, committed map[string][]string) []Rewrite {
	// A move or copy of a dirty file carries content the actor may not have read.
	uncommitted := make(map[string]bool, len(before))
	for _, h := range before {
		uncommitted[h] = h != hashing.Hash(nil) // every empty file is alike
	}
	var out []Rewrite
	for p, h := range after {
		prior, wasDirty := before[p]
		priors := []string{prior} // "" when the file did not exist
		if blobs, wasClean := committed[p]; wasClean && !wasDirty {
			priors = blobs
		} else if h == prior || prior == UnknownHash {
			continue
		}
		out = append(out, Rewrite{
			Path: p, NewHash: h, PriorHashes: priors,
			// Clean before and content unchanged (a mode change): nothing was
			// rewritten, so an actor that never read it still has not.
			AllowUnread: (!wasDirty || prior == "") && !slices.Contains(priors, h) && (h == "" || !uncommitted[h]),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// ParseGitStatus extracts HEAD's commit ("" before the first one) and the
// changed paths from `git status --porcelain=v2 --branch --no-renames -z`.
func ParseGitStatus(out string) (head string, paths []string) {
	// Space-separated fields before the path, by record type.
	fields := map[byte]int{'1': 8, 'u': 10, '?': 1}
	for _, rec := range strings.Split(out, "\x00") {
		if oid, ok := strings.CutPrefix(rec, "# branch.oid "); ok && oid != "(initial)" {
			head = oid
		}
		if rec == "" || fields[rec[0]] == 0 {
			continue
		}
		if f := strings.SplitN(rec, " ", fields[rec[0]]+1); len(f) == fields[rec[0]]+1 {
			paths = append(paths, f[len(f)-1])
		}
	}
	return head, paths
}

// OnlyCommits reports whether HEAD moved away from the commit from solely by
// plain commits, given `git log -g --format="%H %gs"` output (newest first). A
// pull, merge, checkout or reset brings in content the actor did not write.
func OnlyCommits(from, reflog string) bool {
	for _, line := range strings.Split(reflog, "\n") {
		commit, subject, _ := strings.Cut(line, " ")
		if commit == from {
			return true
		}
		if !strings.HasPrefix(subject, "commit: ") && !strings.HasPrefix(subject, "commit (amend): ") {
			return false
		}
	}
	return false
}

// CommittedHashes returns, per path, the hashes a clean file may have on disk,
// given `git cat-file --batch` output for exactly those paths in order. Line
// endings may or may not be converted on checkout (core.autocrlf), so both the
// blob and its CRLF form count. Paths git reports missing are left out.
// shortcut: other checkout filters (LFS, ident) match neither form, so such a
// file is not reconciled; ask git for the filtered form if that matters.
func CommittedHashes(paths []string, batch []byte) map[string][]string {
	m := make(map[string][]string)
	for _, p := range paths {
		header, rest, ok := bytes.Cut(batch, []byte("\n"))
		if !ok {
			break
		}
		batch = rest
		f := strings.Fields(string(header))
		if len(f) < 3 || f[len(f)-2] != "blob" {
			continue // "<object> missing"
		}
		size, err := strconv.Atoi(f[len(f)-1])
		if err != nil || size >= len(batch) {
			break
		}
		blob := batch[:size]
		batch = batch[size+1:]
		m[p] = []string{hashing.Hash(blob)}
		if crlf := bytes.ReplaceAll(blob, []byte("\n"), []byte("\r\n")); !bytes.Contains(blob, []byte("\r\n")) && len(crlf) != size {
			m[p] = append(m[p], hashing.Hash(crlf))
		}
	}
	return m
}
