package output

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	portalBus       = "org.freedesktop.portal.Desktop"
	portalPath      = dbus.ObjectPath("/org/freedesktop/portal/desktop")
	portalRD        = "org.freedesktop.portal.RemoteDesktop"
	portalRequest   = "org.freedesktop.portal.Request"
	portalSession   = "org.freedesktop.portal.Session"
	deviceKeyboard  = uint32(1)
	persistUntilRev = uint32(2) // keep permission until explicitly revoked
)

// ErrPortalDenied is returned when the user rejects the permission dialog.
var ErrPortalDenied = errors.New("remote desktop permission denied")

// PortalKeyboard injects key events through the xdg-desktop-portal
// RemoteDesktop interface. Works on GNOME/KDE Wayland without root. The first
// grant shows a permission dialog (requested in the background, see
// RequestAuthorization); the restore token saved at TokenPath lets later
// sessions start silently. The session is closed after IdleTimeout so
// the desktop's "remote control" indicator does not stay on.
type PortalKeyboard struct {
	TokenPath   string
	IdleTimeout time.Duration
	// Interactive allows showing the permission dialog and waiting for it.
	// The daemon keeps this false so a dictation never blocks on the dialog;
	// a missing token triggers RequestAuthorization instead.
	Interactive bool

	authorizing atomic.Bool

	mu       sync.Mutex
	conn     *dbus.Conn
	session  dbus.ObjectPath
	lastUsed time.Time
	timer    *time.Timer
}

// HasToken reports whether the permission was granted before.
func (p *PortalKeyboard) HasToken() bool {
	return p.readToken() != ""
}

func (p *PortalKeyboard) SendChord(ctx context.Context, keycodes []int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ensureSessionLocked(ctx); err != nil {
		return err
	}
	if err := p.sendChordLocked(keycodes); err != nil {
		// The session may have been closed by the desktop; retry once.
		p.closeLocked()
		if err2 := p.ensureSessionLocked(ctx); err2 != nil {
			return fmt.Errorf("%v (reconnect: %w)", err, err2)
		}
		if err := p.sendChordLocked(keycodes); err != nil {
			return err
		}
	}
	p.touchLocked()
	return nil
}

// RequestAuthorization shows the permission dialog in the background when no
// token exists yet. It uses its own portal session, so dictations keep being
// delivered (copy-only) while the dialog is open. At most one request runs at
// a time.
func (p *PortalKeyboard) RequestAuthorization() {
	if p.HasToken() || !p.authorizing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer p.authorizing.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		slog.Info("focus: requesting keyboard permission (accept the Remote Desktop dialog)")
		kb := &PortalKeyboard{TokenPath: p.TokenPath}
		if err := kb.Authorize(ctx); err != nil {
			slog.Warn("focus: keyboard permission", "err", err)
			return
		}
		if !kb.HasToken() {
			slog.Warn("focus: permission granted but the desktop returned no restore token")
			return
		}
		slog.Info("focus: keyboard permission granted")
	}()
}

// Authorize opens a session interactively (showing the dialog if needed) and
// stores the restore token.
func (p *PortalKeyboard) Authorize(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Interactive = true
	p.closeLocked()
	if err := p.ensureSessionLocked(ctx); err != nil {
		return err
	}
	p.closeLocked()
	return nil
}

func (p *PortalKeyboard) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closeLocked()
}

func (p *PortalKeyboard) sendChordLocked(keycodes []int) error {
	obj := p.conn.Object(portalBus, portalPath)
	send := func(code int, state uint32) error {
		return obj.Call(portalRD+".NotifyKeyboardKeycode", 0, p.session, map[string]dbus.Variant{}, int32(code), state).Err
	}
	pressed := 0
	var err error
	for _, code := range keycodes {
		if err = send(code, 1); err != nil {
			break
		}
		pressed++
		time.Sleep(8 * time.Millisecond)
	}
	// Always release whatever was pressed, in reverse order, so no modifier
	// stays stuck.
	for i := pressed - 1; i >= 0; i-- {
		if rerr := send(keycodes[i], 0); rerr != nil && err == nil {
			err = rerr
		}
		time.Sleep(8 * time.Millisecond)
	}
	return err
}

func (p *PortalKeyboard) touchLocked() {
	p.lastUsed = time.Now()
	idle := p.IdleTimeout
	if idle <= 0 {
		idle = 20 * time.Second
	}
	if p.timer != nil {
		p.timer.Stop()
	}
	p.timer = time.AfterFunc(idle, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if time.Since(p.lastUsed) >= idle {
			p.closeLocked()
		}
	})
}

func (p *PortalKeyboard) closeLocked() {
	if p.conn != nil && p.session != "" {
		_ = p.conn.Object(portalBus, p.session).Call(portalSession+".Close", 0).Err
	}
	if p.conn != nil {
		_ = p.conn.Close()
	}
	p.conn = nil
	p.session = ""
}

