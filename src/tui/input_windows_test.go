package tui

import (
	"testing"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

func TestRecordDecoder(t *testing.T) {
	press := func(text string) (records []inputRecord) {
		for _, char := range utf16.Encode([]rune(text)) {
			records = append(records,
				inputRecord{eventType: keyEvent, keyDown: 1, repeatCount: 1, char: char},
				inputRecord{eventType: keyEvent, repeatCount: 1, char: char})
		}
		return
	}
	check := func(name string, want string, records ...inputRecord) {
		t.Helper()
		var decoder recordDecoder
		// One at a time, since a character can be split over two reads
		var got []byte
		for _, record := range records {
			got = append(got, decoder.decode([]inputRecord{record})...)
		}
		if string(got) != want {
			t.Errorf("%s: %q, expected %q", name, got, want)
		}
	}
	check("text", "a\x1b[Aé漢😀b", press("a\x1b[Aé漢😀b")...)
	check("held key", "xxx", inputRecord{eventType: keyEvent, keyDown: 1, repeatCount: 3, char: 'x'})
	check("modifier", "", inputRecord{eventType: keyEvent, keyDown: 1, repeatCount: 1, keyCode: windows.VK_SHIFT})
	check("focus and mouse", "", inputRecord{eventType: 0x10, keyDown: 1}, inputRecord{eventType: 2, char: 'x'})
	check("ctrl-space", "\x00", inputRecord{eventType: keyEvent, keyDown: 1, repeatCount: 1, keyCode: windows.VK_SPACE, controlKeys: leftCtrlPressed})
	check("alt and a number", "é", inputRecord{eventType: keyEvent, keyCode: windows.VK_MENU, char: 'é'})
}
