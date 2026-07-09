package pipeline

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func TestParseMigrationVersion(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		want int
		ok   bool
	}{
		"00080_growth_work_items.sql":  {80, true},
		"00081_user_notifications.sql": {81, true},
		"1_init.sql":                   {1, true},
		"db/migrations/00080_x.sql":    {80, true},
		"notes.md":                     {0, false},
		"00080_growth.txt":             {0, false},
	}
	for name, want := range cases {
		got, ok := ParseMigrationVersion(name)
		if got != want.want || ok != want.ok {
			t.Fatalf("ParseMigrationVersion(%q) = (%d,%v), want (%d,%v)", name, got, ok, want.want, want.ok)
		}
	}
}

func TestDetectAndListDuplicateMigrationVersions(t *testing.T) {
	t.Parallel()
	files := []string{
		"db/migrations/00080_growth_work_items.sql",
		"db/migrations/00080_user_notifications.sql",
		"db/migrations/00079_prior.sql",
		"db/migrations/00081_after.sql",
	}
	dups := DetectDuplicateMigrationVersions(files)
	if len(dups) != 1 || len(dups[80]) != 2 {
		t.Fatalf("dups = %#v, want single version 80 with 2 files", dups)
	}
	if got := DuplicateMigrationVersionList(files); !reflect.DeepEqual(got, []int{80}) {
		t.Fatalf("DuplicateMigrationVersionList = %v, want [80]", got)
	}
	if got := DuplicateMigrationVersionList(files[2:]); len(got) != 0 {
		t.Fatalf("expected no duplicates, got %v", got)
	}
}

func TestNextFreeMigrationVersion(t *testing.T) {
	t.Parallel()
	if got := NextFreeMigrationVersion([]int{79, 80, 81}); got != 82 {
		t.Fatalf("NextFreeMigrationVersion = %d, want 82", got)
	}
	if got := NextFreeMigrationVersion(nil); got != 1 {
		t.Fatalf("NextFreeMigrationVersion(nil) = %d, want 1", got)
	}
}

func TestPlanDuplicateMigrationRenumberPreservesPaddingAndName(t *testing.T) {
	t.Parallel()
	files := []string{
		"db/migrations/00080_growth_work_items.sql",
		"db/migrations/00080_user_notifications.sql",
		"db/migrations/00081_after.sql",
	}
	renames := PlanDuplicateMigrationRenumber(files)
	if len(renames) != 1 {
		t.Fatalf("renames = %#v, want exactly one", renames)
	}
	r := renames[0]
	// Alphabetically-first file (growth_work_items) keeps version 80; the sibling
	// is bumped to the next free version (82, since 81 is taken).
	if filepath.Base(r.OldPath) != "00080_user_notifications.sql" {
		t.Fatalf("renamed file = %s, want 00080_user_notifications.sql", r.OldPath)
	}
	if filepath.Base(r.NewPath) != "00082_user_notifications.sql" || r.Version != 82 {
		t.Fatalf("new = %s (v%d), want 00082_user_notifications.sql v82", r.NewPath, r.Version)
	}
}

func TestScanAndRepairDuplicateMigrations(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, name := range []string{"00080_growth_work_items.sql", "00080_user_notifications.sql", "00081_after.sql"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("-- sql"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	renames, err := RepairDuplicateMigrations(dir)
	if err != nil {
		t.Fatalf("RepairDuplicateMigrations: %v", err)
	}
	if len(renames) != 1 {
		t.Fatalf("renames = %#v, want one", renames)
	}
	after, err := ScanMigrationDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(DuplicateMigrationVersionList(after)) != 0 {
		t.Fatalf("duplicates remain after repair: %v", after)
	}
	names := make([]string, 0, len(after))
	for _, f := range after {
		names = append(names, filepath.Base(f))
	}
	sort.Strings(names)
	want := []string{"00080_growth_work_items.sql", "00081_after.sql", "00082_user_notifications.sql"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("files after repair = %v, want %v", names, want)
	}
}

func TestScanMigrationDirMissingReturnsNil(t *testing.T) {
	t.Parallel()
	files, err := ScanMigrationDir(filepath.Join(t.TempDir(), "does-not-exist"))
	if err != nil || files != nil {
		t.Fatalf("ScanMigrationDir(missing) = (%v,%v), want (nil,nil)", files, err)
	}
}
