package web

import (
	"testing"

	"dashboard/internal/anki"
)

func TestDeckTree(t *testing.T) {
	view := ankiDecksView{Overview: anki.Overview{Decks: []anki.Deck{
		{Name: "A", Total: 1}, {Name: "A::B", Total: 2}, {Name: "A::B::C", Total: 3}, {Name: "D", Total: 4}, {Name: "X::Y", Total: 5},
	}}}
	tree := view.Tree()
	if len(tree) != 3 || tree[0].Name != "A" || tree[1].Name != "D" || tree[2].Name != "X::Y" {
		t.Fatalf("top level: %+v", tree)
	}
	if tree[0].Cards != 6 || len(tree[0].Children) != 1 || len(tree[0].Children[0].Children) != 1 || tree[0].Children[0].Children[0].Name != "A::B::C" {
		t.Fatalf("A's subtree: %+v", tree[0])
	}
}
