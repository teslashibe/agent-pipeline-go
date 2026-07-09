package pipeline

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// migrations.go holds pure helpers for detecting and repairing duplicate goose
// migration versions on an integration branch (#209 AC2). Two DAG nodes branched
// from the same base can each create the next `000NN_*.sql`; both child PRs pass
// their own CI, both merge, and the integration branch then carries a duplicate
// version → `panic: goose: duplicate version NN detected` breaks every
// subsequent PR's `go` CI. These helpers detect the collision and compute a
// deterministic renumber so the later sibling(s) move to the next free version.

var migrationVersionRe = regexp.MustCompile(`^(\d+)_.*\.sql$`)

// MigrationRename describes moving a duplicate migration file to a new,
// collision-free version while preserving its zero-padding width and name.
type MigrationRename struct {
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
	Version int    `json:"version"`
}

// ParseMigrationVersion extracts the leading numeric version from a goose
// migration filename (e.g. "00080_growth_work_items.sql" -> 80). It returns
// ok=false when the base name does not match the NNNNN_*.sql convention.
func ParseMigrationVersion(name string) (int, bool) {
	m := migrationVersionRe.FindStringSubmatch(filepath.Base(strings.TrimSpace(name)))
	if m == nil {
		return 0, false
	}
	v, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return v, true
}

// migrationVersionWidth returns the zero-padding width of a migration filename's
// version prefix so a renumber preserves the repo's padding convention.
func migrationVersionWidth(name string) int {
	m := migrationVersionRe.FindStringSubmatch(filepath.Base(strings.TrimSpace(name)))
	if m == nil {
		return 0
	}
	return len(m[1])
}

// DetectDuplicateMigrationVersions groups migration filenames by version and
// returns only the versions that appear more than once, each with its colliding
// files sorted for stable output.
func DetectDuplicateMigrationVersions(files []string) map[int][]string {
	byVersion := map[int][]string{}
	for _, f := range files {
		if v, ok := ParseMigrationVersion(f); ok {
			byVersion[v] = append(byVersion[v], f)
		}
	}
	dups := map[int][]string{}
	for v, fs := range byVersion {
		if len(fs) > 1 {
			sort.Strings(fs)
			dups[v] = fs
		}
	}
	return dups
}

// DuplicateMigrationVersionList returns the sorted list of colliding versions,
// suitable for a merge-gate blocking reason.
func DuplicateMigrationVersionList(files []string) []int {
	dups := DetectDuplicateMigrationVersions(files)
	out := make([]int, 0, len(dups))
	for v := range dups {
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}

// NextFreeMigrationVersion returns the smallest version strictly greater than the
// max used version that is not already taken.
func NextFreeMigrationVersion(used []int) int {
	taken := map[int]bool{}
	max := 0
	for _, v := range used {
		taken[v] = true
		if v > max {
			max = v
		}
	}
	next := max + 1
	for taken[next] {
		next++
	}
	return next
}

// PlanDuplicateMigrationRenumber computes the renames needed to make every
// duplicate version unique. For each colliding version it keeps the
// alphabetically-first file at its version and bumps the remaining siblings to
// fresh next-free versions, preserving each file's padding width and name. The
// result is deterministic (versions processed in ascending order).
func PlanDuplicateMigrationRenumber(files []string) []MigrationRename {
	used := map[int]bool{}
	usedList := []int{}
	for _, f := range files {
		if v, ok := ParseMigrationVersion(f); ok && !used[v] {
			used[v] = true
			usedList = append(usedList, v)
		}
	}
	dups := DetectDuplicateMigrationVersions(files)
	dupVersions := make([]int, 0, len(dups))
	for v := range dups {
		dupVersions = append(dupVersions, v)
	}
	sort.Ints(dupVersions)
	var renames []MigrationRename
	for _, v := range dupVersions {
		fs := dups[v]
		for _, f := range fs[1:] {
			next := NextFreeMigrationVersion(usedList)
			usedList = append(usedList, next)
			renames = append(renames, MigrationRename{
				OldPath: f,
				NewPath: renameMigrationVersion(f, next),
				Version: next,
			})
		}
	}
	return renames
}

func renameMigrationVersion(path string, version int) string {
	base := filepath.Base(path)
	m := migrationVersionRe.FindStringSubmatch(base)
	if m == nil {
		return path
	}
	width := len(m[1])
	rest := base[len(m[1]):] // "_name.sql"
	newBase := fmt.Sprintf("%0*d%s", width, version, rest)
	return filepath.Join(filepath.Dir(path), newBase)
}

// ScanMigrationDir lists the goose migration files (full paths, sorted) in dir.
// A missing directory returns (nil, nil) so callers can skip repos without
// migrations without special-casing.
func ScanMigrationDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if _, ok := ParseMigrationVersion(e.Name()); ok {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(out)
	return out, nil
}

// RepairDuplicateMigrations detects duplicate migration versions under dir and
// renames the colliding later siblings to fresh versions on disk. It returns the
// renames applied (empty when there was nothing to repair). Callers own any
// commit/push of the renamed files.
func RepairDuplicateMigrations(dir string) ([]MigrationRename, error) {
	files, err := ScanMigrationDir(dir)
	if err != nil {
		return nil, err
	}
	renames := PlanDuplicateMigrationRenumber(files)
	for _, r := range renames {
		if err := os.Rename(r.OldPath, r.NewPath); err != nil {
			return renames, fmt.Errorf("renumber migration %s -> %s: %w", r.OldPath, r.NewPath, err)
		}
	}
	return renames, nil
}
