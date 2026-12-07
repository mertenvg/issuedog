package state

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/mertenvg/issuedog/internal/github"
)

// BodyID stands for the issue body where dirty takes a comment ID.
const BodyID int64 = 0

// Key is an idempotency key (SPEC §5.2): marker field Field, one
// of "cmd", "run" or "event", with value ID.
type Key struct{ Field, ID string }

// CmdKey is the key of a command comment.
func CmdKey(commentID int64) Key { return Key{"cmd", strconv.FormatInt(commentID, 10)} }

// ReactionKey is the key of a reaction command: cmd=r<reaction id>.
func ReactionKey(reactionID int64) Key { return Key{"cmd", "r" + strconv.FormatInt(reactionID, 10)} }

// Comment returns the comment ID a cmd key names, or false for any other key.
func (k Key) Comment() (int64, bool) {
	if k.Field != "cmd" {
		return 0, false
	}
	id, err := strconv.ParseInt(k.ID, 10, 64)
	return id, err == nil && id > 0
}

// Issue is an issue's state, derived from the markers in its snapshot.
type Issue struct {
	// Stage is the latest transition marker's to=, or Intake if there is none.
	Stage Stage
	// Markers are every marker that counts, the body's first, then by comment.
	Markers []github.Marker
	// MarkerComments holds, at each index of Markers, the ID of the comment
	// that holds that marker, or BodyID, so a prefix of Markers keeps its
	// IDs. It's set by Derive alone: see MarkerComment.
	MarkerComments []int64
	// Keys are the cmd, run and event IDs the markers name, but for read
	// markers, which name none (Read).
	Keys map[Key]bool
	// Errors are the state errors posted (SPEC §5.3), by kind and key, each
	// with the ID of the earliest comment that carries it, or BodyID. An ack
	// reply isn't one: it's in Acks.
	Errors map[ErrorKey]int64
	// Acks are the acknowledged state errors, by kind and key. An ack reply
	// names the error's kind (SPEC §5). One from before it did has an
	// empty Kind and covers its key for every kind: see Acked.
	Acks map[ErrorKey]bool
	// Item is what Derive knows of the class. Its Human is Origin.Human: a
	// human task's origin marker carries human=1 (SPEC §5).
	Item Item
	// Round is the latest transition's RoundBound: comments with a higher
	// ID are this round's input. 0 if there is no transition.
	Round int64
	// TransitionComment is the ID of the comment holding the latest
	// transition marker, the one that sets Stage. It's 0 if there's none or
	// it's in the body, which comes before every comment, so an error whose
	// comment ID is higher was posted after that transition.
	TransitionComment int64
	// Triage is the latest triage marker in a comment, or none.
	Triage TriageVerdict
	// HeldStack is what holds the issue while Stage is Held, else the zero
	// HeldStack.
	HeldStack HeldStack
	// Origin is the plan item, the verify's follow-up candidate, or the
	// failure on a story branch, the App filed the issue from, from the
	// origin marker in its body or else in the newest clean App comment
	// that has one, or the zero Origin with none (originOf).
	Origin Origin
	// Read are the App's readings of trusted plain-words comments, by the
	// comment each read marker names, the first marker naming one counting
	// (readingOf, SPEC §5, §9.2). Read markers add nothing to Keys, so an
	// answer or the notes a reading names keep their meaning.
	Read map[int64]Reading
}

// Reading is a read marker (SPEC §5, §9.2): read comment=<id> as=<command
// name|none|ambiguous>, with only=true when the comment was only the
// request, rejected=true when the request was rejected, and line=, the
// command line it was read as, as github.EncodeValue writes it.
type Reading struct {
	// As is the command the comment was read as, by name, or ReadNone or
	// ReadAmbiguous.
	As string
	// Only is true when the comment was only the request, from only=true.
	Only bool
	// Rejected is true when the request was rejected, from rejected=true.
	Rejected bool
	// Line is the command line it was read as, decoded, or "" for none or
	// one that doesn't decode.
	Line string
}

// The as= values of a read marker that name no command.
const (
	ReadNone      = "none"
	ReadAmbiguous = "ambiguous"
)

