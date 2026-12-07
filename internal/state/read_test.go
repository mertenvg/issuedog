package state

import (
	"reflect"
	"testing"

	"github.com/mertenvg/issuedog/internal/github"
)

// A read marker records the App's reading of a plain-words comment in
// Read, with its command, only, rejected and the decoded line, the first
// marker naming a comment counting. It adds nothing to Keys, but a
// reading that found a comment only a command, or ambiguous, takes it
// out of the round's input (ReadNoInput).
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
	if in != nil {
		t.Errorf("Inputs = %v, want none: 2 is only the request, and 4 ambiguous", in)
	}
}

// A reading that found a comment only a command, or ambiguous, takes it out
// of the round's input, but not the notes of the request that sent the
// spec back. One that found more than the command, or none, keeps it.
func TestInputsReading(t *testing.T) {
	enc := github.EncodeValue
	s := snap("", []github.Author{owner, appBot, appBot, owner, owner, owner, owner},
		"Too long.",
		"<!-- issuedog:transition from=spec-review to=clarifying cmd=1 seen=1 -->",
		"<!-- issuedog:read comment=1 as=revise only=true line="+enc("/revise")+" -->"+
			"<!-- issuedog:read comment=4 as=model line="+enc("/model sonnet")+" -->"+
			"<!-- issuedog:read comment=5 as=model only=true line="+enc("/model sonnet")+" -->"+
			"<!-- issuedog:read comment=6 as=ambiguous -->"+
			"<!-- issuedog:read comment=7 as=none -->",
		"Use sonnet, and keep it short.",
		"Make it sonnet.",
		"Hold it, or resume it.",
		"Thanks.")
	is := Derive(s, slug, clean)
	var in []int64
	for _, c := range is.Inputs(s, func(c github.Comment) bool { return c.Author == owner }) {
		in = append(in, c.ID)
	}
	if want := []int64{1, 4, 7}; !reflect.DeepEqual(in, want) {
		t.Errorf("Inputs = %v, want %v: the notes, the comment that says more, and the plain one", in, want)
	}
	for id, want := range map[int64]bool{1: true, 4: false, 5: true, 6: true, 7: false, 2: false} {
		if got := is.ReadNoInput(id); got != want {
			t.Errorf("ReadNoInput(%d) = %v, want %v", id, got, want)
		}
	}
}
