//go:build !windows

package tui

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

const textAction = "\x1b]508;t=action:node=2:do=set_value;eyJ2YWx1ZSI6ImEifQ\x1b\\"

func TestSemanticFrame(t *testing.T) {
	r, written, _ := silentTerminal(t)
	w := r.SemanticsWriter()
	w.Write([]byte("<first>"))

	r.BeginSemanticFrame()
	w.Write([]byte("<tree>"))
	r.stderr("cells")
	r.flush()
	r.EndSemanticFrame()

	// Nothing to draw
	r.BeginSemanticFrame()
	w.Write([]byte("<last>"))
	r.EndSemanticFrame()

	out := written()
	for _, part := range []string{"<first>", "\x1b[?2026h", "cells", "<tree>", "\x1b[?2026l", "<last>"} {
		idx := strings.Index(out, part)
		if idx < 0 {
			t.Fatalf("no %q where expected", part)
		}
		out = out[idx+len(part):]
	}
}

func TestIncompleteTextAction(t *testing.T) {
	for i := range len(textAction) + 1 {
		want := i >= len("\x1b]508;") && i < len(textAction)
		if got := incompleteTextAction([]byte("abc" + textAction[:i])); got != want {
			t.Errorf("%q: %v, want %v", textAction[:i], got, want)
		}
	}
	if incompleteTextAction([]byte("\x1b]50")) || incompleteTextAction([]byte("\x1b]11;rgb")) {
		t.Error("waiting for something that is not ours")
	}
}

// The terminal's messages reach the handler, but none of them becomes input, no
// matter how they are split.
func TestSemanticInput(t *testing.T) {
	messages := "\x1b[?508;1;1;4;256;2000;7y\x1b[?508;2y" + textAction + "\x1b[?508;4;0;6;1y"
	split := strings.Index(messages, "eyJ2")
	r, _, write := silentTerminal(t)
	var seen strings.Builder
	r.SetInputHandler(func(input []byte) { seen.Write(input) })

	write(messages[:split])
	go func() {
		time.Sleep(20 * time.Millisecond)
		write(messages[split:] + "q")
	}()
	for {
		event := r.GetChar(false)
		if event.Type == Invalid {
			continue
		}
		if event.Type != Rune || event.Char != 'q' {
			t.Errorf("unexpected event %v", event)
		}
		break
	}
	if seen.String() != messages+"q" {
		t.Errorf("handler got %q", seen.String())
	}
}

func TestSettleSemantics(t *testing.T) {
	t.Run("nobody reading", func(t *testing.T) {
		r, _, write := silentTerminal(t)
		write("\x1b[?508;2y\x1b[?62;22cx")
		r.SettleSemantics()
		// What was typed after the answer is left alone
		if event := r.GetChar(false); event.Type != Rune || event.Char != 'x' {
			t.Errorf("unexpected event %v", event)
		}
	})
	t.Run("input loop reading", func(t *testing.T) {
		r, _, write := silentTerminal(t)
		events := make(chan Event)
		go func() {
			for {
				event := r.GetChar(false)
				if event.Type != Invalid {
					events <- event
					return
				}
			}
		}()
		time.Sleep(10 * time.Millisecond)
		time.AfterFunc(20*time.Millisecond, func() { write("\x1b[?508;2y\x1b[?62;22c") })
		start := time.Now()
		r.SettleSemantics()
		if time.Since(start) >= settleTimeout {
			t.Error("missed the answer")
		}
		write("x")
		if event := <-events; event.Type != Rune || event.Char != 'x' {
			t.Errorf("unexpected event %v", event)
		}
	})
	t.Run("no answer", func(t *testing.T) {
		r, _, _ := silentTerminal(t)
		start := time.Now()
		r.SettleSemantics()
		if elapsed := time.Since(start); elapsed > 2*settleTimeout {
			t.Errorf("took %v", elapsed)
		}
	})
}

// silentTerminal returns a renderer, what it has written, and a way to send it
// input.
func silentTerminal(t *testing.T) (*LightRenderer, func() string, func(string)) {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inR.Close(); inW.Close(); outR.Close(); outW.Close() })
	written := func() string {
		outW.Close()
		out, _ := io.ReadAll(outR)
		return string(out)
	}
	return &LightRenderer{ttyin: inR, ttyout: outW, escDelay: defaultEscDelay}, written, func(input string) { inW.WriteString(input) }
}
