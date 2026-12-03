package google

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ReplySource contains the validated, immutable metadata used for a draft.
type ReplySource struct {
	ID, ThreadID, Recipient, Subject, MessageID, References, Body string
	HeaderDigest                                                  [32]byte
}

var messageIDPattern = regexp.MustCompile(`^<[A-Za-z0-9!#$%&'*+/=?^_{|}~-]+(?:\.[A-Za-z0-9!#$%&'*+/=?^_{|}~-]+)*@[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)*>$`)
var gmailIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func safeHeader(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) })
}

// ValidateReplySource rejects ambiguous or unsafe source metadata.
func ValidateReplySource(m *Message, id string) (ReplySource, error) {
	var out ReplySource
	if err := validateReplyIdentity(m, id); err != nil {
		return out, err
	}
	headers, present, err := collectReplyHeaders(m)
	if err != nil {
		return out, err
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(headers["subject"])
	if err != nil || !validReplySubject(subject) {
		return out, fmt.Errorf("invalid source subject")
	}
	recipient, msgID, refs, err := validateReplyAddress(headers, present)
	if err != nil {
		return out, err
	}
	body, err := m.ExtractPlainText()
	if err != nil || !utf8.ValidString(body) || strings.TrimSpace(body) == "" {
		return out, fmt.Errorf("source plain text unavailable")
	}
	headerBytes, _ := json.Marshal(headers)
	return ReplySource{HeaderDigest: sha256.Sum256(headerBytes), ID: id, ThreadID: m.ThreadID, Recipient: recipient, Subject: subject, MessageID: msgID, References: refs, Body: body}, nil
}

func validReplySubject(subject string) bool {
	return len(subject) <= 150 && safeHeader(subject) && strings.TrimSpace(subject) != ""
}

// CreateReplyDraft submits exactly one draft request; uncertain outcomes require manual inspection.
func (s *Service) CreateReplyDraft(ctx context.Context, source ReplySource, body string) (string, error) {
	payload, err := draftPayload(source, body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL+"/drafts", strings.NewReader(string(payload)))
	if err != nil {
		return "", fmt.Errorf("draft request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+s.accessToken)
	req.Header.Set("Content-Type", "application/json")
	client := *s.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("draft outcome unknown; check Gmail before trying again")
	}
	defer func() { _ = resp.Body.Close() }()
	return decodeDraftResponse(resp)
}

func collectReplyHeaders(m *Message) (values map[string]string, seen map[string]bool, headerErr error) {
	headers := map[string]string{}
	present := map[string]bool{}
	for _, h := range m.Payload.Headers {
		n := strings.ToLower(h.Name)
		switch n {
		case "subject", "from", "reply-to", "message-id", "references":
			if present[n] || !safeHeader(h.Value) {
				return nil, nil, fmt.Errorf("duplicate or unsafe source header")
			}
			present[n] = true
			headers[n] = h.Value
		}
	}
	return headers, present, nil
}

func draftPayload(source ReplySource, body string) ([]byte, error) {
	refs := strings.TrimSpace(source.References + " " + source.MessageID)
	raw := "To: " + source.Recipient + "\r\nSubject: " + mime.QEncoding.Encode("UTF-8", source.Subject) + "\r\nIn-Reply-To: " + source.MessageID + "\r\nReferences: " + refs + "\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n"
	encoded := base64.StdEncoding.EncodeToString([]byte(body))
	for len(encoded) > 76 {
		raw += encoded[:76] + "\r\n"
		encoded = encoded[76:]
	}
	raw += encoded + "\r\n"
	payload, err := json.Marshal(map[string]any{"message": map[string]string{"threadId": source.ThreadID, "raw": base64.RawURLEncoding.EncodeToString([]byte(raw))}})
	if err != nil {
		return nil, fmt.Errorf("draft encode: %w", err)
	}
	return payload, nil
}

func validateReplyAddress(headers map[string]string, present map[string]bool) (recipientValue, messageID, references string, validationErr error) {
	recipient := headers["from"]
	if present["reply-to"] {
		recipient = headers["reply-to"]
	}
	addresses, err := mail.ParseAddressList(recipient)
	if err != nil || len(addresses) != 1 || !safeHeader(addresses[0].Address) || !safeHeader(addresses[0].Name) || !strings.Contains(addresses[0].Address, "@") {
		return "", "", "", fmt.Errorf("invalid source recipient")
	}
	if len(addresses[0].String()) > 400 {
		return "", "", "", fmt.Errorf("source recipient too long")
	}
	msgID, refs, err := validateReplyReferences(headers)
	if err != nil {
		return "", "", "", err
	}
	return addresses[0].String(), msgID, refs, nil
}

func decodeDraftResponse(resp *http.Response) (string, error) {
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return "", fmt.Errorf("draft permission denied; check Gmail read and compose grants and run gobot reauth")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("draft outcome unknown; check Gmail before trying again (HTTP %d)", resp.StatusCode)
	}
	var result struct {
		ID string `json:"id"`
	}
	response, readErr := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if readErr != nil || len(response) > 1<<20 || json.Unmarshal(response, &result) != nil || !gmailIDPattern.MatchString(result.ID) {
		return "", fmt.Errorf("draft outcome unknown; check Gmail before trying again")
	}
	return result.ID, nil
}

func validateReplyIdentity(m *Message, id string) error {
	if len(id) > 256 || !gmailIDPattern.MatchString(id) || m == nil || m.ID != id || len(m.ThreadID) > 256 || !gmailIDPattern.MatchString(m.ThreadID) || m.Payload == nil {
		return fmt.Errorf("invalid source identity or thread")
	}
	return nil
}

func validateReplyReferences(headers map[string]string) (messageID, references string, validationErr error) {
	msgID := strings.TrimSpace(headers["message-id"])
	if len(msgID) > 150 || !messageIDPattern.MatchString(msgID) {
		return "", "", fmt.Errorf("invalid source Message-ID")
	}
	if len(headers["references"]) > 700 {
		return "", "", fmt.Errorf("source References too long")
	}
	refs := strings.Fields(headers["references"])
	for _, ref := range refs {
		if !messageIDPattern.MatchString(ref) {
			return "", "", fmt.Errorf("invalid source References")
		}
	}
	return msgID, strings.Join(refs, " "), nil
}
