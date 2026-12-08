package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/migrationcore/migrationcore/shared/config"
)

var (
	// ErrNoChangesProduced indicates the BYO-CLI exited without modifying any file in the worktree.
	ErrNoChangesProduced = errors.New("no changes produced in target worktree")

	immutableForbiddenPatterns = []string{
		"config.yaml",
		"test-plan.json",
		"**/test-plan.json",
		"parity-report*.json",
		"**/parity-report*.json",
		"workers/**",
		"validations/**",
		".migrationcore/**",
		".git/**",
		".github/**",
	}
)

// PolicyViolationError reports a Tamper Guard violation triggered by an AI patch.
type PolicyViolationError struct {
	Rule   string
	Path   string
	Detail string
}

func (e *PolicyViolationError) Error() string {
	if e.Path != "" {
		return fmt.Sprintf("tamper guard violation [%s] on %q: %s", e.Rule, e.Path, e.Detail)
	}
	return fmt.Sprintf("tamper guard violation [%s]: %s", e.Rule, e.Detail)
}

// Worktree identifies an isolated detached git worktree assigned to a single run.
type Worktree struct {
	RunID   string
	Path    string
	BaseSHA string
}

// DiffReport summarizes validated file changes inside a worktree.
type DiffReport struct {
	FilesModified []string
	LinesAdded    int
	LinesRemoved  int
	UnifiedDiff   string
}

// Manager handles isolated git worktrees, Tamper Guard verification, checkpoint commits,
// rollbacks, and safe patch/branch export.
type Manager struct {
	targetRepoPath string
	legacyRepoPath string
	worktreesDir   string
	secCfg         config.SecurityConfig
}

// NewManager constructs a sandbox Manager for a target repository.
func NewManager(targetRepoPath, legacyRepoPath, worktreesDir string, secCfg config.SecurityConfig) *Manager {
	return &Manager{
		targetRepoPath: filepath.Clean(targetRepoPath),
		legacyRepoPath: filepath.Clean(legacyRepoPath),
		worktreesDir:   filepath.Clean(worktreesDir),
		secCfg:         secCfg,
	}
}

// ResolveHeadSHA returns the current HEAD commit SHA of repoPath.
func (m *Manager) ResolveHeadSHA(ctx context.Context, repoPath string) (string, error) {
	out, err := runGit(ctx, repoPath, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("resolve HEAD in %q: %w", repoPath, err)
	}
	return strings.TrimSpace(out), nil
}

// CreateWorktree creates a detached git worktree under worktreesDir/<runID> at baseSHA
// without touching the user's primary target working tree.
func (m *Manager) CreateWorktree(ctx context.Context, runID, baseSHA string) (*Worktree, error) {
	if strings.TrimSpace(runID) == "" || strings.Contains(runID, "/") || strings.Contains(runID, "..") {
		return nil, fmt.Errorf("invalid run_id for worktree: %q", runID)
	}
	if err := os.MkdirAll(m.worktreesDir, 0o755); err != nil {
		return nil, fmt.Errorf("create worktrees dir: %w", err)
	}

	absWT, err := filepath.Abs(filepath.Join(m.worktreesDir, runID))
	if err != nil {
		return nil, fmt.Errorf("resolve worktree path: %w", err)
	}

	if _, err := os.Stat(absWT); err == nil {
		_, _ = runGit(ctx, m.targetRepoPath, "worktree", "remove", "--force", absWT)
		_ = os.RemoveAll(absWT)
	}
	_, _ = runGit(ctx, m.targetRepoPath, "worktree", "prune")

	if _, err := runGit(ctx, m.targetRepoPath, "worktree", "add", "--detach", absWT, baseSHA); err != nil {
		return nil, fmt.Errorf("git worktree add %s: %w", absWT, err)
	}

	return &Worktree{
		RunID:   runID,
		Path:    absWT,
		BaseSHA: baseSHA,
	}, nil
}

