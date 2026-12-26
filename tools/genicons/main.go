// genicons draws the home-screen icons into web/icons by rendering an SVG
// per service in headless Chrome: a screen glowing in the service's colour in
// a dark room. Run `make icons` after changing a colour or glyph in
// services.json.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const page = `<!doctype html><meta charset="utf-8"><style>
@font-face { font-family: M; src: url("file://%[1]s") format("woff2"); font-weight: 400 800; }
html, body { margin: 0; background: transparent; }
svg { display: block; --c: %[2]s; }
.bg0 { stop-color: color-mix(in oklab, var(--c) 30%%, #12141b); }
.bg1 { stop-color: color-mix(in oklab, var(--c) 7%%, #07080b); }
.s0 { stop-color: color-mix(in oklab, var(--c) 78%%, white); }
.s1 { stop-color: color-mix(in oklab, var(--c) 88%%, black); }
.glow { fill: color-mix(in oklab, var(--c) 80%%, white); }
text { font: 800 %[4]dpx M; letter-spacing: %[5]s; fill: #fff; }
.ink .s0 { stop-color: #23252d; } .ink .s1 { stop-color: #08090c; }
.ink text { fill: color-mix(in oklab, var(--c) 82%%, #ff5a4d); }
.ink .rim { stroke: var(--c); stroke-opacity: .9; stroke-width: 3; }
</style>
<svg class="%[7]s" xmlns="http://www.w3.org/2000/svg" width="512" height="512" viewBox="0 0 512 512">
  <defs>
    <linearGradient id="bg" x1="0" y1="0" x2="0.6" y2="1"><stop offset="0" class="bg0"/><stop offset="1" class="bg1"/></linearGradient>
    <linearGradient id="scr" x1="0" y1="0" x2="0.9" y2="1"><stop offset="0" class="s0"/><stop offset="1" class="s1"/></linearGradient>
    <linearGradient id="sheen" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#fff" stop-opacity=".28"/><stop offset=".55" stop-color="#fff" stop-opacity="0"/></linearGradient>
    <filter id="blur" x="-50%%" y="-150%%" width="200%%" height="400%%"><feGaussianBlur stdDeviation="34"/></filter>
    <filter id="soft" x="-20%%" y="-20%%" width="140%%" height="160%%"><feDropShadow dx="0" dy="14" stdDeviation="16" flood-color="#000" flood-opacity=".5"/></filter>
    <clipPath id="tile"><rect width="512" height="512" rx="118"/></clipPath>
  </defs>
  <g clip-path="url(#tile)">
    <rect width="512" height="512" fill="url(#bg)"/>
    <!-- light the screen throws on the wall behind it -->
    <ellipse class="glow" cx="256" cy="250" rx="210" ry="120" opacity=".34" filter="url(#blur)"/>
    <ellipse class="glow" cx="256" cy="424" rx="150" ry="20" opacity=".5" filter="url(#blur)"/>
    <g filter="url(#soft)">
      <rect x="70" y="112" width="372" height="232" rx="34" fill="url(#scr)"/>
      <rect x="70" y="112" width="372" height="232" rx="34" fill="url(#sheen)"/>
    </g>
    <rect x="70.500" y="112.500" width="371" height="231" rx="33.500" class="rim" fill="none" stroke="#fff" stroke-opacity=".22"/>
    <text x="256" y="%[6]d" text-anchor="middle">%[3]s</text>
    <rect x="196" y="368" width="120" height="14" rx="7" fill="#fff" opacity=".9"/>
  </g>
</svg>`

// hammockMark is the app's own icon: a hammock slung under a small screen.
const hammockGlyph = `<path d="M-104 -30 Q0 118 104 -30 Q0 52 -104 -30Z" fill="#fff"/>
<circle cx="-112" cy="-40" r="11" fill="#fff"/><circle cx="112" cy="-40" r="11" fill="#fff"/>
<path d="M-24 -62 L34 -28 L-24 6Z" fill="#fff" stroke="#fff" stroke-width="12" stroke-linejoin="round"/>`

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

func main() {
	b, err := os.ReadFile("services.json")
	if err != nil {
		log.Fatal(err)
	}
	var rules struct {
		Services []struct {
			ID, Color, Glyph string
			IconInk          bool
		}
	}
	if err := json.Unmarshal(b, &rules); err != nil {
		log.Fatal(err)
	}
	font, _ := filepath.Abs("web/fonts/manrope.woff2")
	tmp, _ := os.MkdirTemp("", "hammock-icons")
	defer os.RemoveAll(tmp)
	exe := chrome()

	type icon struct {
		id, color, glyph string
		ink              bool
	}
	icons := []icon{{"hammock", "#3ba99c", "", false}}
	for _, s := range rules.Services {
		icons = append(icons, icon{s.ID, s.Color, s.Glyph, s.IconInk})
	}
	for _, ic := range icons {
		size, spacing, base := 168, "-0.02em", 287
		switch n := len([]rune(ic.glyph)); {
		case n == 2:
			size, base = 146, 279
		case n >= 3:
			size, spacing, base = 112, "-0.01em", 267
		}
		class := ""
		if ic.ink {
			class = "ink"
		}
		html := fmt.Sprintf(page, font, ic.color, ic.glyph, size, spacing, base, class)
		if ic.glyph == "" {
			html = strings.Replace(html, `<text x="256"`, `<g transform="translate(256 222)">`+hammockGlyph+`</g><text x="256"`, 1)
		}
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
