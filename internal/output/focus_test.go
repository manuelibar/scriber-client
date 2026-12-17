package output

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"scriber/internal/ipc"
)

type fakeClipboard struct {
	text   string
	ok     bool
	writes []string
}

func (f *fakeClipboard) ReadText(context.Context) (string, bool, error) { return f.text, f.ok, nil }
func (f *fakeClipboard) WriteText(_ context.Context, t string) error {
	f.text, f.ok = t, true
	f.writes = append(f.writes, t)
	return nil
}

type fakeKeys struct {
	chords [][]int
	err    error
}

func (f *fakeKeys) SendChord(_ context.Context, codes []int) error {
	f.chords = append(f.chords, codes)
	return f.err
}

func TestParseChord(t *testing.T) {
	got, err := ParseChord("Ctrl+Shift+V")
	if err != nil || !reflect.DeepEqual(got, []int{29, 42, 47}) {
		t.Fatalf("ParseChord = %v, %v", got, err)
	}
	if _, err := ParseChord("ctrl+q"); err == nil {
		t.Fatal("expected error for unknown key")
	}
}

func TestDesktopFocusPastesAndRestores(t *testing.T) {
	clip := &fakeClipboard{text: "previous", ok: true}
	keys := &fakeKeys{}
	d := &DesktopFocus{Clipboard: clip, Keys: keys, Chord: []int{29, 47}, RestoreClipboard: true}
	res, err := d.SendFocus(context.Background(), "hola", true)
	if err != nil || !res.Pasted {
		t.Fatalf("SendFocus = %+v, %v", res, err)
	}
	if len(keys.chords) != 1 {
		t.Fatalf("chords sent = %d", len(keys.chords))
	}
	if !reflect.DeepEqual(clip.writes, []string{"hola", "previous"}) {
		t.Fatalf("clipboard writes = %v", clip.writes)
	}
}

func TestDesktopFocusCopyOnlyWhenPasteNotAllowed(t *testing.T) {
	clip := &fakeClipboard{text: "previous", ok: true}
	keys := &fakeKeys{}
	d := &DesktopFocus{Clipboard: clip, Keys: keys, Chord: []int{29, 47}, RestoreClipboard: true}
	res, err := d.SendFocus(context.Background(), "hola", false)
	if err != nil || res.Pasted {
		t.Fatalf("SendFocus = %+v, %v", res, err)
	}
	if len(keys.chords) != 0 {
		t.Fatal("must not send keys for recovered deliveries")
	}
	if clip.text != "hola" {
		t.Fatalf("clipboard = %q, want dictation left for manual paste", clip.text)
	}
}

func TestDesktopFocusKeyFailureLeavesTextOnClipboard(t *testing.T) {
	clip := &fakeClipboard{text: "previous", ok: true}
	keys := &fakeKeys{err: errors.New("not authorized")}
	d := &DesktopFocus{Clipboard: clip, Keys: keys, Chord: []int{29, 47}, RestoreClipboard: true}
	res, err := d.SendFocus(context.Background(), "hola", true)
	if err != nil || res.Pasted || res.Reason == "" {
		t.Fatalf("SendFocus = %+v, %v", res, err)
	}
	if clip.text != "hola" {
		t.Fatalf("clipboard = %q, want dictation", clip.text)
	}
}

func TestDesktopFocusSkipsRestoreWhenClipboardChanged(t *testing.T) {
	clip := &fakeClipboard{text: "previous", ok: true}
	keys := &fakeKeys{}
	d := &DesktopFocus{Clipboard: clip, Keys: keys, Chord: []int{29, 47}, RestoreClipboard: true}
	// Simulate the user copying something right after the paste.
	d.Keys = keyFunc(func() { clip.text = "user copied" })
	if _, err := d.SendFocus(context.Background(), "hola", true); err != nil {
		t.Fatal(err)
	}
	if clip.text != "user copied" {
		t.Fatalf("clipboard = %q, restore must not clobber newer content", clip.text)
	}
}

type keyFunc func()

func (f keyFunc) SendChord(context.Context, []int) error { f(); return nil }

type fakeFocus struct {
	texts      []string
	allowPaste []bool
}

func (f *fakeFocus) SendFocus(_ context.Context, text string, allow bool) (FocusResult, error) {
	f.texts = append(f.texts, text)
	f.allowPaste = append(f.allowPaste, allow)
	return FocusResult{Pasted: allow}, nil
}

type alwaysDead struct{}

func (alwaysDead) Alive(ipc.Target) bool { return false }

func TestRegistryFocusStream(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	reg, err := NewRegistryWithBackend(path, alwaysDead{})
	if err != nil {
		t.Fatal(err)
	}
	focus := &fakeFocus{}
	reg.SetFocusSender(focus)
	if err := reg.EnsureFocusStream("focus", true); err != nil {
		t.Fatal(err)
	}
	if s := reg.ActiveStream(); s == nil || s.Target.TargetType != ipc.TargetTypeFocus {
		t.Fatalf("focus should become active when nothing else is live, got %+v", s)
	}
	// Liveness pruning must not kill the focus stream.
	if dead := reg.PruneDead(); len(dead) != 0 {
		t.Fatalf("PruneDead marked %v dead", dead)
	}
	if _, err := reg.Cycle(); err != nil {
		t.Fatalf("Cycle: %v", err)
	}
	if _, res, err := reg.Deliver(context.Background(), "focus", "hola ", false); err != nil || res.Pasted {
		t.Fatalf("Deliver = %+v, %v", res, err)
	}
	if !reflect.DeepEqual(focus.texts, []string{"hola "}) || focus.allowPaste[0] {
		t.Fatalf("focus sender got %v %v", focus.texts, focus.allowPaste)
	}
	// Survives reload; idempotent.
	reg2, err := NewRegistryWithBackend(path, alwaysDead{})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg2.EnsureFocusStream("focus", true); err != nil {
		t.Fatal(err)
	}
	streams, _, _ := reg2.Streams()
	if len(streams) != 1 {
		t.Fatalf("streams = %d, want 1", len(streams))
	}
	if err := reg2.EnsureFocusStream("focus", false); err != nil {
		t.Fatal(err)
	}
	if streams, _, _ := reg2.Streams(); len(streams) != 0 {
		t.Fatalf("disabled focus stream still registered: %+v", streams)
	}
}

func TestRegistryFocusDoesNotStealActiveTerminal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	reg, err := NewRegistryWithBackend(path, alwaysDead{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Attach(&ipc.AttachRequest{StreamName: "workflow", TargetType: ipc.TargetTypePTY, TargetRef: "/tmp/x.sock", PID: 1}); err != nil {
		t.Fatal(err)
	}
	if err := reg.EnsureFocusStream("focus", true); err != nil {
		t.Fatal(err)
	}
	if s := reg.ActiveStream(); s == nil || s.Name != "workflow" {
		t.Fatalf("active = %+v, want workflow", s)
	}
	next, err := reg.Cycle()
	if err != nil || next != "focus" {
		t.Fatalf("Cycle = %q, %v; want focus", next, err)
	}
}
