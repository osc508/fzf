package fzf

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/junegunn/fzf/src/tui"
	"github.com/junegunn/fzf/src/util"
	osc508 "github.com/osc508/go"
)

const (
	// How long to give a stop signal to arrive
	semanticsRestartDelay = 50 * time.Millisecond

	// Enough of a long line for a label
	maxSemanticRunes = 1024

	semanticToggle = 1 // Custom action

	semanticQueryKey = "query"
	semanticListKey  = "list"
)

// semanticsTerminal is what a renderer has to offer to carry semantics.
type semanticsTerminal interface {
	SupportsSemantics() bool
	SetInputHandler(func([]byte))
	SemanticsWriter() io.Writer
	BeginSemanticFrame()
	EndSemanticFrame()
	SettleSemantics()
}

// semantics describes the finder to the terminal as a tree of controls (OSC 508,
// the Semantic Tree Protocol), so that a screen reader can tell the query, the
// items and the preview from one another and from decoration.
//
// The tree is built after a frame is drawn, and only while something is reading
// it, which takes a terminal that supports the protocol and, say, a screen
// reader. All methods work on a nil receiver.
type semantics struct {
	t       *Terminal
	client  *osc508.Client
	tty     semanticsTerminal
	actions chan osc508.Action

	// What to do about the actions the last tree offered, by the key of the
	// element. Guarded by the mutex of the terminal.
	handlers map[string]semanticHandler

	// The terminal can be handed over while another goroutine takes it back
	mutex  sync.Mutex
	holds  int
	closed bool
}

// semanticHandler returns the fzf actions that a semantic action amounts to.
// Called with the terminal locked.
type semanticHandler func(osc508.Action) []*action

// newSemantics starts a session, or returns nil if the renderer or the terminal
// does not support it. Called once the renderer is initialized.
func newSemantics(t *Terminal) *semantics {
	tty, _ := t.tui.(semanticsTerminal)
	if tty == nil || !tty.SupportsSemantics() {
		return nil
	}

	s := &semantics{
		t:       t,
		tty:     tty,
		actions: make(chan osc508.Action, 16),
	}
	s.client = osc508.New(tty.SemanticsWriter(), osc508.Options{
		Name:        "fzf",
		TextActions: true,
		// The renderer has already asked, along with its other questions, so that
		// no answer is left for the shell when fzf exits right away
		SkipQuery: true,
		SkipDrain: true, // SettleSemantics does it
		OnDemand: func() {
			// Any frame publishes the tree. Not waiting for the render loop,
			// because it may be waiting for the input loop, which this runs on.
			go t.reqBox.Set(reqSemantics, nil)
		},
		OnAction: func(action osc508.Action) {
			select {
			case s.actions <- action:
			default: // fzf is busy, and would act on a list that has changed
			}
		},
	})
	tty.SetInputHandler(func(input []byte) { s.client.Feed(input) })
	s.client.Start()
	return s
}