// readingOf returns the comment that m, a read marker, names, and its
// Reading, or false for any other marker, or one whose comment= isn't an
// ID above 0.
func readingOf(m github.Marker) (int64, Reading, bool) {
	id, err := strconv.ParseInt(m.Fields["comment"], 10, 64)
	if m.Kind != "read" || err != nil || id <= 0 {
		return 0, Reading{}, false
	}
	line, err := github.DecodeValue(m.Fields["line"])
	if err != nil {
		line = ""
	}
	return id, Reading{As: m.Fields["as"], Only: m.Fields["only"] == "true", Rejected: m.Fields["rejected"] == "true", Line: line}, true
}

// ReadNoInput reports whether the reading of comment id (Read) found it
// only a command's request, or ambiguous (SPEC §9.2, Plain words), so it's
// no answer and no revision request.
func (is Issue) ReadNoInput(id int64) bool {
	r, ok := is.Read[id]
	return ok && (r.Only || r.As == ReadAmbiguous)
}

// Origin is an issue's origin marker (SPEC §16, "Created issues"): the
// plan item the App filed it from, as origin plan=#N rev=R item=ID, for a
// follow-up, the verify that found it, as origin verify=#N run=ID
// item=F<k> (SPEC §5, §10.2), or for a failure on a story branch, the
// story and its failing tip, as origin story=#N tip=<SHA> (SPEC §5, Story
// branch failures; §7.5). It's the one place the marker is read, and what
// every later reader builds on (SPEC §5):
//   - the digest's plan order (SPEC §9.4), which lists the stories one plan
//     filed together, in the plan's item order (waitRank);
//   - matching created children to their plan items (SPEC §5.2), and
//     Item.Human, from a human task's human=1 (SPEC §9.3, Human);
//   - the class: Item.FromPlan is true exactly when it names a plan
//     (#290), and Item.FollowUp exactly when it names a verify, which
//     makes the issue a task the daemon filed, as a plan's is (SPEC §7.2),
//     and Item.FromFailure exactly when it names a story and a tip, which
//     makes it a bug or a human task the daemon filed (SPEC §7.2, §7.5).
//
// Derive reads it where SPEC §5 has it, "in the body … or reposted in a
// comment once that body is dirty" (#290):
//   - the body's first whole marker, under the same rules as every other
//     marker there: the App's, in a body that isn't dirty and that nobody
//     but the App edited last;
//   - else, the newest clean App comment's: one that isn't dirty, so
//     nobody but the App edited it. That holds whoever wrote or edited the
//     body, so it covers a body someone else edited, whose marker the
//     daemon reposts in a comment (SPEC §6.4, #291), and an adopted issue,
//     whose body a person wrote and whose App comment carries the marker.
//     A revision's move comment carries it too, for an adopted child or one
//     whose clean App comment carries an older one (#366), and so does the
//     daemon's repost of an adopted child's rewritten body's marker, once
//     its move comment is edited or deleted (SPEC §6.4, #374).
//
// So a marker someone else wrote, in the body or a comment, gives none,
// and the body's marker wins while it's read. Of several clean App
// comments with a whole marker, the newest counts.
//
// Plan is above 0 for a plan's item, Verify for a follow-up, and Story for
// a story branch's failure: the zero Origin is none, so callers check Any,
// or Plan for a plan's item alone. A follow-up's Plan is 0, and so is a
// failure's, so the plan order and the matching of a plan's children leave
// them alone. Fields the marker has besides plan, rev, item, human and a
// human task's check fields, a follow-up's verify, run and item, or a
// failure's story, tip, main and human, aren't kept here, and don't stop
// it from being read.
type Origin struct {
	// Plan is the number of the issue whose plan the item is from, from
	// plan=#N.
	Plan int
	// Verify is the number of the issue whose verify found a follow-up,
	// from verify=#N (SPEC §5, Follow-ups). It's 0 for a plan's item.
	Verify int
	// Run is the verifier run that found a follow-up, from run=. It's
	// empty for a plan's item.
	Run string
	// Rev is the plan revision the item was filed from, from rev=. A kept
	// item keeps the rev it was filed at after a re-plan (SPEC §16).
	Rev int
	// Item is the item's ID in the plan, such as S2 or T4, from item=, or
	// a follow-up's place in its passing verdict, such as F1.
	Item string
	// Comment is the ID of the comment that holds the marker, or BodyID
	// for the body.
	Comment int64
	// Human is true for a human task (SPEC §9.3), from human=1, which the
	// App writes on a human task's marker when it creates it from a plan
	// (SPEC §5.2), or files it for a story branch that fails rule 2 (SPEC
	// §7.5). Any other value of human, or none, is false.
	Human bool
	// Check is a human task's "Done when" check, from the marker's check,
	// value and contains (CheckFields, SPEC §5), or the zero Check
	// for a plain-text one, and the CheckUnreadable Check for fields that
	// don't record a whole check (checkOf). A story branch failure's human
	// task has the tip check, of Tip, whatever check fields it has. It's
	// read with the rest of the marker, so wherever Origin is read from, it
	// is too.
	Check Check
	// Story is the story whose branch failed, from story=#N, above 0, on an
	// issue the App filed for a failure on a story branch (SPEC §5, Story
	// branch failures). It's 0 for a plan's item and a follow-up.
	Story int
	// Tip is the story branch's failing tip, a full SHA, from tip=. It's
	// empty unless Story is above 0.
	Tip string
	// Main is the main commit that didn't merge into Tip, a full SHA, from
	// main=, on a conflict bug (SPEC §7.5, A conflict). It's empty on any
	// other failure's issue, and unless Story is above 0.
	Main string
}

