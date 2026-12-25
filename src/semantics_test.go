package fzf

import (
	"reflect"
	"strings"
	"testing"

	"github.com/junegunn/fzf/src/tui"
	"github.com/junegunn/fzf/src/util"
	osc508 "github.com/osc508/go"
)

// A renderer with a screen of a fixed size.
type semanticTestRenderer struct {
	tui.Renderer
}

func (semanticTestRenderer) MaxX() int { return 80 }
func (semanticTestRenderer) MaxY() int { return 24 }

// A terminal that has drawn the second and third of four items.
func semanticTestTerminal(multi int) *Terminal {
	texts := []string{"one", "\ttwo  2", "three", "four"}
	results := make([]Result, len(texts))
	for i, text := range texts {
		results[i] = Result{item: &Item{text: util.ToChars([]byte(text))}}
		results[i].item.text.Index = int32(i)
	}
	merger := NewMerger(nil, [][]Result{results}, false, false, revision{}, 0, 3)
	t := &Terminal{
		tui: semanticTestRenderer{},
		listState: listState{
			merger:       merger,
			resultMerger: merger,
			selected:     make(map[int32]selectedItem),
			cy:           2,
			offset:       1,
		},
		count:         10,
		multi:         multi,
		promptString:  "\x1b[31mFiles\x1b[m> ",
		input:         []rune("né"),
		cx:            2,
		headerVisible: true,
		header0:       []string{"\x1b[1mPick  one\x1b[m", ""},
		fullscreen:    true,
		inputWindow:   &tui.LightWindow{},
		keymap:        map[tui.Event][]*action{tui.DoubleClick.AsEvent(): toActions(actAccept)},
	}
	t.headerWindow = t.inputWindow
	t.headerBorderShape = tui.BorderRounded
	t.lastList = t.listState
	t.prevLines = []itemLine{
		{valid: true, firstLine: 0, result: results[1]},
		{valid: true, firstLine: 1, result: results[2], current: true},
		{valid: true, firstLine: 1, result: results[2], current: true},
		{valid: true, firstLine: 3, empty: true},
	}
	return t
}

func buildSemantics(t *Terminal) (*semantics, map[string]*osc508.Element, osc508.Tree) {
	builder := semanticTreeBuilder{t: t, handlers: make(map[string]semanticHandler)}
	tree := builder.build()
	elements := make(map[string]*osc508.Element)
	var walk func(*osc508.Element)
	walk = func(element *osc508.Element) {
		elements[element.Key] = element
		for _, child := range element.Children {
			walk(child)
		}
	}
	walk(tree.Root)
	return &semantics{t: t, handlers: builder.handlers}, elements, tree
}

func TestSemanticTree(t *testing.T) {
	term := semanticTestTerminal(0)
	_, elements, tree := buildSemantics(term)

	query := elements["query"]
	if query.Label != "Files" || query.Value != "né" || query.Selection.Focus != 2 {
		t.Errorf("query: %+v", query)
	}
	if status := elements["status"]; status.Label != "4 of 10 results" || status.Live != "" {
		t.Errorf("status: %+v", status)
	}
	if header := elements["header:0"]; header == nil || header.Label != "Pick one" || elements["header:1"] != nil {
		t.Errorf("header: %+v", header)
	}
	options := elements["list"].Children
	if len(options) != 2 {
		t.Fatalf("%d options", len(options))
	}
	if two := options[0]; two.Label != "two 2" || two.Pos != 2 || two.Size != 4 || two.Selected != osc508.False {
		t.Errorf("option: %+v", two)
	}
	if three := options[1]; three.Pos != 3 || three.Selected != osc508.True || query.ActiveDescendant != three.Key || tree.Focus != query.Key {
		t.Errorf("option: %+v, focus %q, active %q", three, tree.Focus, query.ActiveDescendant)
	}

	// The focus follows the user to the item, and back to the query
	for _, step := range []struct {
		action        actionType
		edited, moved bool
		focus         string
	}{
		{actUp, false, true, options[1].Key},
		{actTogglePreview, false, false, options[1].Key},
		{actChar, true, false, query.Key},
		{actDown, false, false, options[1].Key}, // at the end of the list
		{actBackwardChar, false, false, query.Key},
		{actToggleDown, false, true, options[1].Key},
		{actBackwardDeleteChar, true, false, query.Key},
	} {
		term.followFocus(step.action, step.edited, step.moved)
		if _, _, tree := buildSemantics(term); tree.Focus != step.focus {
			t.Errorf("focus %q after action %v", tree.Focus, step.action)
		}
	}

	// Without a query to type in, the focus is on the item
	term.inputless = true
	_, elements, tree = buildSemantics(term)
	if elements["query"] != nil || tree.Focus != options[1].Key {
		t.Errorf("focus %q without a query", tree.Focus)
	}
	term.inputless = false

	term.reading = true
	_, elements, _ = buildSemantics(term)
	if status := elements["status"]; status.Live != osc508.LiveOff || !strings.HasSuffix(status.Label, "loading") {
		t.Errorf("status: %+v", status)
	}
}

func TestSemanticTreeWithoutMatch(t *testing.T) {
	term := semanticTestTerminal(0)
	term.merger = EmptyMerger(revision{})
	term.resultMerger = term.merger
	term.lastList = term.listState
	for i := range term.prevLines {
		term.prevLines[i] = itemLine{valid: true, firstLine: i, empty: true}
	}
	_, elements, tree := buildSemantics(term)
	if active := elements["query"].ActiveDescendant; active != "" {
		t.Errorf("active %q without a match", active)
	}
	if tree.Focus != "query" || elements["status"].Label != "0 of 10 results" {
		t.Errorf("focus %q, status %q", tree.Focus, elements["status"].Label)
	}
}

func TestSemanticActions(t *testing.T) {
	term := semanticTestTerminal(maxMulti)
	term.selected[1] = selectedItem{}
	term.prevLines[0].selected = true
	s, elements, _ := buildSemantics(term)
	options := elements["list"].Children
	if options[0].Selected != osc508.True || options[1].Selected != osc508.False {
		t.Error("selected should mean marked with --multi")
	}
	if label := elements["status"].Label; label != "4 of 10 results, 1 selected" {
		t.Errorf("status %q", label)
	}

	check := func(a osc508.Action, want ...*action) {
		t.Helper()
		if got := s.actionsFor(a); !reflect.DeepEqual(got, want) {
			t.Errorf("%+v: got %v, want %v", a, got, want)
		}
	}
	key := options[0].Key
	check(osc508.Action{Key: key, Name: osc508.ActionFocus}, &action{t: actPosition, a: "2"})
	check(osc508.Action{Key: key, Name: osc508.ActionClick}, &action{t: actPosition, a: "2"}, &action{t: actAccept})
	check(osc508.Action{Key: key, Name: osc508.ActionCustom, CustomID: semanticToggle}, &action{t: actPosition, a: "2"}, &action{t: actToggle})
	check(osc508.Action{Key: "query", Name: osc508.ActionSetValue, Value: "a\nb"}, &action{t: actChangeQuery, a: "a b"})
	check(osc508.Action{Key: "gone", Name: osc508.ActionClick})

	s.actionsFor(osc508.Action{Key: "query", Name: osc508.ActionSetSelection, Selection: osc508.Selection{Anchor: 9, Focus: 1}})
	if term.cx != 1 {
		t.Errorf("cursor at %d", term.cx)
	}

	// The list was reloaded since
	term.revision.major++
	check(osc508.Action{Key: key, Name: osc508.ActionClick})
}
