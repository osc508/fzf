//go:build !windows

package tui

// TerminalSupportsSemantics is for choosing a renderer. The light renderer, which
// is the only one that supports OSC 508, asks the terminal itself here.
func TerminalSupportsSemantics() bool {
	return true
}