// originOf returns the Origin that marker m, read in comment id (or
// BodyID), records, or false if it isn't a whole one: an origin marker
// with plan=#N and rev=R, each above 0, and a non-empty item, or else a
// follow-up's whole one (FollowUpOf), or else a story branch failure's
// (FailureOf). A plan's human and check fields are read too, and its other
// fields ignored. A follow-up is never a human task, so its human and
// check fields are ignored, as are its others. A failure's human field is
// read, and its check is the one checkOf gives a failure's: the tip check
// on its human task, whatever its check fields say.
func originOf(m github.Marker, id int64) (Origin, bool) {
	num, hash := strings.CutPrefix(m.Fields["plan"], "#")
	plan, perr := strconv.Atoi(num)
	rev, rerr := strconv.Atoi(m.Fields["rev"])
	item := m.Fields["item"]
	if m.Kind != "origin" || !hash || perr != nil || plan <= 0 || rerr != nil || rev <= 0 || item == "" {
		if verify, run, item, ok := FollowUpOf(m); ok {
			return Origin{Verify: verify, Run: run, Item: item, Comment: id}, true
		}
		if story, tip, main, ok := FailureOf(m); ok {
			o := Origin{Story: story, Tip: tip, Main: main, Comment: id, Human: m.Fields["human"] == "1"}
			o.Check = checkOf(o, m.Fields)
			return o, true
		}
		return Origin{}, false
	}
	o := Origin{Plan: plan, Rev: rev, Item: item, Comment: id, Human: m.Fields["human"] == "1"}
	o.Check = checkOf(o, m.Fields)
	return o, true
}

// Any reports whether o is an origin at all: a plan's item's, with Plan
// above 0, a follow-up's, with Verify above 0, or a story branch
// failure's, with Story above 0.
func (o Origin) Any() bool { return o.Plan != 0 || o.Verify != 0 || o.Story != 0 }

// followUpItemRE is a follow-up candidate's place in its passing verdict.
var followUpItemRE = regexp.MustCompile(`^F[1-9][0-9]*$`)

// FollowUpOf returns what m, a follow-up's origin marker, names (SPEC §5,
// §10.2): the issue verified, from verify=#N, above 0, the verifier run, from
// a non-empty run=, and the candidate's place in its passing verdict, from
// item=, such as F1. It's false for anything else, a plan's origin among
// them. Like OriginOf, it doesn't check who wrote m: the caller reads it
// through github.TrustedMarkers. Derive reads it where it reads a plan's
// (originOf), into Origin's Verify, Run and Item, and the issue is then a
// follow-up (Item.FollowUp).
func FollowUpOf(m github.Marker) (verify int, run, item string, ok bool) {
	num, hash := strings.CutPrefix(m.Fields["verify"], "#")
	n, err := strconv.Atoi(num)
	run, item = m.Fields["run"], m.Fields["item"]
	if m.Kind != "origin" || !hash || err != nil || n <= 0 || run == "" || !followUpItemRE.MatchString(item) {
		return 0, "", "", false
	}
	return n, run, item, true
}

