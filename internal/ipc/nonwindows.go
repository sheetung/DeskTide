//go:build !windows

package ipc

import "desktide/internal/app"

func Listen(*app.App) error { return nil }

func SendAction(string) error { return nil }
