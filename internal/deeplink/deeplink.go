package deeplink

import (
	"desktide/internal/desktop"
	"desktide/internal/ipc"
)

func ForwardAction(action string) error {
	if action == "open" {
		return desktop.Open()
	}
	return ipc.SendAction(action)
}
