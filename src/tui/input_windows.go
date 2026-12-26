package tui

import (
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

const keyEvent = 1

// Bits of inputRecord.controlKeys
const (
	rightCtrlPressed = 0x0004
	leftCtrlPressed  = 0x0008
)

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
	kernel32              = windows.NewLazySystemDLL("kernel32.dll")
	readConsoleInput      = kernel32.NewProc("ReadConsoleInputW")
	writeConsoleInput     = kernel32.NewProc("WriteConsoleInputW")
	numberOfConsoleInputs = kernel32.NewProc("GetNumberOfConsoleInputEvents")
)

// readRecords returns the records that are waiting in the console's input,
// without waiting for more. Unlike reading the console as a file, it does not
// depend on the console's modes.
func readRecords(in windows.Handle) []inputRecord {
	var count uint32
	if ok, _, _ := numberOfConsoleInputs.Call(uintptr(in), uintptr(unsafe.Pointer(&count))); ok == 0 || count == 0 {
		return nil
	}
	records := make([]inputRecord, min(count, 256))
	if ok, _, _ := readConsoleInput.Call(uintptr(in), uintptr(unsafe.Pointer(&records[0])), uintptr(len(records)), uintptr(unsafe.Pointer(&count))); ok == 0 {
		return nil
	}
	return records[:count]
}

// recordDecoder turns records into the bytes that reading the console as a file
// would give. With ENABLE_VIRTUAL_TERMINAL_INPUT, the console has already made
// escape sequences of the special keys, with a record for each character.
type recordDecoder struct {
	surrogate rune // The first half of a character that takes two records
}

func (d *recordDecoder) decode(records []inputRecord) []byte {
	var out []byte
	for _, record := range records {
		char, ok := record.input()
		if !ok {
			continue
		}
		if utf16.IsSurrogate(char) {
			if d.surrogate == 0 {
				d.surrogate = char
				continue
			}
			char = utf16.DecodeRune(d.surrogate, char)
		}
		d.surrogate = 0
		for range max(record.repeatCount, 1) {
			out = utf8.AppendRune(out, char)
		}
	}
	return out
}

// input returns the UTF-16 code unit that the record is for, if any.
func (r inputRecord) input() (rune, bool) {
	if r.eventType != keyEvent {
		return 0, false
	}
	if r.keyDown == 0 {
		// ALT going up has the character that was typed as a number
		return rune(r.char), r.keyCode == windows.VK_MENU && r.char != 0
	}
	if r.char != 0 {
		return rune(r.char), true
	}
	// CTRL-SPACE and CTRL-@ are for the character 0
	ctrl := r.controlKeys&(leftCtrlPressed|rightCtrlPressed) != 0
	return 0, ctrl && (r.keyCode == 0 || r.keyCode == windows.VK_SPACE || r.keyCode == '2')
}