func (p *PortalKeyboard) ensureSessionLocked(ctx context.Context) error {
	if p.conn != nil && p.session != "" {
		return nil
	}
	token := p.readToken()
	if token == "" && !p.Interactive {
		p.RequestAuthorization()
		return errors.New("remote desktop permission not granted yet; accept the Remote Desktop dialog")
	}
	// Private connection (auth + hello done by ConnectSessionBus) so Close
	// does not tear down a shared bus used elsewhere.
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("session bus: %w", err)
	}
	p.conn = conn

	sessionToken := randToken()
	res, err := p.request(ctx, 5*time.Second, func(handle string) *dbus.Call {
		return conn.Object(portalBus, portalPath).Call(portalRD+".CreateSession", 0, map[string]dbus.Variant{
			"handle_token":         dbus.MakeVariant(handle),
			"session_handle_token": dbus.MakeVariant(sessionToken),
		})
	})
	if err != nil {
		p.closeLocked()
		return fmt.Errorf("CreateSession: %w", err)
	}
	sessionStr, _ := res["session_handle"].Value().(string)
	if sessionStr == "" {
		p.closeLocked()
		return errors.New("CreateSession: no session handle")
	}
	p.session = dbus.ObjectPath(sessionStr)

	selectOpts := map[string]dbus.Variant{
		"types":        dbus.MakeVariant(deviceKeyboard),
		"persist_mode": dbus.MakeVariant(persistUntilRev),
	}
	if token != "" {
		selectOpts["restore_token"] = dbus.MakeVariant(token)
	}
	if _, err := p.request(ctx, 5*time.Second, func(handle string) *dbus.Call {
		selectOpts["handle_token"] = dbus.MakeVariant(handle)
		return conn.Object(portalBus, portalPath).Call(portalRD+".SelectDevices", 0, p.session, selectOpts)
	}); err != nil {
		p.closeLocked()
		return fmt.Errorf("SelectDevices: %w", err)
	}

	// With a valid restore token Start returns immediately; otherwise the
	// desktop shows a dialog, so allow the user time to answer.
	startTimeout := 5 * time.Second
	if p.Interactive {
		startTimeout = 2 * time.Minute
	}
	res, err = p.request(ctx, startTimeout, func(handle string) *dbus.Call {
		return conn.Object(portalBus, portalPath).Call(portalRD+".Start", 0, p.session, "", map[string]dbus.Variant{
			"handle_token": dbus.MakeVariant(handle),
		})
	})
	if err != nil {
		p.closeLocked()
		if errors.Is(err, ErrPortalDenied) && token != "" {
			// Stale token: forget it so the next paste asks again.
			_ = os.Remove(p.TokenPath)
		}
		return fmt.Errorf("Start: %w", err)
	}
	if devices, ok := res["devices"].Value().(uint32); ok && devices&deviceKeyboard == 0 {
		p.closeLocked()
		return errors.New("Start: keyboard access not granted")
	}
	// Restore tokens are single use: always persist the new one.
	if newToken, ok := res["restore_token"].Value().(string); ok && newToken != "" {
		if err := p.writeToken(newToken); err != nil {
			slog.Warn("focus: save portal token", "err", err)
		}
	}
	return nil
}

// request performs a portal call that answers through a Request object's
// Response signal.
func (p *PortalKeyboard) request(ctx context.Context, timeout time.Duration, call func(handle string) *dbus.Call) (map[string]dbus.Variant, error) {
	handle := randToken()
	sender := strings.ReplaceAll(strings.TrimPrefix(p.conn.Names()[0], ":"), ".", "_")
	reqPath := dbus.ObjectPath(fmt.Sprintf("/org/freedesktop/portal/desktop/request/%s/%s", sender, handle))

	// Subscribe before calling so the Response cannot be missed.
	if err := p.conn.AddMatchSignal(
		dbus.WithMatchObjectPath(reqPath),
		dbus.WithMatchInterface(portalRequest),
		dbus.WithMatchMember("Response"),
	); err != nil {
		return nil, err
	}
	defer func() {
		_ = p.conn.RemoveMatchSignal(
			dbus.WithMatchObjectPath(reqPath),
			dbus.WithMatchInterface(portalRequest),
			dbus.WithMatchMember("Response"),
		)
	}()
	ch := make(chan *dbus.Signal, 4)
	p.conn.Signal(ch)
	defer p.conn.RemoveSignal(ch)

	c := call(handle)
	if c.Err != nil {
		return nil, c.Err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, errors.New("timed out waiting for portal response")
		case sig := <-ch:
			if sig == nil || sig.Path != reqPath || sig.Name != portalRequest+".Response" || len(sig.Body) < 2 {
				continue
			}
			code, _ := sig.Body[0].(uint32)
			results, _ := sig.Body[1].(map[string]dbus.Variant)
			switch code {
			case 0:
				return results, nil
			case 1:
				return nil, ErrPortalDenied
			default:
				return nil, fmt.Errorf("portal request failed (code %d)", code)
			}
		}
	}
}

func (p *PortalKeyboard) readToken() string {
	if p.TokenPath == "" {
		return ""
	}
	data, err := os.ReadFile(p.TokenPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func (p *PortalKeyboard) writeToken(token string) error {
	if p.TokenPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p.TokenPath), 0o700); err != nil {
		return err
	}
	tmp := p.TokenPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(token+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.TokenPath)
}

func randToken() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "stt_" + hex.EncodeToString(b[:])
}
