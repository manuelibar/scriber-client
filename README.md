# scriber-client (`stt`)

Go daemon + CLI for terminal-first STT. It listens on a global hotkey, captures mic audio, sends it to `scriber-server`, and injects each completed speech capture into the selected PTY. Streams are STT-owned PTY sessions with slot IDs and optional human names, so no terminal multiplexer is required.

Every capture is saved as diagnostic WAV/JSON data. The default directory is `~/.local/state/stt/transcripts/`; do not point it at the repo root except for a temporary debug run.

## Requirements

- Linux
- evdev access: `sudo usermod -aG input $USER`, then relogin
- `pipewire-pulse`
- `libnotify-bin`
- Go 1.23+ and gcc for native builds, or Docker for build-only client builds

## Build and install

```bash
make build        # produces ./dist/stt
make install      # installs ~/.local/bin/stt
```

Docker build path:

```bash
make build-docker
make install
```

## Run

```bash
stt start
stt attach [NAME]
```

Stop everything started by `stt start`:

```bash
stt shutdown
```

For foreground daemon debugging, run `stt daemon` directly.

## CLI

```bash
stt start                  # start Docker backend and host daemon
stt shutdown               # gracefully stop daemon and Docker backend
stt daemon [--transcripts-dir DIR]
stt attach [NAME]         # start an STT-managed terminal stream and select it
stt attach --language es notes
stt attach [NAME] -- codex # run a command inside the managed terminal
stt detach NAME|SLOT      # remove a stream by name or slot number
stt stream set-slot NAME N
stt stream clear-slot NAME
stt select NAME           # select the one stream that receives dictated text
stt cycle                 # rotate selection to next live stream
stt paste [N]             # inject the last N visible owned transcripts; default 1
stt fix --from A --to B --last N
stt history ls [STREAM]   # list recent owned transcript messages
stt history prune         # preview and delete transcript history after confirmation
stt monitor               # live daemon dashboard, streams, selected target, and audio level
stt monitor --once        # print one combined snapshot and exit
stt doctor                # diagnose setup
```

## Config

Default config path: `~/.config/stt/config.yml`.

```yaml
hotkey:
  device: auto
  talk_key: KEY_RIGHTCTRL
  cycle_key: KEY_RIGHTMETA
  cancel_key: KEY_ESC
  query_key: KEY_SLASH
  hold_threshold_ms: 1000
  double_tap_window_ms: 300

audio:
  device: default
  sample_rate: 16000

server:
  url: http://127.0.0.1:8765
  timeout_ms: 30000

ui:
  beeps: false
  notifications: true

storage:
  transcripts_dir: ~/.local/state/stt/transcripts
  registry_path: ~/.local/state/stt/registry.json
```

Server timeouts below 30 seconds are clamped to 30 seconds. Long captures get a
larger per-capture transcription timeout based on the audio duration.

## Stream workflow

Start a managed terminal stream:

```bash
stt attach codex-main
```

This replaces the current terminal with a shell running inside an STT-owned PTY. If `NAME` is omitted, the stream remains unnamed and is identified by its assigned slot. Anything you run inside that shell, including `codex`, receives dictated text through the PTY input path.

From another terminal:

```bash
stt monitor --once
```

Create another managed stream, then select where final dictation goes:

```bash
stt attach notes
stt stream set-slot codex-main 1
stt stream set-slot notes 2
stt select codex-main
stt detach 2
```

Only the selected stream receives dictated text when recording stops. Each completed capture is injected immediately with a trailing space and saved to visible transcript history. Captures are independent; the daemon does not join them into a hidden text buffer and does not call Codex to rewrite them.

Attach a stream with a language when that destination should transcribe in a
specific language. Locale values are normalized to Whisper language codes, so
`es-ES`, `es_AR`, and `es` all become `es`.

```bash
stt attach --language es-ES messages
stt attach --language en-US codex-main
stt attach --language auto scratch
```

