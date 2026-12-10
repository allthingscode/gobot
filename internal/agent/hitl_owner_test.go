package agent_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/bot"
)

const (
	approveAction  = "approve"
	refusedMessage = "Request is unavailable or already decided."
)

type callbackOnReadStore struct {
	agent.TestHITLStore
	callback    func(context.Context, string) error
	callbackErr error
}

func (s *callbackOnReadStore) GetHITLApproval(ctx context.Context, id string) (string, error) {
	s.callbackErr = s.callback(ctx, id)
	return s.TestHITLStore.GetHITLApproval(ctx, id)
}

func TestHITLRefusesCallbackDuringCachedDecisionRead(t *testing.T) {
	t.Parallel()
	const session = "telegram:123"
	const tool = "tool"
	const chatID = 123
	ctx := context.Background()
	store := &callbackOnReadStore{}
	api := &agent.TestBotAPI{}
	m := agent.NewHITLManager(api, store, nil)
	id := m.TestRequestID(session, tool, nil)
	if err := store.SaveHITLApproval(ctx, id, session, tool, nil, agent.TestHITLApproved); err != nil {
		t.Fatal(err)
	}
	store.callback = func(ctx context.Context, id string) error {
		return m.HandleCallback(ctx, bot.InboundCallback{ChatID: chatID, Data: "hitl:reject:" + id})
	}
	approved, err := m.RequestApproval(ctx, session, tool, nil)
	if err != nil || !approved {
		t.Errorf("cached decision: approved %v, error %v", approved, err)
	}
	if store.callbackErr != nil {
		t.Errorf("callback: %v", store.callbackErr)
	}
	status, err := store.TestHITLStore.GetHITLApproval(ctx, id)
	if err != nil || status != agent.TestHITLApproved {
		t.Errorf("stored status: %q, error %v", status, err)
	}
	messages := api.TestSentMessages()
	if len(messages) != 1 || messages[0].ChatID != chatID || messages[0].Text != refusedMessage {
		t.Errorf("callback messages: %+v", messages)
	}
}

type restartHITLStore struct {
	agent.TestHITLStore
	read  chan struct{}
	reads atomic.Int32
}

func (s *restartHITLStore) GetHITLApproval(ctx context.Context, id string) (string, error) {
	status, err := s.TestHITLStore.GetHITLApproval(ctx, id)
	if s.reads.Add(1) == 2 {
		close(s.read)
	}
	return status, err
}

func TestHITLConcurrentDecisions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := &agent.TestHITLStore{}
	api := &agent.TestBotAPI{}
	m := agent.NewHITLManager(api, store, nil)
	ch, err := m.TestRegisterLiveWaiter("request", 123)
	if err != nil {
		t.Fatal(err)
	}
	defer m.TestReleaseWaiter("request", ch)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, action := range []string{approveAction, "reject"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := m.HandleCallback(ctx, bot.InboundCallback{ChatID: 123, Data: "hitl:" + action + ":request"}); err != nil {
				t.Error(err)
			}
		}()
	}
	close(start)
	wg.Wait()
	winner := <-ch
	select {
	case <-ch:
		t.Fatal("both callbacks released the waiter")
	default:
	}
	status, err := store.GetHITLApproval(ctx, "request")
	if err != nil || (status == agent.TestHITLApproved) != winner || (status != agent.TestHITLApproved && status != agent.TestHITLRejected) {
		t.Fatalf("winner %v, persisted %q, error %v", winner, status, err)
	}
	accepted, refused := 0, 0
	for _, msg := range api.TestSentMessages() {
		switch msg.Text {
		case "Request Approved.", "Request Rejected.":
			accepted++
		case refusedMessage:
			refused++
		}
	}
	if accepted != 1 || refused != 1 {
		t.Fatalf("accepted %d, refused %d", accepted, refused)
	}
}

func TestHITLOwnerDecidesRestoredPending(t *testing.T) {
	t.Parallel()
	for _, action := range []string{approveAction, "reject"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			store := &restartHITLStore{read: make(chan struct{}, 2)}
			api := &agent.TestBotAPI{}
			m := agent.NewHITLManager(api, store, nil)
			id := m.TestRequestID("telegram:123", "tool", nil)
			if err := store.SaveHITLApproval(ctx, id, "telegram:123", "tool", nil, agent.TestHITLPending); err != nil {
				t.Fatal(err)
			}
			type result struct {
				approved bool
				err      error
			}
			done := make(chan result, 1)
			go func() {
				approved, err := m.RequestApproval(ctx, "telegram:123", "tool", nil)
				done <- result{approved, err}
			}()
			<-store.read
			if err := m.HandleCallback(ctx, bot.InboundCallback{ChatID: 123, Data: "hitl:" + action + ":" + id}); err != nil {
				t.Fatal(err)
			}
			got := <-done
			if got.err != nil || got.approved != (action == approveAction) {
				t.Fatalf("decision: %+v", got)
			}
			m = agent.NewHITLManager(api, store, nil)
			approved, err := m.RequestApproval(ctx, "telegram:123", "tool", nil)
			if err != nil || approved != got.approved {
				t.Fatalf("cached decision: %v, %v", approved, err)
			}
		})
	}
}
