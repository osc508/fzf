package tui

import (
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// How long to wait for the terminal to say whether it supports OSC 508
const semanticsQueryTimeout = 500 * time.Millisecond

const keyEvent = 1

// inputRecord is an INPUT_RECORD, as it is for a key.
type inputRecord struct {
	eventType   uint16
	_           uint16
	keyDown     int32
	repeatCount uint16
	keyCode     uint16
	scanCode    uint16
	char        uint16
	controlKeys uint32
}

var (
	kernel32          = windows.NewLazySystemDLL("kernel32.dll")
	readConsoleInput  = kernel32.NewProc("ReadConsoleInputW")
	writeConsoleInput = kernel32.NewProc("WriteConsoleInputW")
)

// TerminalSupportsSemantics reports whether the terminal says that it supports
// OSC 508. It asks once, and the first call has to come before anything else
// reads the input, because the renderer to use depends on the answer.
//
// The answer arrives as keys. Whatever the user has typed in the meantime goes
// back to where it came from.
var TerminalSupportsSemantics = sync.OnceValue(func() bool {
	if !IsLightRendererSupported() {
		return false
	}
	in, err := syscall.Open("CONIN$", syscall.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer syscall.Close(in)
	out, err := syscall.Open("CONOUT$", syscall.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer syscall.Close(out)

	var inMode, outMode uint32
	if windows.GetConsoleMode(windows.Handle(in), &inMode) != nil || windows.GetConsoleMode(windows.Handle(out), &outMode) != nil {
		return false
	}
	windows.SetConsoleMode(windows.Handle(in), consoleFlagsInput)
	windows.SetConsoleMode(windows.Handle(out), consoleFlagsOutput)
	defer windows.SetConsoleMode(windows.Handle(in), inMode)
	defer windows.SetConsoleMode(windows.Handle(out), outMode)

	// Every terminal answers the second question, so there is no need to wait
	// when it does not know the first
	if _, err := syscall.Write(out, []byte("\x1b[?2508$p\x1b[c")); err != nil {
		return false
	}

	var records []inputRecord
	var text strings.Builder
	deadline := time.Now().Add(semanticsQueryTimeout)
	for !deviceAttributesRegexp.MatchString(text.String()) {
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		if event, _ := windows.WaitForSingleObject(windows.Handle(in), uint32(left.Milliseconds())+1); event != windows.WAIT_OBJECT_0 {
			break
		}
		chunk := make([]inputRecord, 64)
		var count uint32
		if ok, _, _ := readConsoleInput.Call(uintptr(in), uintptr(unsafe.Pointer(&chunk[0])), uintptr(len(chunk)), uintptr(unsafe.Pointer(&count))); ok == 0 {
			break
		}
		for _, record := range chunk[:count] {
			records = append(records, record)
			if record.typed() {
				text.WriteByte(byte(min(record.char, 0x7f)))
			}
		}
	}

	replies := text.String()
	supported := false
	if match := semanticsRegexp.FindStringSubmatch(replies); match != nil {
		// 1 = set, 2 = reset
		supported = match[1] == "1" || match[1] == "2"
	}
	if rest := withoutReplies(records, replies); len(rest) > 0 {
		var count uint32
		writeConsoleInput.Call(uintptr(in), uintptr(unsafe.Pointer(&rest[0])), uintptr(len(rest)), uintptr(unsafe.Pointer(&count)))
	}
	return supported
})

// typed reports whether the record is for a character.
func (r inputRecord) typed() bool {
	return r.eventType == keyEvent && r.keyDown != 0 && r.char != 0
}

// withoutReplies returns the records other than those of the terminal's answers.
// The text has one byte for each record that is for a character.
func withoutReplies(records []inputRecord, text string) []inputRecord {
	answer := make([]bool, len(text))
	for _, reply := range [][]int{semanticsRegexp.FindStringIndex(text), deviceAttributesRegexp.FindStringIndex(text)} {
		if reply != nil {
			for i := reply[0]; i < reply[1]; i++ {
				answer[i] = true
			}
		}
	}
	var rest []inputRecord
	at := 0
	inAnswer := false
	for _, record := range records {
		if record.typed() {
			inAnswer = answer[at]
			at++
		} else if record.eventType == keyEvent && inAnswer {
			continue // The same key going up
		}
		if !record.typed() || !inAnswer {
			rest = append(rest, record)
		}
	}
	return rest
}
