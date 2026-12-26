package main

import (
	"errors"
	"log"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Chrome shows a "Hammock started debugging this browser" bar on every
// window unless it was started with silentFlag. A switch only counts when
// Chrome starts, so Hammock (1) passes it whenever it starts Chrome,
// (2) on the PC by the TV, starts Chrome quietly in the background when it
// isn't running, so the Chrome you open later already has it, and (3) offers
// to restart a Chrome that was opened without it.
const silentFlag = "--silent-debugger-extension-api"

var chromeFlags = []string{"--autoplay-policy=no-user-gesture-required", silentFlag}

func chromeExe(cfg *Config) string {
	if cfg.ChromePath != "" {
		return cfg.ChromePath
	}
	return findChrome()
}

// mainChrome returns the command line of the running browser itself (not
// its helper processes), or "" when Chrome isn't running.
func mainChrome(exe string) string {
	for _, l := range chromeCommandLines(exe) {
		if l = strings.TrimSpace(l); l != "" && !strings.Contains(l, "--type=") {
			return l
		}
	}
	return ""
}

var bar struct {
	mu    sync.Mutex
	at    time.Time
	state string
}

// barState is "hidden", "showing", or "" when Chrome isn't running.
func barState(cfg *Config) string {
	bar.mu.Lock()
	defer bar.mu.Unlock()
	if time.Since(bar.at) < 6*time.Second {
		return bar.state
	}
	bar.at, bar.state = time.Now(), ""
	if exe := chromeExe(cfg); exe != "" {
		if line := mainChrome(exe); line != "" {
			bar.state = "showing"
			if strings.Contains(line, silentFlag) {
				bar.state = "hidden"
			}
		}
	}
	return bar.state
}

func launchChrome(exe string, extra ...string) error {
	cmd := exec.Command(exe, append(append([]string{}, chromeFlags...), extra...)...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	bar.mu.Lock()
	bar.at = time.Time{}
	bar.mu.Unlock()
	return nil
}

// restartChrome closes Chrome the polite way (so it remembers its tabs) and
// opens it again with the switches Hammock wants.
func restartChrome(cfg *Config) error {
	exe := chromeExe(cfg)
	if exe == "" {
		return errors.New("Chrome isn't installed on this PC")
	}
	quitChrome(exe, false)
	deadline := time.Now().Add(8 * time.Second)
	for chromeRunning(exe) {
		if time.Now().After(deadline) {
			quitChrome(exe, true)
			time.Sleep(time.Second)
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	return launchChrome(exe, "--restore-last-session")
}

// keepChromeReady starts Chrome in the background, without a window, when
// it isn't running. Only on Windows, where the PC is the one by the TV.
func keepChromeReady(cfg *Config) {
	if runtime.GOOS != "windows" || cfg.Headless || cfg.OwnWindow || cfg.NoKeepChrome {
		return
	}
	tries := 0
	for {
		if exe := chromeExe(cfg); exe != "" && !chromeRunning(exe) && tries < 5 {
			tries++
			log.Printf("chrome isn't running: starting it in the background (no window)")
			if err := launchChrome(exe, "--no-startup-window"); err != nil {
				log.Printf("couldn't start chrome: %v", err)
			}
		}
		time.Sleep(30 * time.Second)
	}
}
