// genicons draws the home-screen icons into web/icons by rendering an SVG
// per service in headless Chrome. Every icon is the same idea: a field of
// the service's colour, its initial in the display serif, and Hammock's
// hanging line with its bead beneath. Run `make icons` after changing
// services.json.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
)

const page = `<!doctype html><meta charset="utf-8"><style>
@font-face { font-family: S; src: url("file://%[1]s") format("woff2"); font-style: italic; }
html, body { margin: 0; background: transparent; }
svg { display: block; }
.t0 { stop-color: color-mix(in oklab, %[2]s 93%%, white); }
.t1 { stop-color: color-mix(in oklab, %[2]s 90%%, black); }
text { font: italic 400 %[6]dpx S; fill: %[3]s; }
</style>
<svg xmlns="http://www.w3.org/2000/svg" width="512" height="512" viewBox="0 0 512 512">
  <defs>
    <linearGradient id="field" x1="0" y1="0" x2="0" y2="1"><stop offset="0" class="t0"/><stop offset="1" class="t1"/></linearGradient>
    <clipPath id="tile"><rect width="512" height="512" rx="116"/></clipPath>
  </defs>
  <g clip-path="url(#tile)">
    <rect width="512" height="512" fill="url(#field)"/>
    <text x="%[7]d" y="%[8]d" text-anchor="middle">%[5]s</text>
    <path d="M-14,%[9]d Q256,%[10]d 526,%[9]d" fill="none" stroke="%[4]s" stroke-width="9" stroke-linecap="round"/>
    <circle cx="256" cy="%[11]d" r="%[12]d" fill="%[13]s" stroke="%[2]s" stroke-width="10" paint-order="stroke"/>
  </g>
</svg>`

func chrome() string {
	for _, p := range []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	for _, n := range []string{"google-chrome", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	log.Fatal("Chrome not found")
	return ""
}

type icon struct{ id, glyph, bg, ink, line, bead string }

func main() {
	b, err := os.ReadFile("services.json")
	if err != nil {
		log.Fatal(err)
	}
	var rules struct {
		Services []struct {
			ID, Glyph string
			Icon      struct{ Bg, Ink, Line string }
		}
	}
	if err := json.Unmarshal(b, &rules); err != nil {
		log.Fatal(err)
	}
	font, _ := filepath.Abs("web/fonts/instrument-serif-italic.woff2")
	tmp, _ := os.MkdirTemp("", "hammock-icons")
	defer os.RemoveAll(tmp)
	exe := chrome()

	// Hammock's own mark is the line alone, with the bead in ember.
	icons := []icon{{"hammock", "", "#100f0d", "#ece6da", "#ece6da", "#e39a52"}}
	for _, s := range rules.Services {
		icons = append(icons, icon{s.ID, s.Glyph, s.Icon.Bg, s.Icon.Ink, s.Icon.Line, s.Icon.Line})
	}
	for _, ic := range icons {
		// line: ends at y, control point at ctl, so its lowest point is midway
		ends, ctl, bead := 344, 484, 23
		if ic.glyph == "" {
			ends, ctl, bead = 176, 420, 34
		}
		low := ends + (ctl-ends)/2
		html := fmt.Sprintf(page, font, ic.bg, ic.ink, ic.line, ic.glyph, 330, 250, 322, ends, ctl, low, bead, ic.bead)
		src := filepath.Join(tmp, ic.id+".html")
		_ = os.WriteFile(src, []byte(html), 0o644)
		out, _ := filepath.Abs(filepath.Join("web", "icons", ic.id+".png"))
		cmd := exec.Command(exe, "--headless", "--disable-gpu", "--hide-scrollbars", "--force-device-scale-factor=1",
			"--window-size=512,512", "--default-background-color=00000000", "--virtual-time-budget=3000",
			"--allow-file-access-from-files", "--screenshot="+out, "file://"+src)
		if o, err := cmd.CombinedOutput(); err != nil {
			log.Fatalf("%s: %v\n%s", ic.id, err, o)
		}
	}
	log.Printf("wrote %d icons", len(icons))
}
