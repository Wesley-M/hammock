//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// Non-Windows builds exist for development: everything about Chrome works
// the same, and the monitor/volume/autostart parts are stubs.

func platInit() {}

func platWake() {
	if runtime.GOOS == "darwin" && os.Getenv("HAMMOCK_NO_DISPLAY") == "" {
		_ = exec.Command("caffeinate", "-u", "-t", "2").Start()
	}
}

func platDisplayOff() {
	if runtime.GOOS == "darwin" && os.Getenv("HAMMOCK_NO_DISPLAY") == "" {
		_ = exec.Command("pmset", "displaysleepnow").Start()
	}
}

func platVolume(dir int) bool { return false }

func hideWindow(cmd *exec.Cmd) {}

func chromeCandidates() []string {
	out := []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	}
	for _, n := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(n); err == nil {
			out = append(out, p)
		}
	}
	return out
}

func openURL(url string) {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	_ = exec.Command(name, url).Start()
}

// revealFolder shows a folder as an item in its parent, so it can be dragged.
func revealFolder(path string) {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("open", "-R", path).Start()
		return
	}
	_ = exec.Command("xdg-open", filepath.Dir(path)).Start()
}

func platInstall(exe string, port int) []string {
	return []string{"install only does something on Windows; on this machine use: hammock run --dev"}
}

func platUninstall() []string { return []string{"nothing to uninstall on this OS"} }

func platChecks(fix bool) []Check { return nil }
