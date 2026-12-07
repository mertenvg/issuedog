package state

import (
	"reflect"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
)

// A read marker records the App's reading of a plain-words comment in
// Read, with its command, only, rejected and the decoded line, the first
// marker naming a comment counting. It adds nothing to Keys, so the
// comment it names is still this round's input.
func TestDeriveRead(t *testing.T) {
	line := "/revise add tests, short ones"
	s := snap("", []github.Author{appBot, owner, appBot, owner, mallory, appBot},
		"<!-- issuedog:transition from=intake to=clarifying cmd=10 -->",
		"Send it back: add tests, short ones.",
		"<!-- issuedog:read comment=2 as=revise only=true rejected=true line="+github.EncodeValue(line)+" -->"+
			"<!-- issuedog:read comment=2 as=none -->"+
			"<!-- issuedog:read comment=4 as=ambiguous run=r9 cmd=4 -->"+
			"<!-- issuedog:read comment=x as=none --><!-- issuedog:read comment=0 as=none -->",
		"Maybe hold it, or approve it.",
		"<!-- issuedog:read comment=5 as=none -->",
		"<!-- issuedog:read comment=6 as=priority line=%ZZ -->")
	is := Derive(s, slug, clean)
	want := map[int64]Reading{
		2: {As: "revise", Only: true, Rejected: true, Line: line},
		4: {As: ReadAmbiguous},
		6: {As: "priority"}, // a line that doesn't decode is none
	}
	if !reflect.DeepEqual(is.Read, want) {
		t.Errorf("Read = %+v, want %+v (mallory's marker counts for nothing)", is.Read, want)
	}
	if wantKeys := map[Key]bool{CmdKey(10): true}; !reflect.DeepEqual(is.Keys, wantKeys) {
		t.Errorf("keys = %v, want %v: a read marker keys nothing", is.Keys, wantKeys)
	}
	var in []int64
	for _, c := range is.Inputs(s, func(c github.Comment) bool { return c.Author == owner }) {
		in = append(in, c.ID)
	}
	if want := []int64{2, 4}; !reflect.DeepEqual(in, want) {
		t.Errorf("Inputs = %v, want %v: a reading doesn't take a comment out of the round", in, want)
	}
}