// InspectAndGuard executes the mandatory post-CLI Tamper Guard verification on wt:
// checks for non-empty changes, rejects symlink escapes, enforces forbidden/allowed path
// policies, enforces max_files_modified and max_diff_lines, and collects unified diff.
func (m *Manager) InspectAndGuard(ctx context.Context, wt *Worktree) (*DiffReport, error) {
	if wt == nil || wt.Path == "" {
		return nil, fmt.Errorf("worktree is nil")
	}

	rawStatus, err := runGitRaw(ctx, wt.Path, "status", "--porcelain=v1", "-z", "-uall")
	if err != nil {
		return nil, fmt.Errorf("git status in worktree: %w", err)
	}

	changedPaths, untrackedPaths := parsePorcelainZ(rawStatus)
	if len(changedPaths) == 0 {
		return nil, ErrNoChangesProduced
	}

	wtReal, err := filepath.EvalSymlinks(wt.Path)
	if err != nil {
		return nil, fmt.Errorf("resolve worktree realpath: %w", err)
	}
	wtReal = filepath.Clean(wtReal)

	legacyReal := ""
	if m.legacyRepoPath != "" {
		if lr, err := filepath.EvalSymlinks(m.legacyRepoPath); err == nil {
			legacyReal = filepath.Clean(lr)
		}
	}

	for _, relPath := range changedPaths {
		if err := m.validateChangedPath(wtReal, legacyReal, relPath); err != nil {
			return nil, err
		}
	}

	maxFiles := m.secCfg.MaxFilesModified
	if maxFiles <= 0 {
		maxFiles = 15
	}
	if len(changedPaths) > maxFiles {
		return nil, &PolicyViolationError{
			Rule:   "max_files_modified",
			Detail: fmt.Sprintf("modified %d files (limit %d)", len(changedPaths), maxFiles),
		}
	}

	added, removed, err := m.countDiffLines(ctx, wt.Path, untrackedPaths)
	if err != nil {
		return nil, err
	}
	maxLines := m.secCfg.MaxDiffLines
	if maxLines <= 0 {
		maxLines = 500
	}
	if added+removed > maxLines {
		return nil, &PolicyViolationError{
			Rule:   "max_diff_lines",
			Detail: fmt.Sprintf("diff touches %d lines (+%d/-%d, limit %d)", added+removed, added, removed, maxLines),
		}
	}

	diffText, err := runGit(ctx, wt.Path, "diff", "--no-color", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("git diff HEAD: %w", err)
	}
	for _, up := range untrackedPaths {
		if content, readErr := os.ReadFile(filepath.Join(wtReal, filepath.FromSlash(up))); readErr == nil {
			diffText += fmt.Sprintf("\ndiff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n", up, up, up)
			sc := bufio.NewScanner(bytes.NewReader(content))
			for sc.Scan() {
				diffText += "+" + sc.Text() + "\n"
			}
		}
	}

	return &DiffReport{
		FilesModified: changedPaths,
		LinesAdded:    added,
		LinesRemoved:  removed,
		UnifiedDiff:   diffText,
	}, nil
}

func (m *Manager) validateChangedPath(wtReal, legacyReal, relSlash string) error {
	cleanSlash := filepath.ToSlash(strings.TrimSpace(relSlash))
	if cleanSlash == "" || strings.HasPrefix(cleanSlash, "/") || hasDotDot(cleanSlash) {
		return &PolicyViolationError{
			Rule:   "path_traversal",
			Path:   relSlash,
			Detail: "absolute or parent-traversal path is forbidden",
		}
	}

	fullPath := filepath.Join(wtReal, filepath.FromSlash(cleanSlash))
	if info, lerr := os.Lstat(fullPath); lerr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			resolved, rerr := filepath.EvalSymlinks(fullPath)
			if rerr != nil {
				// Also inspect raw symlink target to catch dangling external links.
				if linkTarget, rlErr := os.Readlink(fullPath); rlErr == nil && filepath.IsAbs(linkTarget) {
					return &PolicyViolationError{
						Rule:   "symlink_escape",
						Path:   cleanSlash,
						Detail: fmt.Sprintf("absolute symlink target %q is forbidden", linkTarget),
					}
				}
				return &PolicyViolationError{
					Rule:   "symlink_escape",
					Path:   cleanSlash,
					Detail: fmt.Sprintf("unresolvable symlink rejected: %v", rerr),
				}
			}
			if !isContainedIn(wtReal, resolved) {
				return &PolicyViolationError{
					Rule:   "symlink_escape",
					Path:   cleanSlash,
					Detail: fmt.Sprintf("symlink resolves outside worktree to %q", resolved),
				}
			}
			if legacyReal != "" && isContainedIn(legacyReal, resolved) {
				return &PolicyViolationError{
					Rule:   "legacy_symlink",
					Path:   cleanSlash,
					Detail: "symlink targets legacy repository",
				}
			}
		} else {
			if parentReal, perr := filepath.EvalSymlinks(filepath.Dir(fullPath)); perr == nil {
				if !isContainedIn(wtReal, parentReal) {
					return &PolicyViolationError{
						Rule:   "symlink_escape",
						Path:   cleanSlash,
						Detail: fmt.Sprintf("parent directory escapes worktree to %q", parentReal),
					}
				}
			}
		}
	}

	// Always enforce immutable protected paths first.
	if matchesAnyGlob(cleanSlash, immutableForbiddenPatterns) || matchesAnyGlob(cleanSlash, m.secCfg.ForbiddenPaths) {
		return &PolicyViolationError{
			Rule:   "forbidden_path",
			Path:   cleanSlash,
			Detail: "file is protected by forbidden_paths policy",
		}
	}

	if len(m.secCfg.AllowedPaths) > 0 && !matchesAnyGlob(cleanSlash, m.secCfg.AllowedPaths) {
		return &PolicyViolationError{
			Rule:   "allowed_paths",
			Path:   cleanSlash,
			Detail: "file is outside security.allowed_paths",
		}
	}
	return nil
}

