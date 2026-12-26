// genicons draws the home-screen icons into web/icons by rendering an SVG
// per service in headless Chrome. The icon says what the tap does: the
// service's initial on a big screen, in the service's colour, so it can't be
// mistaken for the service's own app icon next to it. Run `make icons` after
// changing services.json.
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
@font-face { font-family: A; src: url("file://%[1]s") format("woff2"); font-weight: 300 800; }
html, body { margin: 0; background: transparent; }
svg { display: block; }
text { font: 700 188px A; fill: %[3]s; }
</style>
<svg xmlns="http://www.w3.org/2000/svg" width="512" height="512" viewBox="0 0 512 512">
  <rect width="512" height="512" rx="116" fill="#14120f"/>
  <rect x="60" y="100" width="392" height="256" rx="44" fill="%[2]s"/>
  <rect x="186" y="392" width="140" height="24" rx="12" fill="%[2]s"/>
  %[4]s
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

func main() {
	b, err := os.ReadFile("services.json")
	if err != nil {
		log.Fatal(err)
	}
	var rules struct {
		Services []struct {
			ID, Glyph string
			Icon      struct{ Screen, Ink string }
		}
	}
	if err := json.Unmarshal(b, &rules); err != nil {
		log.Fatal(err)
	}
	font, _ := filepath.Abs("web/fonts/lexend.woff2")
	tmp, _ := os.MkdirTemp("", "hammock-icons")
	defer os.RemoveAll(tmp)
	exe := chrome()

	// Hammock's own icon: the same screen with a play mark.
	play := `<path d="M222 172v112a10 10 0 0 0 15 9l92-56a10 10 0 0 0 0-18l-92-56a10 10 0 0 0-15 9z" fill="#14120f"/>`
	pages := map[string]string{"hammock": fmt.Sprintf(page, font, "#f1e9dc", "#14120f", play)}
	for _, s := range rules.Services {
		letter := fmt.Sprintf(`<text x="256" y="298" text-anchor="middle">%s</text>`, s.Glyph)
		pages[s.ID] = fmt.Sprintf(page, font, s.Icon.Screen, s.Icon.Ink, letter)
	}
	for id, html := range pages {
		src := filepath.Join(tmp, id+".html")
		_ = os.WriteFile(src, []byte(html), 0o644)
		out, _ := filepath.Abs(filepath.Join("web", "icons", id+".png"))
		cmd := exec.Command(exe, "--headless", "--disable-gpu", "--hide-scrollbars", "--force-device-scale-factor=1",
			"--window-size=512,512", "--default-background-color=00000000", "--virtual-time-budget=3000",
			"--allow-file-access-from-files", "--screenshot="+out, "file://"+src)
		if o, err := cmd.CombinedOutput(); err != nil {
			log.Fatalf("%s: %v\n%s", id, err, o)
		}
	}
	log.Printf("wrote %d icons", len(pages))
}
