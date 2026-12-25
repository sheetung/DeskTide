//go:build windows

// desktopprobe checks that the Tauri control center shell can be located and
// launched. Data and window behavior require the running Go desktop service.
package main

import (
	"fmt"
	"os"

	"desktide/internal/desktop"
)

func main() {
	if err := desktop.Open(); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", err)
		os.Exit(1)
	}
	fmt.Println("OK: embedded desktop shell found and launched")
}
