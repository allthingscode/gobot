package agent

import "github.com/allthingscode/gobot/internal/bot"

type TestHITLStore = mockHITLStore
type TestBotAPI = mockBotAPI

const (
	TestHITLApproved = hitlApproved
	TestHITLRejected = hitlRejected
	TestHITLPending  = hitlPending
)

func (m *HITLManager) TestRequestID(session, tool string, args map[string]any) string {
	return m.createRequestID(session, tool, args)
}
func (m *HITLManager) TestRegisterLiveWaiter(id string, chatID int64) (chan bool, error) {
	ch, err := m.registerWaiter(id, chatID)
	if err == nil {
		m.mu.Lock()
		m.pending[id].live = true
		m.mu.Unlock()
	}
	return ch, err
}
func (m *HITLManager) TestReleaseWaiter(id string, ch chan bool) { m.releaseWaiter(id, ch) }
func (m *mockBotAPI) TestSentMessages() []bot.OutboundMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]bot.OutboundMessage(nil), m.sentMessages...)
}
