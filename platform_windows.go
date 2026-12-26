//go:build windows

package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// NOTE: this file can't be exercised from the Mac this project is developed
// on. It is kept small and uses only long-standing Win32 calls.

var (
	user32            = syscall.NewLazyDLL("user32.dll")
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	procMouseEvent    = user32.NewProc("mouse_event")
	procKeybdEvent    = user32.NewProc("keybd_event")
	procPostMessage   = user32.NewProc("PostMessageW")
	procSetExecState  = kernel32.NewProc("SetThreadExecutionState")
	procAttachConsole = kernel32.NewProc("AttachConsole")
)

// platInit: the exe is built as a GUI program so no console window appears at
// login. When started from a terminal, borrow that terminal for output.
func platInit() {
	h, _ := syscall.GetStdHandle(syscall.STD_OUTPUT_HANDLE)
	if h != 0 && h != syscall.InvalidHandle {
		return // output is redirected or piped; it already works
	}
	if r, _, _ := procAttachConsole.Call(^uintptr(0)); r != 0 {
		if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
			os.Stdout, os.Stderr = f, f
			log.SetOutput(f)
		}
	}
}

// platWake turns the monitor back on by resetting the idle timers and
// nudging the mouse one pixel and back.
func platWake() {
	const esSystemRequired, esDisplayRequired = 0x1, 0x2
	procSetExecState.Call(esSystemRequired | esDisplayRequired)
	const mouseMove = 0x0001
	procMouseEvent.Call(mouseMove, 1, 1, 0, 0)
	procMouseEvent.Call(mouseMove, uintptr(0xFFFFFFFF), uintptr(0xFFFFFFFF), 0, 0)
}

func platDisplayOff() {
	const hwndBroadcast, wmSysCommand, scMonitorPower = 0xFFFF, 0x0112, 0xF170
	procPostMessage.Call(hwndBroadcast, wmSysCommand, scMonitorPower, 2)
}

// platVolumeKeys presses the system volume keys: +1 up, -1 down, 0 mute.
// It is the fallback when the volume can't be read.
func platVolumeKeys(dir int) bool {
	vk := map[int]uintptr{0: 0xAD, -1: 0xAE, 1: 0xAF}[dir]
	n := 2 // each press is 2%
	if dir == 0 {
		n = 1
	}
	for i := 0; i < n; i++ {
		procKeybdEvent.Call(vk, 0, 0, 0)
		procKeybdEvent.Call(vk, 0, 2, 0) // key up
	}
	return true
}

func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}

func quiet(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// chromeCommandLines lists the command line of every running process of exe.
func chromeCommandLines(exe string) []string {
	name := filepath.Base(exe)
	out, err := quiet("powershell", "-NoProfile", "-NonInteractive", "-Command",
		`Get-CimInstance Win32_Process -Filter "name='`+name+`'" | ForEach-Object { $_.CommandLine }`)
	if err != nil {
		return nil
	}
	return strings.Split(out, "\n")
}

func chromeRunning(exe string) bool {
	name := filepath.Base(exe)
	out, _ := quiet("tasklist", "/FI", "IMAGENAME eq "+name, "/NH")
	return strings.Contains(strings.ToLower(out), strings.ToLower(name))
}

// quitChrome asks Chrome to close (it then remembers its tabs); force ends it.
func quitChrome(exe string, force bool) {
	args := []string{"/IM", filepath.Base(exe)}
	if force {
		args = append(args, "/F")
	}
	quiet("taskkill", args...)
}

func chromeCandidates() []string {
	var out []string
	for _, app := range []string{`Google\Chrome\Application\chrome.exe`, `Microsoft\Edge\Application\msedge.exe`} {
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if base := os.Getenv(env); base != "" {
				out = append(out, filepath.Join(base, app))
			}
		}
	}
	return out
}

func openURL(url string) {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	hideWindow(cmd)
	_ = cmd.Start()
}

// revealFolder shows a folder as an item in its parent, so it can be dragged.
func revealFolder(path string) {
	_ = exec.Command("explorer", "/select,"+path).Start()
}

const runKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`

// platInstall registers the agent to start at login, opens the firewall and
// starts it now. It returns one line per step for the installer to print.
func platInstall(exe string, port int) []string {
	var lines []string
	if _, err := quiet("reg", "add", runKey, "/v", "Hammock", "/t", "REG_SZ", "/d", `"`+exe+`" run`, "/f"); err != nil {
		lines = append(lines, "FAILED  start at login: "+err.Error())
	} else {
		lines = append(lines, "ok      starts automatically at login")
	}

	quiet("netsh", "advfirewall", "firewall", "delete", "rule", "name=Hammock")
	if _, err := quiet("netsh", "advfirewall", "firewall", "add", "rule", "name=Hammock", "dir=in", "action=allow",
		"program="+exe, "protocol=TCP", "localport="+strconv.Itoa(port)); err != nil {
		lines = append(lines, "note    firewall rule not added (needs an admin terminal). Windows will ask once instead: click Allow.")
	} else {
		lines = append(lines, "ok      firewall allows the phone to connect")
	}

	// Replace any running copy with this one.
	quiet("taskkill", "/F", "/IM", filepath.Base(exe), "/FI", fmt.Sprintf("PID ne %d", os.Getpid()))
	cmd := exec.Command(exe, "run")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x00000008 | 0x00000200} // detached, own group
	if err := cmd.Start(); err != nil {
		lines = append(lines, "FAILED  start the agent: "+err.Error())
	} else {
		lines = append(lines, "ok      agent started")
	}
	return lines
}

func platUninstall() []string {
	quiet("reg", "delete", runKey, "/v", "Hammock", "/f")
	quiet("netsh", "advfirewall", "firewall", "delete", "rule", "name=Hammock")
	exe, _ := os.Executable()
	quiet("taskkill", "/F", "/IM", filepath.Base(exe), "/FI", fmt.Sprintf("PID ne %d", os.Getpid()))
	return []string{"Removed the login entry and firewall rule and stopped the agent.",
		"Delete " + dataDir() + " to remove the program and its Chrome profile."}
}

var hexRe = regexp.MustCompile(`0x[0-9a-fA-F]{8}`)

// acIndex reads the plugged-in value of a power setting. powercfg's labels
// are translated, so rely on position: the last two numbers are AC then DC.
func acIndex(sub, setting string) (int64, bool) {
	out, err := quiet("powercfg", "/query", "SCHEME_CURRENT", sub, setting)
	if err != nil {
		return 0, false
	}
	m := hexRe.FindAllString(out, -1)
	if len(m) < 2 {
		return 0, false
	}
	v, err := strconv.ParseInt(m[len(m)-2][2:], 16, 64)
	return v, err == nil
}

func platChecks(fix bool) []Check {
	var out []Check

	if fix {
		quiet("powercfg", "/change", "standby-timeout-ac", "0")
		quiet("powercfg", "/change", "hibernate-timeout-ac", "0")
		quiet("powercfg", "/setacvalueindex", "SCHEME_CURRENT", "SUB_NONE", "CONSOLELOCK", "0")
		quiet("powercfg", "/setactive", "SCHEME_CURRENT")
		quiet("reg", "add", `HKCU\Control Panel\Desktop`, "/v", "ScreenSaverIsSecure", "/t", "REG_SZ", "/d", "0", "/f")
	}

	c := Check{Name: "PC never sleeps when plugged in", Fix: "hammock doctor --fix, or Settings > System > Power > Sleep: Never"}
	if v, ok := acIndex("SUB_SLEEP", "STANDBYIDLE"); !ok {
		c.OK, c.Detail = true, "couldn't check automatically; make sure Sleep is set to Never"
	} else if v == 0 {
		c.OK, c.Detail = true, "sleep is off (the screen may still turn off, that's fine)"
	} else {
		c.Detail = fmt.Sprintf("sleeps after %d minutes; a sleeping PC can't hear the phone", v/60)
	}
	out = append(out, c)

	c = Check{Name: "No password when the screen wakes", Fix: "hammock doctor --fix, or Settings > Accounts > Sign-in options > require sign-in: Never"}
	if v, ok := acIndex("SUB_NONE", "CONSOLELOCK"); !ok {
		c.OK, c.Detail = true, "couldn't check automatically; set “If you've been away, require sign-in” to Never"
	} else if v == 0 {
		c.OK, c.Detail = true, "no sign-in on wake"
	} else {
		c.Detail = "Windows asks for a password on wake, so the show would play behind the lock screen"
	}
	out = append(out, c)

	c = Check{Name: "Screen saver doesn't lock", Fix: "hammock doctor --fix, or untick “On resume, display logon screen” in Screen Saver Settings"}
	sec, _ := quiet("reg", "query", `HKCU\Control Panel\Desktop`, "/v", "ScreenSaverIsSecure")
	if strings.Contains(sec, "REG_SZ") && strings.HasSuffix(strings.TrimSpace(sec), "1") {
		c.Detail = "the screen saver locks the PC"
	} else {
		c.OK, c.Detail = true, "screen saver won't lock"
	}
	out = append(out, c)
	return out
}
