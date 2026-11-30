package main

import (
	"reflect"
	"testing"
)

func TestGroupedListOrderAndSelection(t *testing.T) {
	m := &picker{location: scopeGlobal, width: 43, height: 19, rows: []session{
		{CWD: "/repo/main"}, {CWD: "/repo/payments"}, {CWD: "/worktree/main"}, {CWD: "/other/main"}, {CWD: "/repo/payments"},
	}, projects: map[string]projectRef{
		"/repo/main":     {"git:/primary/.git", "checkout-with-a-long-folder-name"},
		"/worktree/main": {"git:/primary/.git", "checkout-with-a-long-folder-name"},
		"/other/main":    {"git:/elsewhere/.git", "checkout-with-a-long-folder-name"},
	}}
	visualOrder := func() []int {
		g := pickerGeometry(m.width, m.height)
		var got []int
		for _, line := range m.listLines(g) {
			if line.session >= 0 {
				got = append(got, line.session)
			}
		}
		return got
	}
	if got := visualOrder(); !reflect.DeepEqual(got, []int{0, 2, 1, 4, 3}) {
		t.Fatalf("visual order: %v", got)
	}
	for _, expect := range []int{2, 1, 4, 3} {
		if !m.moveSelection(true) || m.cursor != expect {
			t.Fatalf("down: got %d, expected %d", m.cursor, expect)
		}
		g := pickerGeometry(m.width, m.height)
		lines := m.listLines(g)
		visible := lines[m.listTop:min(m.listTop+g.listHeight-2, len(lines))]
		found := false
		for _, line := range visible {
			found = found || line.session == expect
		}
		if !found {
			t.Fatalf("selected session %d is outside the viewport: %v", expect, visible)
		}
	}
	if m.moveSelection(true) || !m.moveSelection(false) || m.cursor != 4 {
		t.Fatal("wrong navigation at end of list")
	}
	// The current folder list is flat and retains its source order.
	m.location = scopeFolder
	if got := visualOrder(); !reflect.DeepEqual(got, []int{0, 1, 2, 3, 4}) {
		t.Fatalf("flat visual order: %v", got)
	}
}
