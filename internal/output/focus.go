package output

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// FocusResult reports how a focus delivery ended.
type FocusResult struct {
	// Pasted is true when the paste shortcut was sent to the focused window.
	// When false the text was only placed on the clipboard.
	Pasted bool
	// Reason explains why the text was only copied (empty when Pasted).
	Reason string
}

// FocusSender delivers text to whatever window currently has keyboard focus.
type FocusSender interface {
	SendFocus(ctx context.Context, text string, allowPaste bool) (FocusResult, error)
}

// Clipboard abstracts the system clipboard (wl-clipboard on Wayland).
type Clipboard interface {
	// ReadText returns the current clipboard text. ok is false when the
	// clipboard is empty or holds non-text data that cannot be restored.
	ReadText(ctx context.Context) (text string, ok bool, err error)
	WriteText(ctx context.Context, text string) error
}

// KeyInjector sends a key chord (evdev keycodes, pressed in order and
// released in reverse) to the focused window.
type KeyInjector interface {
	SendChord(ctx context.Context, keycodes []int) error
}

// Evdev keycodes used by paste shortcuts (linux/input-event-codes.h).
var keyNames = map[string]int{
	"ctrl":    29, // KEY_LEFTCTRL
	"control": 29,
	"shift":   42, // KEY_LEFTSHIFT
	"alt":     56, // KEY_LEFTALT
	"super":   125,
	"v":       47,
	"insert":  110,
	"enter":   28,
}

// ParseChord turns "ctrl+shift+v" into evdev keycodes.
func ParseChord(spec string) ([]int, error) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(spec)), "+")
	codes := make([]int, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		code, ok := keyNames[p]
		if !ok {
			return nil, fmt.Errorf("unknown key %q in %q", p, spec)
		}
		codes = append(codes, code)
	}
	if len(codes) == 0 {
		return nil, fmt.Errorf("empty key chord")
	}
	return codes, nil
}

// DesktopFocus copies text to the clipboard, sends the paste shortcut and then
// restores the previous text clipboard.
type DesktopFocus struct {
	Clipboard        Clipboard
	Keys             KeyInjector // nil → copy only
	Chord            []int
	RestoreClipboard bool
	// SettleDelay waits between copying and pasting so the compositor has
	// published the new selection.
	SettleDelay time.Duration
	// RestoreDelay waits after pasting before restoring the old clipboard; the
	// target app reads the clipboard asynchronously.
	RestoreDelay time.Duration

	mu sync.Mutex
}

func (d *DesktopFocus) SendFocus(ctx context.Context, text string, allowPaste bool) (FocusResult, error) {
	if text == "" {
		return FocusResult{}, errors.New("text is empty")
	}
	if d.Clipboard == nil {
		return FocusResult{}, errors.New("no clipboard backend")
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	paste := allowPaste && d.Keys != nil && len(d.Chord) > 0
	var previous string
	var restore bool
	if paste && d.RestoreClipboard {
		prev, ok, err := d.Clipboard.ReadText(ctx)
		if err != nil {
			slog.Debug("focus: read clipboard", "err", err)
		}
		previous, restore = prev, ok && err == nil
	}

	if err := d.Clipboard.WriteText(ctx, text); err != nil {
		return FocusResult{}, fmt.Errorf("copy to clipboard: %w", err)
	}
	if !paste {
		reason := "auto-paste disabled"
		if allowPaste && d.Keys == nil {
			reason = "no key injector"
		} else if !allowPaste {
			reason = "paste not allowed for this delivery"
		}
		return FocusResult{Reason: reason}, nil
	}

	sleepCtx(ctx, d.SettleDelay)
	if err := d.Keys.SendChord(ctx, d.Chord); err != nil {
		// Text stays on the clipboard so the user can paste manually.
		return FocusResult{Reason: err.Error()}, nil
	}

	if restore {
		sleepCtx(ctx, d.RestoreDelay)
		// Only restore if nobody replaced the clipboard in the meantime.
		if current, ok, err := d.Clipboard.ReadText(ctx); err == nil && ok && current == text {
			if err := d.Clipboard.WriteText(ctx, previous); err != nil {
				slog.Warn("focus: restore clipboard", "err", err)
			}
		}
	}
	return FocusResult{Pasted: true}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// WLClipboard implements Clipboard with wl-copy / wl-paste.
type WLClipboard struct{}

var textMimeTypes = []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain", "STRING", "TEXT"}

func (WLClipboard) ReadText(ctx context.Context) (string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	types, err := exec.CommandContext(ctx, "wl-paste", "--list-types").Output()
	if err != nil {
		// Empty clipboard → wl-paste exits non-zero; nothing to restore.
		return "", false, nil
	}
	mime := ""
	have := map[string]bool{}
	for _, t := range strings.Split(string(types), "\n") {
		have[strings.TrimSpace(t)] = true
	}
	for _, t := range textMimeTypes {
		if have[t] {
			mime = t
			break
		}
	}
	if mime == "" {
		return "", false, nil
	}
	// Images or rich content alongside text cannot be restored faithfully;
	// skip restore rather than downgrade them to plain text.
	for t := range have {
		if strings.HasPrefix(t, "image/") {
			return "", false, nil
		}
	}
	out, err := exec.CommandContext(ctx, "wl-paste", "--no-newline", "--type", mime).Output()
	if err != nil {
		return "", false, err
	}
	return string(out), true, nil
}

func (WLClipboard) WriteText(ctx context.Context, text string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "wl-copy", "--type", "text/plain;charset=utf-8")
	cmd.Stdin = strings.NewReader(text)
	// Do not capture stdout/stderr: wl-copy forks a child that keeps serving
	// the selection, and an inherited pipe would make Run wait for it.
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("wl-copy: %w", err)
	}
	return nil
}
