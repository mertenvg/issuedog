package daemon

import "testing"

// The retry's input gives a failed run's cause only while that run is the
// round's last attempt (retryFailure): a verify loop move since, whose
// findings input.md gives instead, or one at the same attempt, leaves it
// out, and so does a cause only the daemon's log has.
func TestRetryFailure(t *testing.T) {
	t.Parallel()
	const key = "1/in-progress-5"
	r := &Runs{}
	r.count(Lease{Issue: 1, AttemptKey: "in-progress-5", Attempt: 1, PublicFailure: "rule question-class: no"})
	for _, tt := range []struct {
		verified int
		want     string
	}{
		{0, "rule question-class: no"},
		{1, ""},
		{2, ""},
	} {
		if got := r.retryFailure(key, tt.verified); got != tt.want {
			t.Errorf("retryFailure after attempt 1 failed, with the latest verify at attempt %d = %q, want %q", tt.verified, got, tt.want)
		}
	}
	if got := r.retryFailure("1/in-progress-9", 0); got != "" {
		t.Errorf("retryFailure for a round with no failed run = %q, want none", got)
	}
	r.count(Lease{Issue: 1, AttemptKey: "in-progress-5", Attempt: 2, PublicFailure: publicCauseLogged})
	if got := r.retryFailure(key, 0); got != "" {
		t.Errorf("retryFailure after a failure only the log has = %q, want none", got)
	}
}
