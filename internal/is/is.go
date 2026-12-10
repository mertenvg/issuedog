// Package is holds the few assertions the v2 packages' tests share, on the
// standard library alone, so tests stay short without a new dependency.
//
// Each takes the value expected first, as (t, want, got). NoErr and Len stop
// the test when they fail, as nothing after them can be trusted; the others
// let it run on.
package is

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// Equal fails unless got deeply equals want.
func Equal[T any](t testing.TB, want, got T, msg ...any) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Errorf("%swant %+v\n got %+v", note(msg), want, got)
	}
}

// True fails unless ok.
func True(t testing.TB, ok bool, msg ...any) {
	t.Helper()
	if !ok {
		t.Errorf("%swant true", note(msg))
	}
}

// False fails if ok.
func False(t testing.TB, ok bool, msg ...any) {
	t.Helper()
	if ok {
		t.Errorf("%swant false", note(msg))
	}
}

// NoErr stops the test unless err is nil.
func NoErr(t testing.TB, err error, msg ...any) {
	t.Helper()
	if err != nil {
		t.Fatalf("%sunexpected error: %v", note(msg), err)
	}
}

// Err fails unless err is an error whose text contains each of parts.
func Err(t testing.TB, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Errorf("want an error, got nil")
		return
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Errorf("want an error containing %q, got %q", p, err)
		}
	}
}

// ErrIs fails unless errors.Is(err, target).
func ErrIs(t testing.TB, err, target error, msg ...any) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Errorf("%swant an error matching %q, got %v", note(msg), target, err)
	}
}

// Contains fails unless s contains part.
func Contains(t testing.TB, s, part string, msg ...any) {
	t.Helper()
	if !strings.Contains(s, part) {
		t.Errorf("%swant text containing %q, got:\n%s", note(msg), part, s)
	}
}

// NotContains fails if s contains part.
func NotContains(t testing.TB, s, part string, msg ...any) {
	t.Helper()
	if strings.Contains(s, part) {
		t.Errorf("%swant text without %q, got:\n%s", note(msg), part, s)
	}
}

// Len stops the test unless v, a slice, map or string, has n elements.
func Len(t testing.TB, n int, v any, msg ...any) {
	t.Helper()
	if got := reflect.ValueOf(v).Len(); got != n {
		t.Fatalf("%swant %d elements, got %d: %+v", note(msg), n, got, v)
	}
}

func note(msg []any) string {
	if len(msg) == 0 {
		return ""
	}
	s, ok := msg[0].(string)
	if !ok {
		return ""
	}
	return s + ": "
}
