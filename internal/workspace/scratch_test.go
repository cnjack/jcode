package workspace

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestCreateScratchUsesDailyMonotonicSequence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	now := time.Date(2026, time.August, 19, 23, 59, 0, 0, time.Local)

	first, err := CreateScratch(now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := CreateScratch(now)
	if err != nil {
		t.Fatal(err)
	}
	nextDay, err := CreateScratch(now.Add(2 * time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	if got, want := filepath.Base(first), "2026-08-19-001"; got != want {
		t.Fatalf("first workspace = %q, want %q", got, want)
	}
	if got, want := filepath.Base(second), "2026-08-19-002"; got != want {
		t.Fatalf("second workspace = %q, want %q", got, want)
	}
	if got, want := filepath.Base(nextDay), "2026-08-20-001"; got != want {
		t.Fatalf("next-day workspace = %q, want %q", got, want)
	}
}

func TestCreateScratchIsConcurrentSafe(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	now := time.Date(2026, time.August, 19, 12, 0, 0, 0, time.Local)

	const count = 16
	paths := make(chan string, count)
	errs := make(chan error, count)
	var wg sync.WaitGroup
	for range count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path, err := CreateScratch(now)
			if err != nil {
				errs <- err
				return
			}
			paths <- path
		}()
	}
	wg.Wait()
	close(paths)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	seen := make(map[string]bool, count)
	for path := range paths {
		if seen[path] {
			t.Fatalf("duplicate workspace allocated: %s", path)
		}
		seen[path] = true
	}
	if len(seen) != count {
		t.Fatalf("allocated %d workspaces, want %d", len(seen), count)
	}
}

func TestRestoreScratchOnlyRecreatesManagedDirectories(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := ScratchRoot()
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		t.Fatal(err)
	}
	name := "2026-10-20-004"
	path := filepath.Join(root, name)
	for _, bad := range []string{
		name, filepath.Join(t.TempDir(), name), filepath.Join(root, "2026-02-31-001"),
		filepath.Join(root, "2026-10-20-000"), filepath.Join(root, "2026-10-20-+4"),
		filepath.Join(root, "2026-10-20-4"), filepath.Join(root, "nested", name),
		root + string(filepath.Separator) + ".." + string(filepath.Separator) + "workspace" + string(filepath.Separator) + name,
	} {
		if ok, err := RestoreScratch(bad); err == nil || ok {
			t.Errorf("accepted invalid workspace %q", bad)
		}
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatal("invalid targets created the root")
	}
	if created, err := RestoreScratch(path); err != nil || !created {
		t.Fatalf("restore: %v, %v", created, err)
	}
	f := filepath.Join(path, "keep.txt")
	if err := os.WriteFile(f, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if created, err := RestoreScratch(path); err != nil || created {
		t.Fatalf("unexpected repeat creation: %v, %v", created, err)
	}
	if data, err := os.ReadFile(f); err != nil || string(data) != "kept" {
		t.Fatal("overwrote existing file")
	}
	conflict := filepath.Join(root, "2026-10-20-005")
	if err := os.WriteFile(conflict, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if created, err := RestoreScratch(conflict); err == nil || created {
		t.Fatal("treated a file as a directory")
	}
}

func TestRestoreScratchRejectsLinks(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	first, err := CreateScratch(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(ScratchRoot(), "2026-10-20-010")
	if err := os.Symlink(first, link); err != nil {
		t.Skip(err)
	}
	if err := ValidateScratchPath(link); err == nil {
		t.Fatal("accepted an alias to another scratch chat")
	}
	if created, err := RestoreScratch(link); err == nil || created {
		t.Fatal("followed a scratch symlink")
	}
	if err := os.Rename(ScratchRoot(), ScratchRoot()+"-prior"); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, ScratchRoot()); err != nil {
		t.Fatal(err)
	}
	if created, err := RestoreScratch(link); err == nil || created {
		t.Fatal("followed a replaced root")
	}
	if _, err := os.Stat(filepath.Join(outside, filepath.Base(link))); !os.IsNotExist(err) {
		t.Fatal("wrote outside the root")
	}
}
