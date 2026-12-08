package parser

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const maxSourceFileBytes = 2 << 20 // 2 MiB guard against oversized generated bundles

// SafeReadFile reads relOrAbs inside repoRoot after enforcing symlink containment
// so read-only discovery never follows symlinks outside the repository root.
func SafeReadFile(repoRoot, targetPath string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = maxSourceFileBytes
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("abs repo root %q: %w", repoRoot, err)
	}
	rootReal, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve repo root %q: %w", repoRoot, err)
	}
	rootReal = filepath.Clean(rootReal)

	candidate := targetPath
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(rootReal, candidate)
	}
	targetReal, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return nil, fmt.Errorf("resolve file %q: %w", targetPath, err)
	}
	if err := ensureContained(rootReal, targetReal); err != nil {
		return nil, err
	}

	info, err := os.Stat(targetReal)
	if err != nil {
		return nil, fmt.Errorf("stat file %q: %w", targetPath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("path %q is a directory, expected file", targetPath)
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("file %q exceeds max allowed size (%d > %d bytes)", targetPath, info.Size(), maxBytes)
	}

	return os.ReadFile(targetReal)
}

// WalkRepoFiles traverses repoRoot read-only, skipping symlink escapes and applying
// include/exclude glob patterns and extension filtering.
func WalkRepoFiles(repoRoot string, includeGlobs, excludeGlobs, extensions []string) ([]string, error) {
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("abs repo root %q: %w", repoRoot, err)
	}
	rootReal, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve repo root %q: %w", repoRoot, err)
	}
	rootReal = filepath.Clean(rootReal)

	extSet := make(map[string]struct{}, len(extensions))
	for _, ext := range extensions {
		extSet[strings.ToLower(ext)] = struct{}{}
	}

	var matched []string
	err = filepath.WalkDir(rootReal, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		// Reject symlinks escaping repoRoot.
		if d.Type()&os.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil || ensureContained(rootReal, resolved) != nil {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
		}

		rel, err := filepath.Rel(rootReal, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == "." {
			return nil
		}

		if d.IsDir() {
			base := d.Name()
			if base == ".git" || base == ".migrationcore" || base == "node_modules" || base == "vendor" || base == ".terraform" {
				return fs.SkipDir
			}
			if matchesAnyGlob(relSlash+"/", excludeGlobs) || matchesAnyGlob(relSlash, excludeGlobs) {
				return fs.SkipDir
			}
			return nil
		}

		if len(excludeGlobs) > 0 && matchesAnyGlob(relSlash, excludeGlobs) {
			return nil
		}
		if len(includeGlobs) > 0 && !matchesAnyGlob(relSlash, includeGlobs) {
			return nil
		}
		if len(extSet) > 0 {
			if _, ok := extSet[strings.ToLower(filepath.Ext(d.Name()))]; !ok {
				return nil
			}
		}

		info, err := d.Info()
		if err != nil || info.Size() > maxSourceFileBytes {
			return nil
		}
		matched = append(matched, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return matched, nil
}

func ensureContained(rootReal, targetReal string) error {
	rel, err := filepath.Rel(rootReal, filepath.Clean(targetReal))
	if err != nil {
		return fmt.Errorf("path relation check failed: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("security violation: path %q escapes repository root %q", targetReal, rootReal)
	}
	return nil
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

// matchDoubleStarGlob supports ** wildcards across directory boundaries alongside * and ?.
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
		// ** matches zero or more path segments.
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
