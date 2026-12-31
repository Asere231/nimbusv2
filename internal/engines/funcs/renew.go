package funcs

import (
	"context"
	"fmt"
	"strconv"
	"time"
)

// Credentials that run out, in a container whose environment cannot change.
//
// Real Lambda has the same problem and does not solve it in place: an
// execution environment lives for some hours and is then replaced, and the
// next call has a new one with new credentials. So does Nimbus. The call that
// finds too little time left replaces the container first, and it holds the
// container's turn (see turn), so no run is cut and no other call is lost.

// renewMargin is what must be left after the longest this call may take.
const renewMargin = time.Minute

func (f *Function) endsBefore(t time.Time) bool { return !f.Until.IsZero() && f.Until.Before(t) }

// current is the container this call runs in: the one there is now, which may
// have been replaced while the call waited for its turn, or a new one.
//
// When a new one cannot be started the old one stays registered, so that the
// next call tries again.
func (e *Engine) current(ctx context.Context, fn *Function, timeout time.Duration) (*Function, error) {
	if now := e.Get(fn.ResourceID); now != nil {
		fn = now
	}
	if e.cfg.Renew == nil || !fn.endsBefore(time.Now().Add(timeout+renewMargin)) {
		return fn, nil
	}
	now, err := e.cfg.Renew(ctx, fn)
	if err == nil && now == nil {
		err = fmt.Errorf("function %s was deleted", fn.Name)
	}
	return now, err
}

func untilLabel(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return strconv.FormatInt(t.Unix(), 10)
}

// untilOf reads the label back. A container from before there was one says
// nothing, and its credentials carry no deadline either.
func untilOf(label string) time.Time {
	secs, err := strconv.ParseInt(label, 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(secs, 0)
}
