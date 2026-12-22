<div align="center">

<img src="app/winbeam.ico" width="72" alt="">

# WinBeam

**Your Windows PC in a browser tab. 60 fps, with sound, mouse, keyboard and clipboard.**
**Nothing to install on the other device, nothing leaves your home network.**

[![License: MITNC-1.0](https://img.shields.io/badge/License-MITNC--1.0-red.svg)](LICENSE)
![Windows 10 | 11](https://img.shields.io/badge/Windows-10%20%7C%2011-0078d4.svg)
![Go](https://img.shields.io/badge/server-Go-00add8.svg)
![WPF](https://img.shields.io/badge/window-WPF%20%2F%20.NET%209-512bd4.svg)
![Languages](https://img.shields.io/badge/languages-English%20%7C%20Polski-257de0.svg)

[Install](#install) · [Connect](#connect) · [Security](#security) · [How it works](#how-it-works) · [Add a language](#add-a-language)

<img src="docs/window.png" width="820" alt="The WinBeam window: service state, sign-in and performance settings, and live charts for CPU, GPU, network and ping">

</div>

## Why

Windows Home cannot host Remote Desktop, VNC feels slow, and most other tools want
an account, a client app or a cloud server. WinBeam is one small Windows service.
Open `http://<your-pc>:8080` on a Mac, tablet or another PC, sign in, and you are there.

## What you get

- 🎬 **Smooth picture.** H.264 encoded by your graphics card (NVIDIA NVENC or Intel Quick Sync), with a CPU fallback.
- 🔊 **Sound.** Whatever the PC plays, in stereo.
- ⌨️ **Real control.** Mouse, keyboard and a text clipboard that works both ways.
- 🍎 **At home on a Mac.** Cmd acts as Ctrl, Option types special characters, Ctrl+click is a right click.
- 🔐 **The whole PC, not just the desktop.** UAC prompts are part of the picture and can be answered remotely.
- 🪟 **Feels like your PC.** The sign-in page shows your own lock screen picture and is laid out like Windows 11.
- 📶 **Adapts by itself.** Quality drops on a weak connection and comes back, without interrupting the picture.
- 📊 **A proper settings window.** Start, stop, passwords, quality limits, and live charts.
- 😴 **Idle when unused.** The screen is only captured while someone is watching.
- 🌍 **English and Polish**, and a new language is one JSON file.

## Install

You need Windows 10 or 11, 64-bit. Everything else is in the download.

1. Get the ZIP file from the [latest release](https://github.com/Thioby/WinBeam/releases/latest) and unpack all of it.
2. Run `WinBeam.exe`. Windows may warn that the publisher is unknown, because the program is not
   signed: choose **More info**, then **Run anyway**.
3. Press **Install** and save the password it shows.

Releases are [built by GitHub](.github/workflows/release.yml) from the code in this repository.
You can compare the download with the published SHA-256.

<details>
<summary><b>Build it yourself</b></summary>

You need:

- [Go](https://go.dev/dl/) 1.27.5 or newer
- [.NET SDK](https://dotnet.microsoft.com/download) 9 or newer

```powershell
git clone https://github.com/Thioby/WinBeam.git
cd WinBeam
powershell -ExecutionPolicy Bypass -File build.ps1
.\dist\WinBeam.exe
```

The script also downloads [FFmpeg](https://ffmpeg.org) (about 160 MB unpacked) and checks it
against a pinned SHA-256.

</details>

## Connect

1. On the other device, open the address shown in the window, such as `http://192.168.1.10:8080`.
2. The browser warns about the certificate once, because your own PC issued it. Accept it.
3. Sign in with your Windows account (the password, not the PIN) or with the WinBeam password.

The browser stays signed in for 30 days. If macOS asks whether the browser may find
devices on your local network, allow it.

<div align="center">
<img src="docs/lock.png" width="405" alt="The page opens with a clock, like the Windows lock screen">
<img src="docs/sign-in.png" width="405" alt="The sign-in page with picture, name and password box, like in Windows">
</div>

### The menu

While you watch, a small, faint **Menu** tab sits at the top centre of the picture. Click it for:

- full screen and sound on or off
- picture quality and frame rate
- **View only**, so that you cannot click anything by accident
- shortcuts the browser would otherwise catch, such as Alt+Tab or the Windows key
- the language, live connection numbers, and **Sign out**

Keyboard shortcuts go to the PC, including the one for reloading. To reload the page, use the browser's own button.

<details>
<summary><b>Keyboard notes for Mac</b></summary>

- Cmd acts as Ctrl. You can switch this off in the menu.
- Option + letter types a special character. Option + any other key acts as Alt.
- The browser keeps Cmd+W, Cmd+T and Cmd+N for itself. In full screen, Chrome passes them
  on. The menu can also send Ctrl+W, Alt+Tab, Win and others.
- Cmd+Tab and Cmd+Q usually stay on the Mac.

</details>

## Security

Anyone who can sign in controls the PC, so WinBeam is strict about who gets that far:

| Layer | What it does |
|---|---|
| **Network** | The firewall rule only admits the local subnet. The server also recognises your router and refuses connections on any other network, such as café Wi-Fi. |
| **Sign-in** | Windows checks Windows passwords; WinBeam never stores them. Only administrators and the person signed in on the PC get in. The WinBeam password is stored as a PBKDF2 hash. |
| **Guessing** | After 5 wrong attempts, sign-in is blocked for longer and longer. |
| **Transport** | The page uses HTTPS; picture, sound and input use encrypted WebRTC. |
| **Files** | Only administrators and the system can change the program or read its data. |

Good to know:

- **Never forward port 8080 to the internet.** For access from outside, use a VPN into your home network.
- Changing your Windows password does not sign out browsers. Setting a new WinBeam password does.
- Anyone in your home network can see your lock screen picture on the sign-in page. Your name and account
  picture only appear in browsers that have signed in before.
- WinBeam has not had an independent security audit.

## How it works

```mermaid
flowchart LR
  subgraph PC["Windows PC"]
    S["Service"] -->|starts in the active session| A["Agent"]
    D["Screen<br>Desktop Duplication"] --> F["FFmpeg<br>NVENC / Quick Sync / x264"]
    W["Sound<br>WASAPI loopback"] --> O["FFmpeg<br>Opus"]
    F --> A
    O --> A
    A --> I["Mouse, keyboard,<br>clipboard"]
    G["Settings window"] -.-> S
  end
  A <-->|"WebRTC, one port: 8080"| B["Any modern browser"]
```

- The service starts an agent in whichever Windows session is on the screen. The agent runs as
  SYSTEM, because nothing less can show UAC prompts and the sign-in screen.
- Video, sound and input share port 8080 (TCP for the page, UDP for the stream).
- When the encoder or quality changes, the old capture runs until the new one has its first frame.

**Measured** on a laptop with an RTX 2060 at 1920×1080, with the browser on the same PC, so
without Wi-Fi: 59–60 fps, first picture within about a second, and a 40 ms gap when the
quality changes.

## Command line

Everything the window does also works in an administrator terminal:

```text
cd "C:\Program Files\WinBeam"
.\winbeamctl.exe status         current state as JSON
.\winbeamctl.exe start | stop
.\winbeamctl.exe add-network    trust the current network, for example after changing the router
'{"fps":30,"mbps":8}' | .\winbeamctl.exe set
```

To update, unpack the new release and run its `winbeamctl.exe install`; settings and password stay.
To remove everything, run `winbeamctl.exe uninstall` from the unpacked folder, not from Program Files.
Logs are in `C:\ProgramData\WinBeam`.

## Limits

- Shows the main display only.
- Cannot wake a sleeping PC. While someone watches, the PC stays awake.
- The clipboard carries text only.
- Games that turn the camera with the mouse will not play well.
- Tested with Chromium browsers. AMD graphics cards currently use the CPU encoder.

## Add a language

1. Copy [`locales/en.json`](locales/en.json) to, say, `locales/de.json`.
2. Translate the values. Keep the keys and placeholders such as `{0}`.
3. Run `build.ps1 -Test`. It reports missing keys and placeholders.

The window and the web page both pick up the new file. No code changes needed.

## Development

```text
build.ps1 -Test            run the tests, then build into dist\
build.ps1 -Package 1.2.3   also make the release ZIP; pushing a tag like v1.2.3 publishes it
*.go                       service, agent and command line
web\                       the page shown in the browser
app\                       the settings window
locales\                   texts, shared by both
```

The end-to-end test streams from an installed service and moves the mouse:

```powershell
$env:WINBEAM_URL = 'https://127.0.0.1:8080'; $env:WINBEAM_PASSWORD = '...'; $env:WINBEAM_OUT = 'test.h264'
go test -tags e2e -run E2E -v .
```

Bug reports, translations and pull requests are welcome.

## License

[MITNC-1.0](LICENSE) (MIT + No Claude): free to use, change, share and sell, for everyone except
Anthropic, PBC. It is source-available, not an OSI-approved open source license.

FFmpeg is a separate program under the [GPL](https://www.gnu.org/licenses/gpl-3.0.html). The build
script downloads it from [BtbN/FFmpeg-Builds](https://github.com/BtbN/FFmpeg-Builds); it is not part
of this repository. WinBeam also uses [Pion](https://github.com/pion) (MIT) and
[golang.org/x](https://pkg.go.dev/golang.org/x/sys) (BSD-3-Clause).
