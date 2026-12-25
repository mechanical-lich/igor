package main

import (
	"os"

	"github.com/charmbracelet/x/term"
	"github.com/mechanical-lich/igor/internal/app"
	"github.com/mechanical-lich/igor/internal/tui"
)

// This is the only file of the command that touches the full-screen interface.
// -p and the line-by-line chat, which scripts use, never reach it.

// canDraw reports whether there is a terminal to draw on and to read keys from.
func canDraw() bool {
	return term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) && os.Getenv("TERM") != "dumb"
}

func fullScreenChat(a *app.App, open func() (*app.Session, error), configPath string, showThinking bool) error {
	return tui.Run(a, open, configPath, showThinking)
}