// suspend ends the session before the terminal is handed to another program.
// Each call is paired with one to resume, in whichever order they arrive.
func (s *semantics) suspend() {
	if s == nil {
		return
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.holds++
	if s.holds == 1 && !s.closed {
		s.client.Suspend()
		s.tty.SettleSemantics()
	}
}

func (s *semantics) resume() {
	if s == nil {
		return
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.holds--
	if s.holds == 0 && !s.closed {
		s.client.Resume()
	}
}

// stop ends the session before fzf stops itself.
func (s *semantics) stop() {
	if s == nil {
		return
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if !s.closed {
		s.client.Suspend()
		s.tty.SettleSemantics()
	}
}

// restart starts a new session after fzf was stopped, whether or not it knew
// beforehand. The renderer can be set up again just before the process stops, so
// this waits a little, which then means until it continues.
func (s *semantics) restart() {
	if s == nil {
		return
	}
	time.AfterFunc(semanticsRestartDelay, func() {
		s.mutex.Lock()
		defer s.mutex.Unlock()
		if s.closed || s.holds > 0 {
			return
		}
		s.client.Suspend()
		s.client.Resume()
	})
}

func (s *semantics) close() {
	if s == nil {
		return
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	s.client.Close()
	if s.holds <= 0 {
		s.tty.SettleSemantics()
	}
}

// beginFrame sends the tree along with the frame that is about to be flushed.
// Called with the terminal locked.
func (s *semantics) beginFrame() {
	if s == nil || !s.client.Wanted() {
		return
	}
	builder := semanticTreeBuilder{t: s.t, handlers: make(map[string]semanticHandler), cursorRow: -1}
	tree := builder.build()
	s.handlers = builder.handlers
	s.tty.BeginSemanticFrame()
	// An error means that the tree is too large for the terminal, which then
	// keeps the last one. There is nowhere to report it.
	_ = s.client.Publish(tree)
}

// endFrame sends the tree if the frame had nothing to draw.
func (s *semantics) endFrame() {
	if s != nil {
		s.tty.EndSemanticFrame()
	}
}

// requests has the semantic actions that are waiting, for actionsFor.
func (s *semantics) requests() <-chan osc508.Action {
	if s == nil {
		return nil
	}
	return s.actions
}

// actionsFor translates a semantic action. Called with the terminal locked.
func (s *semantics) actionsFor(a osc508.Action) []*action {
	if handler, ok := s.handlers[a.Key]; ok {
		return handler(a)
	}
	return nil
}

// followFocus keeps track of whether the user is at the query or at an item,
// after each action, and returns true if that changed. Called with the terminal
// locked.
func (t *Terminal) followFocus(a actionType, edited bool, moved bool) bool {
	before := t.atItem
	switch a {
	case actBackwardChar, actBackwardWord, actBackwardSubWord, actBeginningOfLine,
		actForwardChar, actForwardWord, actForwardSubWord, actEndOfLine,
		actBackwardDeleteChar, actBackwardDeleteCharEof, actDeleteChar, actDeleteCharEof,
		actClearQuery, actCancel:
		// Also when there is nothing left to move over or to delete
		edited = true
	case actUp, actDown, actUpMatch, actDownMatch, actPageUp, actPageDown,
		actHalfPageUp, actHalfPageDown, actFirst, actLast, actPosition:
		// Also at the end of the list
		moved = true
	}
	if edited {
		t.atItem = false
	} else if moved {
		t.atItem = true
	}
	return t.atItem != before
}

// semanticTreeBuilder makes one tree.
type semanticTreeBuilder struct {
	t        *Terminal
	handlers map[string]semanticHandler
	focus    string
	// The current item, if it is on screen
	current string
	// The row of the query, where fzf leaves the cursor, or -1
	cursorRow int
}

func (b *semanticTreeBuilder) build() osc508.Tree {
	t := b.t
	root := &osc508.Element{Key: "fzf", Role: osc508.RoleGroup, Label: plainText(t.borderLabelOpts.label)}
	add := func(elements ...*osc508.Element) {
		for _, element := range elements {
			if element != nil {
				root.Children = append(root.Children, element)
			}
		}
	}

	// The same order in every layout, with the best match first, so that moving
	// forward through the tree always goes the same way
	query := b.query()
	add(query, b.status())
	add(b.header()...)
	add(b.list(), b.preview())
	add(b.footer()...)

	// The focus is where typing goes, or a screen reader would not echo it. When
	// the user goes to an item, the focus goes along until they are back at the
	// query, because VoiceOver only leaves an item when the focus does.
	if query != nil && !(t.atItem && len(b.current) > 0) {
		b.focus = query.Key
		query.ActiveDescendant = b.current
	} else {
		b.focus = b.current
	}

	tree := osc508.Tree{Root: root, Focus: b.focus}
	if !t.fullscreen && !t.zoomed {
		tree.Region = &osc508.Region{Rows: t.tui.MaxY()}
		// fzf leaves the cursor in the query, which is on top in some layouts
		if b.cursorRow >= 0 && b.cursorRow != t.tui.MaxY()-1 {
			row := b.cursorRow
			tree.Region.Cursor = &row
		}
	}
	root.Bounds = cells(0, 0, t.tui.MaxX(), t.tui.MaxY())
	return tree
}

// cells is a rectangle of the screen, or of fzf's part of it when it is not
// fullscreen, or nil if it is empty.
func cells(col, row, cols, rows int) *osc508.Bounds {
	if col < 0 || row < 0 || cols <= 0 || rows <= 0 {
		return nil
	}
	return &osc508.Bounds{Col: col, Row: row, Cols: cols, Rows: rows}
}

// lineBounds is where line y of a window is drawn, from the first line to the
// last, which can be above it.
func (b *semanticTreeBuilder) lineBounds(w tui.Window, first int, last int) *osc508.Bounds {
	t := b.t
	if w == nil || w.Height() <= 0 {
		return nil
	}
	var top, bottom int
	t.withWindow(w, func() {
		top, bottom = t.windowRow(first), t.windowRow(last)
	})
	if top > bottom {
		top, bottom = bottom, top
	}
	top, bottom = max(top, 0), min(bottom, w.Height()-1)
	return cells(w.Left(), w.Top()+top, w.Width(), bottom-top+1)
}

// windowBounds is all of a window.
func windowBounds(w tui.Window) *osc508.Bounds {
	if w == nil {
		return nil
	}
	return cells(w.Left(), w.Top(), w.Width(), w.Height())
}

// union is the smallest rectangle around all of the bounds that are not nil.
func union(bounds ...*osc508.Bounds) *osc508.Bounds {
	var out *osc508.Bounds
	for _, b := range bounds {
		if b == nil {
			continue
		}
		if out == nil {
			copied := *b
			out = &copied
			continue
		}
		right := max(out.Col+out.Cols, b.Col+b.Cols)
		bottom := max(out.Row+out.Rows, b.Row+b.Rows)
		out.Col, out.Row = min(out.Col, b.Col), min(out.Row, b.Row)
		out.Cols, out.Rows = right-out.Col, bottom-out.Row
	}
	return out
}

func (b *semanticTreeBuilder) on(element *osc508.Element, handler semanticHandler, actions ...osc508.ActionName) {
	element.Actions = actions
	b.handlers[element.Key] = handler
}

func semanticText(key string, text string) *osc508.Element {
	return &osc508.Element{Key: key, Role: osc508.RoleText, Label: text}
}

func (b *semanticTreeBuilder) query() *osc508.Element {
	t := b.t
	if t.inputless {
		return nil
	}

	// "Files> " is "Files", and "> " is no name at all
	label := strings.TrimRightFunc(plainText(firstLine(t.promptString)), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsSymbol(r) || r == ':'
	})
	if len(label) == 0 {
		label = plainText(t.inputLabelOpts.label)
	}
	if len(label) == 0 {
		label = "Search"
	}

	query := &osc508.Element{
		Key:         semanticQueryKey,
		Role:        osc508.RoleCombobox,
		Label:       label,
		Value:       string(t.input),
		Placeholder: t.ghost,
		Selection:   &osc508.Selection{Anchor: t.cx, Focus: t.cx},
		Expanded:    osc508.True,
		Controls:    []string{semanticListKey},
	}
	if t.inputWindow != nil {
		query.Bounds = b.lineBounds(t.inputWindow, 0, 0)
	} else {
		query.Bounds = b.lineBounds(t.window, 0, 0)
	}
	if query.Bounds != nil {
		b.cursorRow = query.Bounds.Row
	}
	b.on(query, func(a osc508.Action) []*action {
		if t.inputless {
			return nil
		}
		if a.Name == osc508.ActionSetSelection {
			t.cx = util.Constrain(a.Selection.Focus, 0, len(t.input))
			return toActions(actIgnore)
		}
		value := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, a.Value)
		return []*action{{t: actChangeQuery, a: value}}
	}, osc508.ActionSetValue, osc508.ActionSetSelection)
	return query
}

// status is the number of results. It is there even if the info line is hidden,
// because the list does not say it when there are none.
func (b *semanticTreeBuilder) status() *osc508.Element {
	t := b.t
	found := t.resultMerger.Length()
	total := max(found, t.count)
	var parts []string
	switch {
	case t.failed != nil && t.count == 0:
		parts = append(parts, "Command failed: "+*t.failed)
	case len(t.infoCommand) > 0 && t.infoStyle != infoHidden:
		parts = append(parts, plainText(t.infoOutput))
	case found == total && found == 1:
		parts = append(parts, "1 result")
	case found == total:
		parts = append(parts, fmt.Sprintf("%d results", found))
	default:
		parts = append(parts, fmt.Sprintf("%d of %d results", found, total))
	}
	if len(t.selected) > 0 {
		parts = append(parts, fmt.Sprintf("%d selected", len(t.selected)))
	}
	if t.trackBlocked || t.waitFeedback() {
		parts = append(parts, "waiting")
	}
	status := &osc508.Element{Key: "status", Role: osc508.RoleStatus}
	if t.reading || found == 0 && t.wait.searching {
		// The count goes up several times a second, for as long as there is
		// input. Only the final one is worth an announcement.
		parts = append(parts, "loading")
		status.Live = osc508.LiveOff
	}
	status.Label = strings.Join(parts, ", ")
	return status
}

func (b *semanticTreeBuilder) header() []*osc508.Element {
	t := b.t
	if !t.headerVisible {
		return nil
	}
	lines := make([]string, 0, len(t.header0)+len(t.header))
	for _, line := range t.header0 {
		lines = append(lines, plainText(line))
	}
	for i := range t.header {
		lines = append(lines, itemText(&t.header[i]))
	}
	return textLines("header", lines)
}

func (b *semanticTreeBuilder) footer() []*osc508.Element {
	lines := make([]string, len(b.t.footer))
	for i, line := range b.t.footer {
		lines[i] = plainText(line)
	}
	return textLines("footer", lines)
}

func textLines(key string, lines []string) []*osc508.Element {
	elements := make([]*osc508.Element, 0, len(lines))
	for i, line := range lines {
		if len(line) > 0 {
			elements = append(elements, semanticText(fmt.Sprintf("%s:%d", key, i), line))
		}
	}
	return elements
}

// list has the items that are on screen, each with its place among all of them.
func (b *semanticTreeBuilder) list() *osc508.Element {
	t := b.t
	label := plainText(t.listLabelOpts.label)
	if len(label) == 0 {
		label = "Results"
	}
	list := &osc508.Element{
		Key:             semanticListKey,
		Role:            osc508.RoleListbox,
		Label:           label,
		Busy:            t.reading || t.listHeld(),
		Multiselectable: t.multi > 0,
	}
	// What printList drew last. The current list may be held back.
	shown := t.lastList
	if shown.merger == nil {
		return list
	}
	size := shown.merger.Length()

	if size > 0 {
		b.on(list, func(a osc508.Action) []*action {
			page := max(1, t.maxItems()-1)
			if a.Name == osc508.ActionScrollUp {
				page = -page
			}
			return moveTo(util.Constrain(t.cy+page, 0, max(0, t.merger.Length()-1)))
		}, osc508.ActionScrollUp, osc508.ActionScrollDown)
	}

	position := shown.offset
	for line := t.promptLines() + t.visibleHeaderLinesInList(); line < len(t.prevLines); line++ {
		drawn := t.prevLines[line]
		if !drawn.valid || drawn.empty || drawn.other || drawn.firstLine != line || drawn.result.item == nil {
			continue
		}
		if position >= size {
			break
		}
		option := b.option(drawn, position, size)
		option.Bounds = b.lineBounds(t.window, line, line+max(drawn.numLines, 1)-1)
		list.Bounds = union(list.Bounds, option.Bounds)
		if drawn.current {
			b.current = option.Key
		}
		list.Children = append(list.Children, option)
		position++
	}
	return list
}

func (b *semanticTreeBuilder) option(drawn itemLine, position int, size int) *osc508.Element {
	t := b.t
	index := drawn.result.item.Index()
	major := t.revision.major
	option := &osc508.Element{
		Key:      fmt.Sprintf("item:%d:%d", major, index),
		Role:     osc508.RoleOption,
		Label:    itemText(drawn.result.item),
		Selected: osc508.StateOf(drawn.current),
		Pos:      position + 1,
		Size:     size,
	}
	if len(option.Label) == 0 {
		option.Label = "empty line"
	}
	if t.jumping != jumpDisabled {
		option.Description = strings.TrimSpace(drawn.label)
	} else if drawn.hidden {
		option.Description = "no match"
	}
	if t.multi > 0 {
		// The query already says which item is the current one
		option.Selected = osc508.StateOf(drawn.selected)
		option.CustomActions = []osc508.CustomAction{{ID: semanticToggle, Label: "Toggle selection"}}
	}
	b.on(option, func(a osc508.Action) []*action {
		// The list may have changed since the tree was made
		if t.revision.major != major || t.listHeld() {
			return nil
		}
		position := t.merger.FindIndex(index)
		if position < 0 || position >= t.merger.Length() {
			return nil
		}
		actions := moveTo(position)
		switch a.Name {
		case osc508.ActionClick:
			// Choosing an item with the mouse takes a double click
			return append(actions, t.keymap[tui.DoubleClick.AsEvent()]...)
		case osc508.ActionCustom:
			return append(actions, toActions(actToggle)...)
		}
		return actions
	}, osc508.ActionClick, osc508.ActionFocus)
	return option
}

func moveTo(position int) []*action {
	return []*action{{t: actPosition, a: strconv.Itoa(position + 1)}}
}

// preview has the lines of the preview window that are on screen, or about that
// many if some of them are wrapped.
func (b *semanticTreeBuilder) preview() *osc508.Element {
	t := b.t
	if !t.hasPreviewWindow() || t.pwindow.Height() <= 0 {
		return nil
	}
	label := plainText(t.previewLabelOpts.label)
	if len(label) == 0 {
		label = "Preview"
	}
	preview := &osc508.Element{
		Key:   "preview",
		Role:  osc508.RoleDocument,
		Label: label,
		Busy:  t.previewer.pending,
	}
	preview.Bounds = windowBounds(t.pwindow)

	lines := t.previewer.lines
	height := t.pwindow.Height()
	headerLines := t.activePreviewOpts.headerLines
	if headerLines >= min(len(lines), height) {
		headerLines = 0
	}
	first := util.Constrain(t.previewer.offset, headerLines, len(lines))
	last := min(first+height-headerLines, len(lines))
	add := func(from int, to int) {
		for i := from; i < to; i++ {
			_, line, _ := extractPassThroughs(lines[i])
			line = strings.TrimRight(stripAnsi(line), " \t\r\n")
			if len(strings.TrimSpace(line)) > 0 {
				preview.Children = append(preview.Children, semanticText(fmt.Sprintf("preview:%d", i), line))
			}
		}
	}
	add(0, headerLines)
	add(first, last)

	if t.previewer.scrollable {
		preview.Description = fmt.Sprintf("lines %d to %d of %d", first+1, last, len(lines))
		b.on(preview, func(a osc508.Action) []*action {
			if a.Name == osc508.ActionScrollUp {
				return toActions(actPreviewPageUp)
			}
			return toActions(actPreviewPageDown)
		}, osc508.ActionScrollUp, osc508.ActionScrollDown)
	}
	return preview
}

func stripAnsi(text string) string {
	stripped, _, _ := extractColor(text, nil, nil)
	return stripped
}

// plainText is text without colors and the spaces that position it.
func plainText(text string) string {
	return strings.Join(strings.Fields(stripAnsi(text)), " ")
}

// itemText is an item as the list shows it, without what does not fit a label.
func itemText(item *Item) string {
	length := min(item.text.Length(), maxSemanticRunes)
	runes := make([]rune, length)
	for i := range runes {
		runes[i] = item.text.Get(i)
	}
	return strings.Join(strings.Fields(string(runes)), " ")
}
