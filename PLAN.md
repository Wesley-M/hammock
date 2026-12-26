# Hammock: one tap from phone to big screen

## Goal
- Tap a home-screen icon on Android (Netflix, HBO Max, Disney+, Crunchyroll) and the Windows PC resumes that show fullscreen on the monitor.
- The phone then shows a remote: pause, skip, volume, stop.
- Costs nothing, needs no Android app, and nothing leaves the home network.

## How it works
- One small Windows program (`hammock.exe`, written in Go) runs hidden and starts at login.
- It serves the remote page and one link per service, e.g. `http://<pc-ip>:7878/go/hbo`.
- On a tap it wakes the monitor and opens Chrome fullscreen in app mode (no tabs, no address bar).
- It drives Chrome directly through Chrome's automation interface: clicks the first "Continue Watching" item, plays, pauses, seeks.
- This replaces the browser extension idea, so there is nothing to install inside Chrome.
- Chrome uses a dedicated Hammock profile, so you sign in to each service once in that window.
- Per-service click rules live in one small config file, so a site redesign is a one-line fix.

## Resuming at the right spot
- The only source of your position is what the phone app saved to the service; the PC can't read the phone's player.
- Apps save on pause and when you leave them, so going to the home screen to tap the icon triggers a save.
- The agent waits about 3 seconds before opening the show, so that save has landed.
- The remote shows "Resumed at 23:41" with ±10s and ±30s buttons and a scrub bar for a one-tap correction.

## Extras once the core works
- "Back to phone" button: pauses the PC, waits for the save, closes the window and opens the app on the phone.
- Skip intro and next episode buttons; "Are you still watching?" prompts are dismissed automatically.
- Sleep timer: pauses and turns the monitor off after a chosen time.
- Stop turns the monitor off again, so the room goes dark without touching the PC.
- Service rules are fetched from the repo, so a fix I push reaches the PC without reinstalling.
- Experiment: play/pause from the phone's lock screen and notification shade.

## YouTube (works differently, history stays off)
- No "Continue Watching" without history, so the PC opens YouTube's TV interface (`youtube.com/tv`) instead.
- You pair the phone's YouTube app with it once using a TV code; after that it appears under the app's cast button.
- Flow: tap the "YouTube → PC" icon, then cast from the YouTube app; exact position, and the app itself is the remote.
- Unverified: YouTube only serves the TV interface to TV-like browsers, so the agent must present Chrome as one; test this first.
- Stretch: make the PC discoverable like a real cast device, so the cast button alone starts it with no icon tap.
- Fallback if the TV interface is blocked: share the video link to the PC; it starts from the beginning or a time you pick.

## Install on the PC (one command)
- One PowerShell line downloads the latest release and runs `hammock.exe install`.
- Install adds the login autostart and the firewall rule, then prints a QR code.
- Scanning the QR opens a setup page on the phone with the four "Add to Home screen" links.
- `hammock.exe doctor` checks the settings that break it: sleep, lock on wake, changing IP.
- The README covers the manual ones: disable lock on wake, never sleep, reserve the IP in the router.

## Developer experience
- The same code runs on this Mac, so `make dev` gives a working loop here with local Chrome.
- Only monitor wake and autostart are Windows-only, kept in one small file.
- Unit tests cover the server and the per-service rules; `make test` runs them.
- GitHub Actions builds `hammock.exe` and publishes a release on every version tag.
- Updating the PC is re-running the same install line.

## Repo
- Local folder `/Users/wesleymas/Personal/hammock`, pushed to the public repo `Wesley-M/hammock`.
- Contents: Go agent, remote page, service rules, install script, CI workflow, README, and this plan as `PLAN.md`.

## Build order
1. Agent skeleton, remote page and Chrome launch, tested on this Mac.
2. Netflix flow end to end, then HBO Max, Disney+ and Crunchyroll rules.
3. Windows parts: wake, autostart, firewall, install and doctor commands.
4. CI release, README, push.
5. You run the install line on the PC; we fix whatever Windows shows.

## Known risks
- I can't test on Windows from here, so step 5 will likely need a round of fixes.
- I can't sign in to your streaming accounts, so the "Continue Watching" rules need checking with you.
- Sites may block automated Chrome; fallback is sending real keypresses instead.
- Resume position can lag a few seconds; pausing on the phone first avoids it.

## Status after the first build (2026-12-26)
- Built: agent, remote, setup page, icons, installer, doctor, CI and release workflow, all four services plus YouTube.
- Profile picking was added: one profile name, matched loosely, picked on any "Who's watching?" screen.
- Verified in a real Chrome against a fake streaming site; YouTube's TV interface loads in the agent's Chrome.
- Still to verify on the real PC: the Windows parts, and each service's rules with a signed-in account.
- Not built: making the PC discoverable as a cast device, lock-screen controls, sharing a YouTube link.
- Added after first use: sign-ins are copied from the PC's everyday Chrome instead of typed, and the remote was redesigned for how it is used: lying down, in the dark, without looking. One big touch pad, large plain labels, low light.