// fullSHARE is a full commit SHA, SHA-1 or SHA-256, in lower case, as git
// writes one.
var fullSHARE = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// FailureOf returns what m, the origin marker of an issue the App filed
// for a failure on a story branch, names (SPEC §5, Story branch failures;
// §7.5): the story, from story=#N, above 0, its branch's failing tip, from
// tip=, a full SHA, and for a conflict bug, the main commit that didn't
// merge into that tip, from main=, a full SHA too, or "" with no main=.
// It's false for anything else, a plan's or a follow-up's origin among
// them, and for a main= that isn't a full SHA, which the App never writes.
// Its other fields, human=1 among them, don't stop it from being read.
// Like FollowUpOf, it doesn't check who wrote m: the caller reads it
// through github.TrustedMarkers, or knows it's the App's. Derive reads it
// where it reads a plan's (originOf), into Origin's Story, Tip and Main,
// and the issue is then a failure's (Item.FromFailure).
func FailureOf(m github.Marker) (story int, tip, main string, ok bool) {
	num, hash := strings.CutPrefix(m.Fields["story"], "#")
	n, err := strconv.Atoi(num)
	tip = m.Fields["tip"]
	main, hasMain := m.Fields["main"]
	if m.Kind != "origin" || !hash || err != nil || n <= 0 || !fullSHARE.MatchString(tip) || hasMain && !fullSHARE.MatchString(main) {
		return 0, "", "", false
	}
	return n, tip, main, true
}

// OriginMarker returns the origin marker Derive would read from text as a
// clean body of the App's: the first whole one (originOf), a plan's, a
// follow-up's or a story branch failure's, with every field it has, its
// values as written, so still percent-encoded. It's false if text has none.
// It doesn't check who wrote text: the caller knows it's the App's, as a
// version of the body the App wrote is (SPEC §6.4, #291).
func OriginMarker(text string) (github.Marker, bool) {
	for _, m := range github.ParseMarkers(text) {
		if _, ok := originOf(m, BodyID); ok {
			return m, true
		}
	}
	return github.Marker{}, false
}

// OriginOf returns the Origin that m records, as Derive reads it from a
// clean body of the App's, or false if m isn't a whole origin marker
// (originOf). Like OriginMarker, it doesn't check who wrote m: the caller
// knows it's the App's, as the marker of a version of the body the App
// wrote is (SPEC §5.2, §6.4).
func OriginOf(m github.Marker) (Origin, bool) {
	return originOf(m, BodyID)
}

// TriageVerdict is a triage marker (SPEC §5, §6.2): a decision on
// an issue with no stage label, by a triage run or a code owner's answer.
type TriageVerdict struct {
	// Verdict is "ask" for a flag, which waits for a code owner, or "leave"
	// for an issue left to people. It's empty if there's no marker.
	Verdict string
	// Recommend is a flag's recommendation, "handle" or "leave", which a
	// code owner's 👍 on it takes.
	Recommend string
	// Comment is the ID of the comment holding the marker.
	Comment int64
}

// FieldSeen is the marker field seen=<the newest comment ID read>, for
// what came before a write: on the transition that ends an interviewer run,
// the newest comment the run was given (SPEC §5, §9.2); on
// a move by /revise, a revision request or /approve, that comment; on an
// approval by 👍, and on a revision posted without a move, the newest
// comment the pass read; on a move into, within or out of held, the round
// bound from before the hold (HeldStack.Seen), so a hold doesn't end the
// round it came in. Only a comment above it is new input after it.
const FieldSeen = "seen"

// RoundBound returns the bound on input that marker m, in comment id, sets:
// comments with a higher ID are the next round's. A transition sets it, to
// its seen if it has one, or else to id, so on entering a stage only later
// comments count. Comment IDs only increase, so a comment posted during a
// run is above its seen. Other markers set none.
func RoundBound(m github.Marker, id int64) (int64, bool) {
	if to := Stage(m.Fields["to"]); m.Kind != "transition" || (!to.Open() && to != Closed) {
		return 0, false
	}
	if seen, err := strconv.ParseInt(m.Fields[FieldSeen], 10, 64); err == nil && seen > 0 {
		return seen, true
	}
	return id, true
}