func (m *Manager) countDiffLines(ctx context.Context, wtPath string, untracked []string) (int, int, error) {
	numstat, err := runGit(ctx, wtPath, "diff", "--numstat", "HEAD")
	if err != nil {
		return 0, 0, fmt.Errorf("git diff --numstat: %w", err)
	}
	var added, removed int
	sc := bufio.NewScanner(strings.NewReader(numstat))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 3 {
			continue
		}
		if a, err := strconv.Atoi(fields[0]); err == nil {
			added += a
		}
		if r, err := strconv.Atoi(fields[1]); err == nil {
			removed += r
		}
	}

	for _, up := range untracked {
		raw, err := os.ReadFile(filepath.Join(wtPath, filepath.FromSlash(up)))
		if err != nil {
			continue
		}
		if len(raw) == 0 {
			continue
		}
		lines := bytes.Count(raw, []byte("\n"))
		if raw[len(raw)-1] != '\n' {
			lines++
		}
		added += lines
	}
	return added, removed, nil
}

// CommitCheckpoint stages and commits validated changes inside the isolated worktree.
func (m *Manager) CommitCheckpoint(ctx context.Context, wt *Worktree, attemptNum int) (string, error) {
	if wt == nil {
		return "", fmt.Errorf("worktree is nil")
	}
	if _, err := runGit(ctx, wt.Path, "add", "-A"); err != nil {
		return "", fmt.Errorf("git add in worktree: %w", err)
	}
	msg := fmt.Sprintf("mc: healing attempt %d", attemptNum)
	if _, err := runGit(ctx, wt.Path,
		"-c", "user.name=MigrationCore",
		"-c", "user.email=bot@migrationcore.local",
		"commit", "--no-verify", "-m", msg,
	); err != nil {
		return "", fmt.Errorf("git commit checkpoint: %w", err)
	}
	return m.ResolveHeadSHA(ctx, wt.Path)
}

// RollbackTo resets the isolated worktree back to sha and deletes untracked artifacts.
func (m *Manager) RollbackTo(ctx context.Context, wt *Worktree, sha string) error {
	if wt == nil {
		return fmt.Errorf("worktree is nil")
	}
	if strings.TrimSpace(sha) == "" {
		return fmt.Errorf("rollback sha is empty")
	}
	if _, err := runGit(ctx, wt.Path, "reset", "--hard", sha); err != nil {
		return fmt.Errorf("git reset --hard %s: %w", sha, err)
	}
	if _, err := runGit(ctx, wt.Path, "clean", "-fd"); err != nil {
		return fmt.Errorf("git clean -fd: %w", err)
	}
	return nil
}

// ExportPatch produces a unified git diff between baseSHA and bestSHA.
func (m *Manager) ExportPatch(ctx context.Context, wt *Worktree, baseSHA, bestSHA string) (string, error) {
	repo := m.targetRepoPath
	if wt != nil && wt.Path != "" {
		repo = wt.Path
	}
	out, err := runGit(ctx, repo, "diff", "--no-color", baseSHA, bestSHA)
	if err != nil {
		return "", fmt.Errorf("export patch %s..%s: %w", baseSHA, bestSHA, err)
	}
	return out, nil
}

