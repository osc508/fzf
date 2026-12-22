package tui

import (
	"bytes"
	"io"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// What describing the interface to the terminal with OSC 508 takes besides
// drawing it: whether the terminal supports it, a way to send sequences along
// with a frame, and a look at the input for the terminal's messages. The parser
// already drops the messages themselves, like any sequence it does not know.

// How long to wait for the terminal to answer what was sent before
const settleTimeout = time.Second // spec §6.6

type semanticsIO struct {
	supported bool
	onInput   atomic.Pointer[func([]byte)]

	// Guarded by outMutex
	inFrame bool
	frame   strings.Builder

	// Held while reading the input
	reading sync.Mutex
	settler atomic.Pointer[settler]
}

// received is called with everything that is read from the terminal.
func (s *semanticsIO) received(input ...byte) {
	if onInput := s.onInput.Load(); onInput != nil {
		(*onInput)(input)
	}
	if settler := s.settler.Load(); settler != nil {
		settler.received(input)
	}
}

// takeFrame returns what was written since BeginSemanticFrame. The caller holds
// outMutex.
func (s *semanticsIO) takeFrame() string {
	sequences := s.frame.String()
	s.frame.Reset()
	s.inFrame = false
	return sequences
}

// SupportsSemantics reports whether the terminal has said that it supports
// OSC 508. Known after Init.
func (r *LightRenderer) SupportsSemantics() bool {
	return r.semantics.supported
}

// SetInputHandler sets a function that sees everything the terminal sends. It is
// called by the input loop, so it must not block, nor keep the slice.
func (r *LightRenderer) SetInputHandler(onInput func([]byte)) {
	r.semantics.onInput.Store(&onInput)
}

type semanticsWriter struct {
	r *LightRenderer
}

func (w semanticsWriter) Write(sequence []byte) (int, error) {
	w.r.outMutex.Lock()
	defer w.r.outMutex.Unlock()
	if w.r.semantics.inFrame {
		return w.r.semantics.frame.Write(sequence)
	}
	return w.r.ttyout.Write(sequence)
}

// SemanticsWriter returns a writer for OSC 508 sequences. Each write stays in
// one piece.
func (r *LightRenderer) SemanticsWriter() io.Writer {
	return semanticsWriter{r}
}

// BeginSemanticFrame holds back what is written to SemanticsWriter until the
// next frame is out, so that the terminal gets the two together.
func (r *LightRenderer) BeginSemanticFrame() {
	r.outMutex.Lock()
	r.semantics.inFrame = true
	r.outMutex.Unlock()
}

// EndSemanticFrame sends what was held back if there was nothing to draw.
func (r *LightRenderer) EndSemanticFrame() {
	r.outMutex.Lock()
	defer r.outMutex.Unlock()
	if sequences := r.semantics.takeFrame(); len(sequences) > 0 {
		io.WriteString(r.ttyout, sequences)
	}
}

// deviceAttributesRegexp matches the terminal's answer to Primary Device
// Attributes, which ends a drain (spec §6.6): the terminal answers in order, so
// everything it sent before is in by then.
var deviceAttributesRegexp = regexp.MustCompile("\x1b\\[\\?[0-9;]*c")

// settler looks for the answer to Primary Device Attributes in the input.
type settler struct {
	mutex sync.Mutex
	tail  []byte
	done  chan struct{}
}

func (s *settler) isDone() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *settler) received(input []byte) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.isDone() {
		return
	}
	s.tail = append(s.tail, input...)
	if deviceAttributesRegexp.Match(s.tail) {
		close(s.done)
		return
	}
	if start := bytes.LastIndexByte(s.tail, Esc.Byte()); start >= 0 {
		s.tail = s.tail[start:]
	} else {
		s.tail = s.tail[:0]
	}
}

// incompleteTextAction reports whether the buffer ends in an OSC 508 sequence
// that has not been terminated yet. Unlike for the other strings, there is no
// doubt that it is one: nobody types ALT-] and then 508 in an instant.
func incompleteTextAction(buffer []byte) bool {
	start := bytes.LastIndexByte(buffer, Esc.Byte())
	if start > 0 && start == len(buffer)-1 {
		// Perhaps the first half of the terminator
		start = bytes.LastIndexByte(buffer[:start], Esc.Byte())
	}
	return start >= 0 && bytes.HasPrefix(buffer[start:], []byte("\x1b]508;")) && stringEnd(buffer[start:]) == 0
}
