package appdir

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DirName and DBName define the canonical desk data location:
// %LOCALAPPDATA%\DeskTide\desktide.db on Windows (os.UserCacheDir).
const (
	DirName = "DeskTide"
	DBName  = "desktide.db"
)

// Resolve returns the database path. DESKTIDE_DB overrides the location so
// tests and smoke runs never touch the user's real data.
func Resolve() (string, error) {
	if override := strings.TrimSpace(os.Getenv("DESKTIDE_DB")); override != "" {
		return override, nil
	}
	local, err := os.UserCacheDir() // %LOCALAPPDATA% on Windows
	if err != nil {
		return "", fmt.Errorf("resolve data directory: %w", err)
	}
	dir := filepath.Join(local, DirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create data directory: %w", err)
	}
	return filepath.Join(dir, DBName), nil
}

// DataDir returns the canonical data directory.
func DataDir() string {
	local, err := os.UserCacheDir()
	if err != nil {
		return DirName
	}
	return filepath.Join(local, DirName)
}