// ErrorKey names a state error: its kind and key (SPEC §5.3).
type ErrorKey struct{ Kind, Key string }

// Reported reports whether the state error of this kind and key needs no
// comment: one was posted, or a trusted user acknowledged it.
func (is Issue) Reported(kind, key string) bool {
	_, posted := is.Errors[ErrorKey{kind, key}]
	return posted || is.Acked(kind, key)
}

// Acked reports whether an ack reply covers the state error of this kind
// and key: one that names the kind and key, or one with no kind that names
// the key, which covers it for every kind (SPEC §5).
func (is Issue) Acked(kind, key string) bool {
	return is.Acks[ErrorKey{kind, key}] || is.Acks[ErrorKey{"", key}]
}

// Moved reports whether a transition marker carries k: the transition it
// keys has been written (SPEC §5.2).
func (is Issue) Moved(k Key) bool {
	for _, m := range is.Markers {
		if m.Kind == "transition" && k.ID != "" && m.Fields[k.Field] == k.ID {
			return true
		}
	}
	return false
}

// MarkerComment returns the ID of the comment that holds is.Markers[i], or
// BodyID for the body, and false for an index Derive recorded no ID for,
// as in an Issue built by hand.
func (is Issue) MarkerComment(i int) (int64, bool) {
	if i < 0 || i >= len(is.MarkerComments) || i >= len(is.Markers) {
		return 0, false
	}
	return is.MarkerComments[i], true
}

// CreatedRecord returns the children that the record of plan revision
// rev's children names (SPEC §5, §5.2), by number in plan
// order, and true, or false if there's none: the latest created marker
// among is's markers that count, with rev=<rev> and children=<n>,<n>, each
// a number above 0. The App posts it on a parent once each child of rev is
// created, linked and moved, with its blocked-by links. A record in a
// dirty comment, as when someone else edited it, doesn't count, since
// Derive skips it, nor does one of another revision, or one whose
// children don't all read back. A revision that leaves no child to list,
// as when it drops every item, records children=none (CreatedNone): that
// record stands too, with no children, as an empty, non-nil slice.
func CreatedRecord(is Issue, rev int) ([]int, bool) {
	var found []int
	for _, m := range is.Markers {
		if m.Kind != "created" || m.Fields["rev"] != strconv.Itoa(rev) {
			continue
		}
		if children, ok := createdChildren(m.Fields["children"]); ok {
			found = children
		}
	}
	return found, found != nil
}

// FiledRecord returns the follow-ups that the filed record of verifier
// run run's pass names (SPEC §5, §10.2), by number in the pass's order,
// and true, or false if there's none: the latest filed marker among is's
// markers that count, with run=<run> and children=<n>,<n>, each a number
// above 0, as CreatedRecord reads a plan's, but for children=none, which a
// pass with candidates never names. The App posts it on a task once
// each candidate of the pass is filed. A record in a dirty comment doesn't
// count, since Derive skips it, nor does one of another run, or one whose
// follow-ups don't all read back.
func FiledRecord(is Issue, run string) ([]int, bool) {
	var found []int
	for _, m := range is.Markers {
		if m.Kind != "filed" || run == "" || m.Fields["run"] != run || m.Fields["children"] == CreatedNone {
			continue
		}
		if children, ok := createdChildren(m.Fields["children"]); ok {
			found = children
		}
	}
	return found, found != nil
}

// CreatedNone is a created marker's children= when its revision leaves
// no child to list (#297).
const CreatedNone = "none"

// createdChildren reads a created marker's children=<n>,<n>, or reports
// false if it's empty or any of them isn't a number above 0. CreatedNone
// reads as no children, an empty, non-nil slice.
func createdChildren(field string) ([]int, bool) {
	if field == "" {
		return nil, false
	}
	if field == CreatedNone {
		return []int{}, true
	}
	var children []int
	for _, f := range strings.Split(field, ",") {
		n, err := strconv.Atoi(f)
		if err != nil || n <= 0 {
			return nil, false
		}
		children = append(children, n)
	}
	return children, true
}

