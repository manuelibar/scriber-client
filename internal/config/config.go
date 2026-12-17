package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

type Hotkey struct {
	Device            string `yaml:"device"`
	TalkKey           string `yaml:"talk_key"`
	CycleKey          string `yaml:"cycle_key"`
	CancelKey         string `yaml:"cancel_key"`
	QueryKey          string `yaml:"query_key"`
	HoldThresholdMs   int    `yaml:"hold_threshold_ms"`
	DoubleTapWindowMs int    `yaml:"double_tap_window_ms"`
}

type Audio struct {
	Device     string `yaml:"device"`
	SampleRate int    `yaml:"sample_rate"`
}

type Server struct {
	URL       string `yaml:"url"`
	TimeoutMs int    `yaml:"timeout_ms"`
}

type Storage struct {
	TranscriptsDir string `yaml:"transcripts_dir"`
	RegistryPath   string `yaml:"registry_path"`
}

type UI struct {
	Beeps         bool `yaml:"beeps"`
	Notifications bool `yaml:"notifications"`
}

// Focus configures the built-in "focus" stream: dictation goes to whatever
// window has keyboard focus (clipboard + synthetic paste shortcut). The focus
// stream is always on and press-and-hold dictation always goes to it.
type Focus struct {
	Name string `yaml:"name"`
	// PasteKeys is the shortcut sent after copying, e.g. "ctrl+v",
	// "ctrl+shift+v" or "shift+insert".
	PasteKeys string `yaml:"paste_keys"`
	// RestoreClipboard puts the previous text clipboard back after pasting.
	RestoreClipboard bool `yaml:"restore_clipboard"`
	// TokenPath stores the portal restore token so the permission dialog is
	// only shown once.
	TokenPath string `yaml:"token_path"`
}

type Config struct {
	Hotkey  Hotkey  `yaml:"hotkey"`
	Audio   Audio   `yaml:"audio"`
	Server  Server  `yaml:"server"`
	Storage Storage `yaml:"storage"`
	UI      UI      `yaml:"ui"`
	Focus   Focus   `yaml:"focus"`
}

const MinHoldThresholdMs = 1000
const MinServerTimeoutMs = 30000

func Defaults() *Config {
	home, _ := os.UserHomeDir()
	state := filepath.Join(home, ".local", "state", "stt")
	return &Config{
		Hotkey: Hotkey{
			Device:            "auto",
			TalkKey:           "KEY_RIGHTCTRL",
			CycleKey:          "KEY_RIGHTMETA",
			CancelKey:         "KEY_ESC",
			QueryKey:          "KEY_SLASH",
			HoldThresholdMs:   MinHoldThresholdMs,
			DoubleTapWindowMs: 300,
		},
		Audio: Audio{
			Device:     "default",
			SampleRate: 16000,
		},
		Server: Server{
			URL:       "http://127.0.0.1:8765",
			TimeoutMs: MinServerTimeoutMs,
		},
		Storage: Storage{
			TranscriptsDir: filepath.Join(state, "transcripts"),
			RegistryPath:   filepath.Join(state, "registry.json"),
		},
		UI: UI{
			Beeps:         true,
			Notifications: true,
		},
		Focus: Focus{
			Name:             "focus",
			PasteKeys:        "ctrl+v",
			RestoreClipboard: true,
			TokenPath:        filepath.Join(state, "portal-restore-token"),
		},
	}
}

func DefaultPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "stt", "config.yml")
}

func LoadDefault() (*Config, error) {
	return Load(DefaultPath())
}

// Load reads YAML from path, layering it over defaults. Missing file → defaults only.
func Load(path string) (*Config, error) {
	cfg := Defaults()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.Normalize()
	cfg.Storage.TranscriptsDir = ExpandPath(cfg.Storage.TranscriptsDir)
	cfg.Storage.RegistryPath = ExpandPath(cfg.Storage.RegistryPath)
	cfg.Focus.TokenPath = ExpandPath(cfg.Focus.TokenPath)
	return cfg, nil
}

func (c *Config) Normalize() {
	if c.Hotkey.HoldThresholdMs < MinHoldThresholdMs {
		c.Hotkey.HoldThresholdMs = MinHoldThresholdMs
	}
	if c.Server.TimeoutMs < MinServerTimeoutMs {
		c.Server.TimeoutMs = MinServerTimeoutMs
	}
	defaults := Defaults()
	if strings.TrimSpace(c.Focus.Name) == "" {
		c.Focus.Name = defaults.Focus.Name
	}
	if strings.TrimSpace(c.Focus.PasteKeys) == "" {
		c.Focus.PasteKeys = defaults.Focus.PasteKeys
	}
	if strings.TrimSpace(c.Focus.TokenPath) == "" {
		c.Focus.TokenPath = defaults.Focus.TokenPath
	}
}

func ExpandPath(path string) string {
	if path == "~" {
		home, _ := os.UserHomeDir()
		return home
	}
	if len(path) >= 2 && path[:2] == "~/" {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, path[2:])
	}
	return path
}

// SocketPath returns the IPC unix socket path.
func SocketPath() string {
	return filepath.Join(RuntimeDir(), "daemon.sock")
}

func RuntimeDir() string {
	if runtime := os.Getenv("XDG_RUNTIME_DIR"); runtime != "" {
		return filepath.Join(runtime, "stt")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("stt-%d", os.Getuid()))
}

func TargetSocketPath(streamName string, pid int) string {
	return filepath.Join(RuntimeDir(), "targets", fmt.Sprintf("%s-%d.sock", SafeName(streamName), pid))
}

var nonSafeName = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func SafeName(name string) string {
	name = strings.TrimSpace(strings.ToLower(name))
	name = nonSafeName.ReplaceAllString(name, "-")
	name = strings.Trim(name, "-")
	if name == "" {
		return "stream"
	}
	if len(name) > 40 {
		name = name[:40]
		name = strings.Trim(name, "-")
	}
	if name == "" {
		return "stream"
	}
	return name
}
