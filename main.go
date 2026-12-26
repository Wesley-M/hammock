// Hammock: tap an icon on your phone, and the PC resumes what you were
// watching on the big screen. See README.md.
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

var version = "dev"

// devMode (hammock run --dev) adds a page-inspection endpoint for whoever is
// working on service rules at this computer.
var devMode bool

func main() {
	platInit()
	cmd, args := "run", os.Args[1:]
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "run":
		runAgent(args)
	case "install":
		install()
	case "uninstall":
		for _, l := range platUninstall() {
			fmt.Println(l)
		}
	case "doctor":
		fix := len(args) > 0 && args[0] == "--fix"
		cfg := loadConfig()
		printChecks(allChecks(cfg, NewRuleStore(cfg.DataDir), fix))
	case "version", "--version", "-v":
		fmt.Println("hammock", version)
	default:
		fmt.Print(`hammock — resume what you're watching on the PC's big screen

  hammock run [--dev] [--headless] [--port N]   start the agent (--dev: windowed, logs to terminal)
  hammock install                               start at login, open the firewall, start now
  hammock uninstall                             undo install
  hammock doctor [--fix]                        check (and fix) the PC settings that break it
  hammock version
`)
	}
}

func runAgent(args []string) {
	cfg := loadConfig()
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dev := fs.Bool("dev", false, "windowed Chrome, log to the terminal")
	fs.BoolVar(&cfg.Headless, "headless", false, "run Chrome without a window (tests)")
	fs.BoolVar(&cfg.OwnWindow, "own-window", cfg.OwnWindow, "use a separate, signed-out Chrome instead of the everyday one")
	fs.IntVar(&cfg.Port, "port", cfg.Port, "port to listen on")
	_ = fs.Parse(args)
	if *dev {
		devMode = true
		cfg.Kiosk = false
	} else if !cfg.Headless {
		logToFile(cfg.DataDir)
	}

	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.Port))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Can't listen on port %d (is Hammock already running?): %v\n", cfg.Port, err)
		os.Exit(1)
	}
	rules := NewRuleStore(cfg.DataDir)
	go rules.RefreshLoop()
	player := NewPlayer(cfg, rules)
	go keepChromeReady(cfg)
	extDir, err := writeExtension(cfg)
	if err != nil {
		log.Printf("couldn't write the Chrome extension: %v", err)
	}
	srv := &Server{cfg: cfg, rules: rules, ctl: player, screenFn: player.Screen, openFn: player.OpenWeb, pageFn: player.Page, whoFn: player.ChooseProfile, evalFn: player.DevEval, tabsFn: player.Tabs, adoptFn: player.Adopt, shotFn: player.Shot, ext: player.hub, extDir: extDir}
	plain, secure := net.Listener(ln), net.Listener(nil)
	if !cfg.NoHTTPS && !cfg.Headless {
		srv.secure = &secureSite{dir: filepath.Join(cfg.DataDir, "https")}
		go srv.secure.keepFresh()
		plain, secure = splitListener(ln, srv.secure)
		go func() { _ = http.Serve(secure, srv.Handler()) }()
	}
	log.Printf("hammock %s listening — phone setup page: http://%s:%d/setup", version, lanIP(), cfg.Port)
	log.Fatal(http.Serve(plain, srv.Handler()))
}

func logToFile(dir string) {
	path := filepath.Join(dir, "hammock.log")
	if st, err := os.Stat(path); err == nil && st.Size() > 1<<20 {
		_ = os.Rename(path, path+".old")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	log.SetOutput(io.MultiWriter(f, os.Stderr))
}

func install() {
	cfg := loadConfig()
	exe, err := os.Executable()
	if err != nil {
		fmt.Println("Can't find my own path:", err)
		os.Exit(1)
	}
	fmt.Println("Installing Hammock", version)
	for _, l := range platInstall(exe, cfg.Port) {
		fmt.Println("  " + l)
	}
	local := fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
	up := false
	for i := 0; i < 20 && !up; i++ {
		time.Sleep(300 * time.Millisecond)
		if resp, err := http.Get(local + "/api/state"); err == nil {
			resp.Body.Close()
			up = true
		}
	}
	fmt.Println()
	printChecks(allChecks(cfg, NewRuleStore(cfg.DataDir), false))
	fmt.Println()
	if !up {
		fmt.Println("The agent didn't answer. Look at", filepath.Join(cfg.DataDir, "hammock.log"))
		os.Exit(1)
	}
	fmt.Printf("Next: open this on your phone (same Wi-Fi), or scan the QR code that just opened:\n\n    http://%s:%d/setup\n\n", lanIP(), cfg.Port)
	openURL(local + "/setup")
}

func printChecks(cs []Check) {
	for _, c := range cs {
		mark := "ok  "
		if !c.OK {
			mark = "FIX "
		}
		fmt.Printf("  %s  %s — %s\n", mark, c.Name, c.Detail)
		if !c.OK && c.Fix != "" {
			fmt.Printf("        how: %s\n", c.Fix)
		}
	}
}
