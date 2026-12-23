package controller

import (
	"errors"
	"testing"

	"github.com/obleey/omegacd/internal/domain"
)

// Q134: a store that can't read an Application's status fails a resource's details instead of showing none (an event
// stream that falls behind: TestSubscriberBehindResyncs).
func TestNothingDroppedSilently(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.st.mu.Lock()
	r.st.statusErr = errors.New("database is locked")
	r.st.mu.Unlock()
	if _, err := r.c.agentDetail(ctx, app("web"), domain.ResourceDetail{Resource: domain.Resource{Kind: "volume", Name: "data"}}); err == nil {
		t.Fatal("details without the status that holds them")
	}
}
