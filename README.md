# Hammock

Tap an icon on your phone and the PC resumes what you were watching, fullscreen on the big monitor. The phone then becomes the remote.

Works with Netflix, HBO Max, Disney+, Crunchyroll and YouTube. It costs nothing, needs no Android app, and nothing leaves your home network.

## How it works

- **One small program on the Windows PC** (`hammock.exe`) starts at login and waits, with no window.
- **Each service is a home-screen icon on the phone.** The icon is a page served by the PC. Opening it tells the PC to start that service.
- **The PC wakes the monitor and opens Chrome fullscreen**, in its own window with its own profile. It finds the first item in "Continue Watching" and plays it. The services save your position themselves, so it resumes where the phone stopped.
- **The page on the phone turns into a remote** built to be used without looking: one large pad where a tap on the left or right skips 10 seconds and a tap in the middle plays or pauses. Slide sideways on it to scrub, up or down for volume. Below it are a progress bar, volume keys, Skip intro and Next episode. Sleep timer, arrow keys, "Back to phone" and Stop are under More.
- **YouTube is different.** The PC opens YouTube's TV interface and you cast to it from the YouTube app, so it continues at the exact second and needs no watch history.

## Install on the PC

Open PowerShell on the Windows PC and run:

```powershell
irm https://raw.githubusercontent.com/Wesley-M/hammock/main/install.ps1 | iex
```

This downloads `hammock.exe` to `%LocalAppData%\Hammock`, makes it start at login, opens the firewall for it and starts it. A page with a QR code opens; scan it with your phone. Run the same line again to update.

### PC settings that matter

`hammock doctor` checks these and `hammock doctor --fix` sets them (the same checks show on the setup page):

- **The PC must not sleep.** The screen may turn off; Hammock turns it back on. A sleeping PC can't hear the phone.
- **No password when the screen wakes.** Otherwise the show plays behind the lock screen.
- **A fixed IP address.** The icons point at the PC's local address. Reserve it for the PC in your router's DHCP settings.

If Windows asks whether to allow Hammock on the network, allow it (the installer adds the rule itself when PowerShell runs as administrator).

## Set up the phone

Open the setup page (`http://<pc-ip>:7878/setup`, or scan the QR code) and follow its three steps:

1. **Sign in, once.** Hammock's Chrome window starts signed out. "Copy my sign-ins from Chrome" copies the sessions the PC's everyday Chrome already has, for the supported services only, so there are no passwords or verification codes to type. Close Chrome on the PC first if it reports that Chrome is busy. For a service Chrome isn't signed in to, "Open on PC" opens it so you can sign in with the PC's keyboard.
2. **Add the icons.** Open each "→ PC" page and choose Chrome's ⋮ → Add to Home screen.
3. **Pair YouTube.** Sign the TV screen in with the code it shows, then cast from the YouTube app.

Most services ask "Who's watching?" first. Type your profile's name once on the setup page and Hammock picks it everywhere; part of the name is enough, and one service can use a different name. A profile locked with a PIN still needs the PC's keyboard.

## Daily use

1. Leave the app on your phone (that is what makes it save your position) and tap the service's icon.
2. The monitor wakes, the show resumes, and the page you landed on is the remote.
3. "Back to phone" saves your spot, closes the PC window, turns the screen off and opens the app on the phone. "Stop" does the same without opening the app.

If the resume point is a few seconds off, tap the left or right of the pad. The remote shows the time it resumed at.

## When a service stops working

Sites change their pages. The rules for each service are data in [`services.json`](services.json): which heading marks the rail, which buttons mean resume, skip and next. The agent downloads this file from the repository every six hours, so a fix pushed here reaches the PC without reinstalling.

To try a change on the PC first, put a copy at `%LocalAppData%\Hammock\services.local.json`; it overrides everything. Bump `version` when you change the file in the repository.

The log is `%LocalAppData%\Hammock\hammock.log`.

## Develop

Requires Go and Chrome. Everything except monitor wake, volume keys and autostart runs on macOS and Linux too.

```sh
make dev        # run here with a windowed Chrome; open http://localhost:7878/setup
make test       # unit tests plus real-Chrome tests against a fake streaming site
make windows    # build dist/hammock.exe
make icons      # redraw the icons after changing services.json
make release V=0.2.0   # tag and push; GitHub Actions publishes hammock.exe
```

To work on the remote's design without a PC or a show playing, open `/r/netflix?demo=playing` (also `busy`, `idle`, `error`, `ready`).

| File | What it holds |
|---|---|
| `player.go` | Chrome session, launch flow, remote commands |
| `web/inject.js` | Helpers that run inside the streaming page |
| `services.json`, `rules.go` | Per-service rules and their loading |
| `server.go`, `web/` | HTTP API, remote and setup pages |
| `import.go` | Copying sign-ins from the everyday Chrome profile |
| `web/hammock.css`, `web/remote.html` | The design system and the remote with its touch pad |
| `platform_windows.go` | Monitor wake/off, volume, autostart, firewall, doctor |
| `chrome_test.go` | Fake streaming site and end-to-end tests |

## What has and hasn't been tested

- **Tested in a real Chrome**: copying a sign-in from one Chrome profile into Hammock's, picking a profile, finding a lazily loaded "Continue Watching" rail, resuming, pause, seek, skip intro, a details-page Resume button, a player inside a cross-site iframe, error reporting, and the remote's taps and slides. YouTube's TV interface loads in the agent's Chrome.
- **Not yet tested on Windows**: the installer, autostart, firewall rule, monitor wake/off, volume keys and doctor. They were written on a Mac and only compiled for Windows.
- **Not yet tested with real accounts**: the rules for Netflix, HBO Max, Disney+ and Crunchyroll. They use the sites' visible text ("Continue Watching" / "Continuar assistindo"), so expect to adjust `services.json` on first use.

## Notes

- Anyone on your Wi-Fi can open the remote. It can only open the listed services and control playback.
- Netflix limits resolution in Chrome. Set `"chromePath"` in `%LocalAppData%\Hammock\config.json` to Edge's `msedge.exe` for higher resolution.
- Copying sign-ins replaces Hammock's Chrome profile, so do it before pairing YouTube. A service may treat the copy as a second device and sign one of the two out; if that happens, sign in to it in Hammock's window instead.
- The typeface is Lexend (SIL Open Font License, see `web/fonts/README.txt`).
