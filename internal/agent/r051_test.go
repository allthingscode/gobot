package agent_test

import (
	"context"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/bot"
)

type r051HITLStore struct {
	agent.TestHITLStore
	pendingSaved chan string
}

func (s *r051HITLStore) SaveHITLApproval(ctx context.Context, id, session, tool string, args map[string]any, status string) error {
	err := s.TestHITLStore.SaveHITLApproval(ctx, id, session, tool, args, status)
	if status == agent.TestHITLPending {
		s.pendingSaved <- id
	}
	return err
}

type r051Result struct {
	approved bool
	err      error
}
type r051Fixture struct {
	t     *testing.T
	ctx   context.Context
	store *r051HITLStore
	m     *agent.HITLManager
}

func (f *r051Fixture) start(tool string) (results <-chan r051Result, reqID string) {
	f.t.Helper()
	done := make(chan r051Result, 1)
	id := f.m.TestRequestID("telegram:111", tool, nil)
	go func() {
		approved, err := f.m.RequestApproval(f.ctx, "telegram:111", tool, nil)
		done <- r051Result{approved, err}
	}()
	select {
	case saved := <-f.store.pendingSaved:
		if saved != id {
			f.t.Fatalf("pending request = %s, want %s", saved, id)
		}
	case got := <-done:
		f.t.Fatalf("request completed before a live decision: %+v", got)
	case <-time.After(time.Second):
		f.t.Fatal("request did not reach pending state")
	}
	return done, id
}
func (f *r051Fixture) callback(chat int64, action, id string) {
	f.t.Helper()
	if err := f.m.HandleCallback(f.ctx, bot.InboundCallback{ChatID: chat, Data: "hitl:" + action + ":" + id}); err != nil {
		f.t.Fatal(err)
	}
}
func (f *r051Fixture) status(id string) string {
	f.t.Helper()
	value, err := f.store.GetHITLApproval(f.ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return value
}
func (f *r051Fixture) finish(done <-chan r051Result) {
	f.t.Helper()
	select {
	case got := <-done:
		if got.err != nil || !got.approved {
			f.t.Errorf("owner approval result: %+v", got)
		}
	case <-time.After(time.Second):
		f.t.Fatal("owner approval did not release request")
	}
}
func (f *r051Fixture) foreignChat() {
	done, id := f.start("first")
	f.callback(222, "reject", id)
	if got := f.status(id); got != agent.TestHITLPending {
		f.t.Errorf("foreign callback changed pending status to %q", got)
	}
	select {
	case got := <-done:
		f.t.Fatalf("foreign callback released waiter: %+v", got)
	default:
	}
	f.callback(111, approveAction, id)
	f.finish(done)
}
func (f *r051Fixture) unknownRequest() {
	futureID := f.m.TestRequestID("telegram:111", "future", nil)
	f.callback(111, approveAction, futureID)
	if got := f.status(futureID); got != "" {
		f.t.Errorf("unknown request persisted decision %q", got)
	}
	future, gotID := f.start("future")
	f.callback(111, approveAction, gotID)
	f.finish(future)
}
func (f *r051Fixture) replay() {
	done, id := f.start("first")
	f.callback(111, approveAction, id)
	f.finish(done)
	f.callback(111, "reject", id)
	if got := f.status(id); got != agent.TestHITLApproved {
		f.t.Errorf("replay changed completed status to %q", got)
	}
}
func TestHITLCallbackRequiresRequestOwnerAndLiveDecision(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name string
		run  func(*r051Fixture)
	}{
		{"foreign chat", (*r051Fixture).foreignChat},
		{"unknown request", (*r051Fixture).unknownRequest},
		{"replay", (*r051Fixture).replay},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			store := &r051HITLStore{pendingSaved: make(chan string, 2)}
			f := &r051Fixture{t: t, ctx: ctx, store: store, m: agent.NewHITLManager(&agent.TestBotAPI{}, store, nil)}
			scenario.run(f)
		})
	}
}
