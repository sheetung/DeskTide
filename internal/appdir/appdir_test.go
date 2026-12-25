package appdir

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveUsesLocalAppDataAndOverride(t *testing.T) {
	local := t.TempDir()
	t.Setenv("LOCALAPPDATA", local)
	t.Setenv("DESKTIDE_DB", "")

	db, err := Resolve()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	want := filepath.Join(local, DirName, DBName)
	if db != want {
		t.Fatalf("db = %q, want %q", db, want)
	}
	if info, err := os.Stat(filepath.Dir(db)); err != nil || !info.IsDir() {
		t.Fatalf("data dir not created: %v", err)
	}
	if DataDir() != filepath.Join(local, DirName) {
		t.Fatalf("DataDir = %q", DataDir())
	}

	override := filepath.Join(local, "override.db")
	t.Setenv("DESKTIDE_DB", override)
	if db, err := Resolve(); err != nil || db != override {
		t.Fatalf("override = %q err=%v", db, err)
	}
}
