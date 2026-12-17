package main

import (
	"fmt"
	"os/exec"

	"github.com/spf13/cobra"

	"scriber/internal/config"
	"scriber/internal/output"
)

func focusCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "focus",
		Short: "Inspect the focus stream (dictate into the focused window)",
	}
	c.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Show focus stream configuration and readiness",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.LoadDefault()
			if err != nil {
				return err
			}
			for _, line := range focusStatusLines(cfg) {
				fmt.Println(line)
			}
			return nil
		},
	})
	return c
}

func focusStatusLines(cfg *config.Config) []string {
	f := cfg.Focus
	kb := &output.PortalKeyboard{TokenPath: f.TokenPath}
	_, chordErr := output.ParseChord(f.PasteKeys)
	_, wlErr := exec.LookPath("wl-copy")
	lines := []string{
		fmt.Sprintf("stream:            %q (always on; hold dictates here)", f.Name),
		fmt.Sprintf("restore_clipboard: %v", f.RestoreClipboard),
		fmt.Sprintf("wl-copy:           %s", okOr(wlErr)),
		fmt.Sprintf("paste_keys:        %s (%s)", f.PasteKeys, okOr(chordErr)),
		fmt.Sprintf("portal permission: %s", map[bool]string{true: "granted", false: "missing (the daemon asks for it on start)"}[kb.HasToken()]),
	}
	return lines
}

func okOr(err error) string {
	if err != nil {
		return "ERROR " + err.Error()
	}
	return "ok"
}
