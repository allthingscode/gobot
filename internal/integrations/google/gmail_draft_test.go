//nolint:testpackage,paralleltest // exercises unexported safety paths with isolated fakes.
package google

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"
)

func draftSource() *Message {
	return &Message{ID: "abc", ThreadID: "thread", Payload: &Payload{MimeType: "text/plain", Body: &Body{Data: base64.URLEncoding.EncodeToString([]byte("source"))}, Headers: []Header{{Name: "From", Value: "From <from@example.com>"}, {Name: "Reply-To", Value: "Reply <reply@example.com>"}, {Name: "Subject", Value: "Hello"}, {Name: "Message-ID", Value: "<x@example.com>"}}}}
}
func TestValidateReplySource(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Message)
		valid  bool
	}{
		{"valid", func(*Message) {}, true}, {"wrong id", func(m *Message) { m.ID = "other" }, false}, {"thread", func(m *Message) { m.ThreadID = "" }, false}, {"empty body", func(m *Message) { m.Payload.Body.Data = "" }, false}, {"subject injection", func(m *Message) { m.Payload.Headers[2].Value = "x\r\nBcc: a" }, false}, {"invalid reply to", func(m *Message) { m.Payload.Headers[1].Value = "bad" }, false}, {"multiple", func(m *Message) { m.Payload.Headers[1].Value = "a@example.com, b@example.com" }, false}, {"duplicate", func(m *Message) { m.Payload.Headers = append(m.Payload.Headers, Header{Name: "Subject", Value: "x"}) }, false}, {"bad message id", func(m *Message) { m.Payload.Headers[3].Value = "bad" }, false}, {"unicode", func(m *Message) {
			m.Payload.Headers[2].Value = "こんにちは"
			m.Payload.Headers[1].Value = "=?UTF-8?B?5pel5pys?= <reply@example.com>"
		}, true}, {"malformed id", func(m *Message) { m.Payload.Headers[3].Value = "<a..b@example.com>" }, false}, {"bad references", func(m *Message) {
			m.Payload.Headers = append(m.Payload.Headers, Header{Name: "References", Value: "bad"})
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := draftSource()
			tt.mutate(m)
			got, err := ValidateReplySource(m, "abc")
			if (err == nil) != tt.valid {
				t.Fatalf("source: %v", err)
			}
			if err == nil && !strings.Contains(got.Recipient, "reply@example.com") {
				t.Fatal(got.Recipient)
			}
		})
	}
}

//nolint:gocognit // inspects requests and outcome cases.
func TestCreateReplyDraft(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		response string
		success  bool
	}{{"saved", 200, `{"id":"draft1"}`, true}, {"permission", 403, "private", false}, {"server", 500, "private", false}, {"malformed", 200, `{}`, false}, {"trailing", 200, `{"id":"draft1"} garbage`, false}} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != "POST" || r.URL.Path != "/drafts" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				var p struct {
					Message struct {
						ThreadID string `json:"threadId"`
						Raw      string `json:"raw"`
					} `json:"message"`
				}
				if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
					t.Error(err)
				}
				raw, err := base64.RawURLEncoding.DecodeString(p.Message.Raw)
				if err != nil || p.Message.ThreadID != "thread" || !strings.Contains(string(raw), "In-Reply-To: <x@example.com>") || strings.Contains(string(raw), "Bcc:") {
					t.Errorf("invalid MIME %q", raw)
				}
				message, parseErr := mail.ReadMessage(strings.NewReader(string(raw)))
				if parseErr != nil {
					t.Fatal(parseErr)
				}
				decoded, decodeErr := io.ReadAll(base64.NewDecoder(base64.StdEncoding, message.Body))
				if decodeErr != nil || string(decoded) != "reply" || message.Header.Get("To") != `"Reply" <reply@example.com>` || message.Header.Get("Subject") != "Hello" || message.Header.Get("Cc") != "" || message.Header.Get("Bcc") != "" || message.Header.Get("References") != "<x@example.com>" {
					t.Errorf("unexpected MIME: %v", decodeErr)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.response)
			}))
			defer server.Close()
			svc := &Service{baseURL: server.URL, httpClient: server.Client()}
			source, err := ValidateReplySource(draftSource(), "abc")
			if err != nil {
				t.Fatal(err)
			}
			id, err := svc.CreateReplyDraft(context.Background(), source, "reply")
			if (err == nil) != tc.success || calls != 1 || (tc.success && id != "draft1") {
				t.Fatalf("id=%q err=%v calls=%d", id, err, calls)
			}
			if err != nil && strings.Contains(err.Error(), "private") {
				t.Fatal(err)
			}
		})
	}
}

type draftErrorTransport struct{ calls int }

func (d *draftErrorTransport) RoundTrip(*http.Request) (*http.Response, error) {
	d.calls++
	return nil, fmt.Errorf("private transport error")
}
func TestDraftAmbiguousTransport(t *testing.T) {
	d := &draftErrorTransport{}
	svc := &Service{baseURL: "https://example.invalid", httpClient: &http.Client{Transport: d}}
	source, err := ValidateReplySource(draftSource(), "abc")
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.CreateReplyDraft(context.Background(), source, "reply")
	if err == nil || !strings.Contains(err.Error(), "check Gmail") || strings.Contains(err.Error(), "private") || d.calls != 1 {
		t.Fatalf("calls=%d err=%v", d.calls, err)
	}
}

func TestDraftRedirectAndOversizedResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"redirect", http.StatusFound, ""},
		{"oversized", http.StatusOK, strings.Repeat(" ", 1<<20) + `{"id":"draft"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: freeBusyTransport(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Location": []string{"https://example.invalid/other"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}
			svc := &Service{baseURL: "https://example.invalid", httpClient: client}
			_, err := svc.CreateReplyDraft(context.Background(), ReplySource{}, "reply")
			if err == nil || !strings.Contains(err.Error(), "outcome unknown") || calls != 1 {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}