// Derive reads s's state from the markers the App wrote (SPEC §5.1). Markers
// in content that dirty reports, by comment ID or BodyID, are skipped:
// dirty decides what an edit taints, not Derive. The body's are also
// skipped unless the App made its last edit, or nobody edited it: a
// trusted user's edit leaves the body clean (Sanctioned) but isn't the
// App's text (#169). The App's own body edits either write the whole
// body or escape the text they keep (SPEC §5.1), so after one, every
// marker in the body is the App's. Origin comes from the body's markers
// while they're read, and else from the newest clean App comment's, and
// Item.FromPlan, Item.FollowUp and Item.FromFailure follow it (see
// Origin).
func Derive(s *github.Snapshot, appSlug string, dirty func(id int64) bool) Issue {
	is := Issue{Stage: Intake, Keys: map[Key]bool{}, Errors: map[ErrorKey]int64{}, Acks: map[ErrorKey]bool{},
		Read: map[int64]Reading{}, Item: Item{Type: s.Type, HasParent: s.Parent != 0}}
	read := func(id int64, author github.Author, body string) {
		if dirty(id) {
			return
		}
		if e := s.BodyEdit; id == BodyID && !e.At.IsZero() && !IsApp(e.By, appSlug) {
			return
		}
		for _, m := range github.TrustedMarkers(author, body, appSlug) {
			is.Markers = append(is.Markers, m)
			is.MarkerComments = append(is.MarkerComments, id)
			if b, ok := RoundBound(m, id); ok {
				is.HeldStack = is.HeldStack.heldStackNext(m, is.Round)
				is.Round, is.TransitionComment = b, id
			}
			is.readError(m, id)
			// The body's first whole origin marker, the one the App
			// writes, while the body's markers are read. Without one, the
			// newest clean App comment's: the body is read first, so a
			// comment's replaces any but the body's.
			if o, ok := originOf(m, id); ok && (!is.Origin.Any() || is.Origin.Comment != BodyID) {
				is.Origin = o
			}
			if m.Kind == "triage" && id != BodyID {
				is.Triage = TriageVerdict{Verdict: m.Fields["verdict"], Recommend: m.Fields["recommend"], Comment: id}
			}
			if c, r, ok := readingOf(m); ok {
				if _, named := is.Read[c]; !named {
					is.Read[c] = r
				}
			}
		}
	}
	read(BodyID, s.Author, s.Body)
	for _, c := range s.Comments {
		read(c.ID, c.Author, c.Body)
	}
	// FromPlan, FollowUp and FromFailure follow Origin, so they always
	// agree (#290): a marker that isn't a whole one gives none of them.
	is.Item.FromPlan = is.Origin.Plan != 0
	is.Item.FollowUp = is.Origin.Verify > 0
	is.Item.FromFailure = is.Origin.Story > 0
	// A human task is known by its origin marker alone, read wherever
	// Origin is read (#275, #290).
	is.Item.Human = is.Origin.Human
	for _, m := range is.Markers {
		for _, f := range []string{"cmd", "run", "event"} {
			if id := m.Fields[f]; id != "" && m.Kind != "read" { // a reading keys nothing (Read)
				is.Keys[Key{f, id}] = true
			}
		}
		for _, f := range []string{"from", "to", "at", "origin"} {
			switch Stage(m.Fields[f]) {
			case Ready, InProgress, Verifying, PROpen:
				is.Item.ReachedReady = true
			}
		}
		if to := Stage(m.Fields["to"]); m.Kind == "transition" && (to.Open() || to == Closed) {
			is.Stage = to
		}
	}
	return is
}

// readError records m, read in comment id (or BodyID), if it's an error
// marker with a key: an ack reply in Acks, under its kind, which may be
// empty; or else a posted error in Errors, which needs a kind. A posted
// error keeps the first comment that carries it, since Derive reads the
// body, then the comments in order.
func (is *Issue) readError(m github.Marker, id int64) {
	key, kind := m.Fields["key"], m.Fields["kind"]
	switch {
	case m.Kind != "error" || key == "":
	case m.Fields["ack"] != "":
		is.Acks[ErrorKey{kind, key}] = true
	case kind != "":
		if _, ok := is.Errors[ErrorKey{kind, key}]; !ok {
			is.Errors[ErrorKey{kind, key}] = id
		}
	}
}