// CreateExportBranch creates a dedicated non-default branch pointing at bestSHA in targetRepoPath.
func (m *Manager) CreateExportBranch(ctx context.Context, branchName, bestSHA string) error {
	b := strings.TrimSpace(branchName)
	if b == "" || b == "main" || b == "master" || b == "HEAD" {
		return fmt.Errorf("refusing unsafe export branch name %q", branchName)
	}
	if strings.ContainsAny(b, " \t\n\r~^:?*[\\") || strings.Contains(b, "..") || strings.HasPrefix(b, "-") {
		return fmt.Errorf("invalid git branch name %q", branchName)
	}
	if _, err := runGit(ctx, m.targetRepoPath, "branch", b, bestSHA); err != nil {
		return fmt.Errorf("create branch %q at %s: %w", b, bestSHA, err)
	}
	return nil
}

// RemoveWorktree deletes an isolated worktree directory and prunes git worktree metadata.
func (m *Manager) RemoveWorktree(ctx context.Context, wt *Worktree) error {
	if wt == nil || wt.Path == "" {
		return nil
	}
	_, err := runGit(ctx, m.targetRepoPath, "worktree", "remove", "--force", wt.Path)
	if err != nil {
		_ = os.RemoveAll(wt.Path)
	}
	_, pruneErr := runGit(ctx, m.targetRepoPath, "worktree", "prune")
	return errors.Join(err, pruneErr)
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	raw, err := runGitRaw(ctx, dir, args...)
	return string(raw), err
}

func runGitRaw(ctx context.Context, dir string, args ...string) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	gitArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(runCtx, "git", gitArgs...)
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}

	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func parsePorcelainZ(raw []byte) (allPaths []string, untracked []string) {
	tokens := bytes.Split(raw, []byte{0})
	seen := make(map[string]struct{})
	untrackedSet := make(map[string]struct{})

	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if len(tok) < 4 {
			continue
		}
		status := string(tok[:2])
		path := filepath.ToSlash(string(tok[3:]))
		if path != "" {
			if _, ok := seen[path]; !ok {
				seen[path] = struct{}{}
				allPaths = append(allPaths, path)
			}
			if status == "??" {
				untrackedSet[path] = struct{}{}
			}
		}
		// Rename/copy entries carry an extra NUL-terminated original path token.
		if (status[0] == 'R' || status[0] == 'C') && i+1 < len(tokens) {
			orig := filepath.ToSlash(string(tokens[i+1]))
			if orig != "" {
				if _, ok := seen[orig]; !ok {
					seen[orig] = struct{}{}
					allPaths = append(allPaths, orig)
				}
			}
			i++
		}
	}

	for u := range untrackedSet {
		untracked = append(untracked, u)
	}
	return allPaths, untracked
}

func isContainedIn(rootReal, targetReal string) bool {
	rel, err := filepath.Rel(filepath.Clean(rootReal), filepath.Clean(targetReal))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func hasDotDot(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func matchesAnyGlob(relPath string, globs []string) bool {
	relPath = strings.TrimPrefix(filepath.ToSlash(relPath), "./")
	for _, g := range globs {
		g = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(g)), "./")
		if g == "" {
			continue
		}
		if matchDoubleStarGlob(g, relPath) {
			return true
		}
	}
	return false
}

func matchDoubleStarGlob(pattern, path string) bool {
	patSegs := strings.Split(strings.TrimSuffix(pattern, "/"), "/")
	pathSegs := strings.Split(strings.TrimSuffix(path, "/"), "/")
	return matchSegs(patSegs, pathSegs)
}

func matchSegs(patSegs, pathSegs []string) bool {
	if len(patSegs) == 0 {
		return len(pathSegs) == 0
	}
	if patSegs[0] == "**" {
		for i := 0; i <= len(pathSegs); i++ {
			if matchSegs(patSegs[1:], pathSegs[i:]) {
				return true
			}
		}
		return false
	}
	if len(pathSegs) == 0 {
		return false
	}
	ok, err := filepath.Match(patSegs[0], pathSegs[0])
	if err != nil || !ok {
		return false
	}
	return matchSegs(patSegs[1:], pathSegs[1:])
}