To inject recent visible dictation into the selected stream:

```bash
stt paste      # inject the latest non-empty transcript
stt paste 3    # inject the last 3, oldest-to-newest, separated by spaces
```

To move the last visible owned messages from one stream's history to another
and inject that text into the destination stream:

```bash
stt fix --from notes --to codex-main --last 3
stt fix --to codex-main --last 1   # --from defaults visibly to the active stream
```

Fixing updates transcript history ownership and injects text into the
destination stream. It does not try to remove text that was already streamed into
the source PTY.

To inspect persisted message ownership without needing the daemon:

```bash
stt history ls
stt history ls codex-main --limit 10
stt history ls notes --offset 10 --limit 10
```

`stt history ls` reads the persisted owned history immediately. `--offset`
skips newest matching messages first, so `--offset 10 --limit 10` shows the
next older page. Output is chronological inside each page, with the newest
message last. Use `--porcelain` for stable quoted lines.

`stt monitor` is dashboard-only by default. Use `stt monitor --history-limit 20` to opt into a small session history window, or `--history-stream NAME` to show one stream's session history.

To prune transcript JSON/WAV history:

```bash
stt history prune --dry-run
stt history prune --empty
stt history prune --older-than 7d --force
stt history prune --keep-last 50 --force
```

Without filters, `stt history prune` targets all transcript history in the configured transcript directory. It prints exact record/file/byte stats and asks for confirmation unless `--force` is passed. Useful filters include `--empty`, `--failed`, `--successful`, `--stream NAME`, `--before DATE`, `--older-than DURATION`, `--keep-last N`, and `--orphan-audio`.

## Focus stream (dictate into the focused window)

Besides attached terminals, the daemon registers a built-in `focus` stream. It
sits in the normal cycle (`cycle_key`) next to your terminals. Dictation sent to
it goes to whatever window has keyboard focus — Meet chat, Slack, Discord, the
browser — instead of a fixed terminal:

1. the text is copied with `wl-copy`;
2. the paste shortcut (`ctrl+v` by default) is sent through the
   xdg-desktop-portal **RemoteDesktop** interface (works on GNOME/KDE Wayland,
   no root, no `ydotool`);
3. the previous text clipboard is restored ~0.6 s later, unless something new
   was copied meanwhile. Image clipboards are never overwritten-and-restored.

The focus stream is always on: there is nothing to enable. The first time the
daemon starts without permission it asks for keyboard access in the background
(GNOME shows a "Remote Desktop" dialog once; the restore token is saved to
`~/.local/state/stt/portal-restore-token`). `stt focus status` shows readiness.

Until that permission is granted, or when a dictation is recovered after a
daemon restart, the text is only copied and a notification asks you to paste it with
Ctrl+V. Recovered dictations are never typed into whatever window is focused
later.

```yaml
focus:
  name: focus
  paste_keys: ctrl+v      # ctrl+shift+v / shift+insert also supported
  restore_clipboard: true
```

Terminals keep using attached streams; `ctrl+v` is not a paste shortcut in most
terminals.

Press-and-hold of the talk key always dictates into the focus stream (whatever
window has keyboard focus); double-tap lock keeps going to the active stream.

## Hotkey behavior

- Hold the talk key (default `KEY_RIGHTCTRL`) for one second to record; release to transcribe and paste the text into the focused window (focus stream).
- Double-stroke the talk key to start a locked recording; stroke the talk key again to stop.
- Press the cancel key (default `KEY_ESC`) to discard the current capture.
- Tap the cycle key (default `KEY_RIGHTMETA`) to rotate the selected stream.
- Press right-Ctrl + F1-F9 to select an assigned stream; new streams take the first free slot automatically, and the chord cancels any capture started by that key press.
- Press right-Ctrl + / to show the selected target as a desktop notification; the chord also cancels any capture started by that key press.

## Operational checks

```bash
stt monitor --once
stt doctor
```
