//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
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

var volMu sync.Mutex

func osa(script string) (string, error) {
	out, err := exec.Command("osascript", "-e", script).Output()
	return strings.TrimSpace(string(out)), err
}

// platVolumeGet reads the computer's own volume (0-100) and mute.
func platVolumeGet() (level int, muted bool, ok bool) {
	if runtime.GOOS != "darwin" || os.Getenv("HAMMOCK_NO_VOLUME") != "" {
		return 0, false, false
	}
	volMu.Lock()
	defer volMu.Unlock()
	out, err := osa(`set s to get volume settings
return ((output volume of s) as text) & "," & ((output muted of s) as text)`)
	parts := strings.Split(out, ",")
	if err != nil || len(parts) != 2 {
		return 0, false, false
	}
	level, err = strconv.Atoi(strings.TrimSpace(parts[0]))
	return level, strings.TrimSpace(parts[1]) == "true", err == nil
}

// platVolumeSet sets the computer's volume and mute.
func platVolumeSet(level int, muted bool) bool {
	if runtime.GOOS != "darwin" || os.Getenv("HAMMOCK_NO_VOLUME") != "" {
		return false
	}
	volMu.Lock()
	defer volMu.Unlock()
	_, err := osa(fmt.Sprintf("set volume output volume %d\nset volume output muted %t", level, muted))
	return err == nil
}

// platVolumeKeys is the fallback where the volume can't be read.
func platVolumeKeys(dir int) bool { return false }

func hideWindow(cmd *exec.Cmd) {}

// chromeCommandLines lists the command line of every running process of exe.
func chromeCommandLines(exe string) []string {
	out, err := exec.Command("ps", "-axo", "command=").Output()
	if err != nil {
		return nil
	}
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), exe) {
			lines = append(lines, l)
		}
	}
	return lines
}

func chromeRunning(exe string) bool { return len(chromeCommandLines(exe)) > 0 }

// quitChrome asks Chrome to close (it then remembers its tabs); force ends it.
func quitChrome(exe string, force bool) {
	if runtime.GOOS == "darwin" && !force && strings.Contains(exe, "Google Chrome.app") {
		_, _ = osa(`tell application "Google Chrome" to quit`)
		return
	}
	sig := "-TERM"
	if force {
		sig = "-KILL"
	}
	_ = exec.Command("pkill", sig, "-f", exe).Run()
}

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
