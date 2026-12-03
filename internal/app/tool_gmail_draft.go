package app

import (
	"context"
	"crypto/rand"
	"fmt"
	"mime"
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/bot"
	"github.com/allthingscode/gobot/internal/integrations/google"
	"github.com/allthingscode/gobot/internal/provider"
)

const draftReplyToolName = "save_gmail_reply_draft"

const draftMessageIDArg = "message_id"
const draftBodyArg = "body"

type draftReplyService interface {
	GetMessage(context.Context, string) (*google.Message, error)
	CreateReplyDraft(context.Context, google.ReplySource, string) (string, error)
}
type draftReplyTool struct {
	secretsRoot string
	factory     func(context.Context, string) (draftReplyService, error)
}

func newDraftReplyTool(root string) *draftReplyTool {
	return &draftReplyTool{secretsRoot: root, factory: func(ctx context.Context, root string) (draftReplyService, error) { return google.NewService(ctx, root) }}
}

type draftReplyArgs struct {
	MessageID string `json:"message_id" schema:"Exact Gmail message ID."`
	Body      string `json:"body" schema:"Complete plain-text reply."`
}

func (t *draftReplyTool) Name() string { return draftReplyToolName }
func (t *draftReplyTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: draftReplyToolName, Description: "Save a reply draft for manual sending after explicit Telegram approval.", SideEffecting: true, Parameters: agent.DeriveSchema(draftReplyArgs{})}
}

type draftAuthorizationKey struct{}
type draftAuthorization struct {
	mu            sync.Mutex
	service       draftReplyService
	source        google.ReplySource
	body, session string
	approved      bool
}

func (t *draftReplyTool) Execute(ctx context.Context, session, _ string, _ map[string]any) (string, error) {
	auth, _ := ctx.Value(draftAuthorizationKey{}).(*draftAuthorization)
	if auth == nil {
		return "", fmt.Errorf("%w: draft requires interactive approval", agent.ErrToolDenied)
	}
	auth.mu.Lock()
	defer auth.mu.Unlock()
	if !auth.approved || auth.session != session {
		return "", fmt.Errorf("%w: draft approval unavailable", agent.ErrToolDenied)
	}
	auth.approved = false
	msg, err := auth.service.GetMessage(ctx, auth.source.ID)
	if err != nil {
		return "", fmt.Errorf("cannot re-read Gmail source")
	}
	current, err := google.ValidateReplySource(msg, auth.source.ID)
	if err != nil || current != auth.source {
		return "", fmt.Errorf("gmail source changed or became unreadable")
	}
	draftID, err := auth.service.CreateReplyDraft(ctx, auth.source, auth.body)
	if err != nil {
		return "", fmt.Errorf("save draft: %w", err)
	}
	return "Gmail draft saved: " + draftID, nil
}

func (t *draftReplyTool) executeApproved(ctx context.Context, session string, args map[string]any, hitl *agent.HITLManager) (string, error) {
	if !canApproveDraft(hitl, session) {
		return "", fmt.Errorf("%w: draft requires interactive Telegram approval", agent.ErrToolDenied)
	}
	id, body, err := parseDraftArgs(args)
	if err != nil {
		return "", err
	}
	svc, err := t.factory(ctx, t.secretsRoot)
	if err != nil {
		return "", fmt.Errorf("gmail authentication unavailable; check grants and run gobot reauth")
	}
	msg, err := svc.GetMessage(ctx, id)
	if err != nil {
		return "", fmt.Errorf("cannot read Gmail source; check read permission")
	}
	source, err := google.ValidateReplySource(msg, id)
	if err != nil {
		return "", fmt.Errorf("invalid Gmail source: %w", err)
	}
	approval, err := prepareDraftApproval(source, body)
	if err != nil {
		return "", err
	}
	if err := requestDraftApproval(ctx, session, hitl, approval); err != nil {
		return "", err
	}
	auth, _ := ctx.Value(draftAuthorizationKey{}).(*draftAuthorization)
	if auth == nil {
		return "", fmt.Errorf("%w: draft approval context unavailable", agent.ErrToolDenied)
	}
	auth.mu.Lock()
	defer auth.mu.Unlock()
	auth.service, auth.source, auth.body, auth.session, auth.approved = svc, source, body, session, true
	return "", nil
}

func canApproveDraft(hitl *agent.HITLManager, session string) bool {
	return hitl != nil && bot.IsTelegramSession(session) && !bot.IsCronSession(session)
}

func parseDraftArgs(args map[string]any) (idValue, bodyValue string, parseErr error) {
	for k := range args {
		if k != draftMessageIDArg && k != draftBodyArg {
			return "", "", fmt.Errorf("unsupported draft argument")
		}
	}
	id, ok := args[draftMessageIDArg].(string)
	if !ok || (len(id) > 256 || !regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(id)) {
		return "", "", fmt.Errorf("message_id required")
	}
	body, err := parseDraftBody(args[draftBodyArg])
	if err != nil {
		return "", "", err
	}
	return id, body, nil
}

func prepareDraftApproval(source google.ReplySource, body string) (map[string]any, error) {
	recipient, err := new(mime.WordDecoder).DecodeHeader(source.Recipient)
	if err != nil {
		return nil, fmt.Errorf("cannot display Gmail recipient")
	}
	approval := map[string]any{"operation_id": rand.Text(), "source_id": source.ID, "thread_id": source.ThreadID, "recipient": recipient, "subject": source.Subject, "reply": body}
	// Conservative UTF-8 byte bound leaves ample room for labels and Telegram's limit.
	if len(source.ID)+len(source.ThreadID)+len(recipient)+len(source.Subject)+len(body) > 3000 {
		return nil, fmt.Errorf("approval too large to display completely")
	}
	return approval, nil
}

func parseDraftBody(value any) (string, error) {
	body, ok := value.(string)
	if !ok || !utf8.ValidString(body) || strings.TrimSpace(body) == "" || strings.ContainsFunc(body, func(r rune) bool {
		return (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Cf, r)
	}) {
		return "", fmt.Errorf("plain text body required")
	}
	return body, nil
}

func requestDraftApproval(ctx context.Context, session string, hitl *agent.HITLManager, approval map[string]any) error {
	approved, err := hitl.RequestApproval(ctx, session, draftReplyToolName, approval)
	if err != nil {
		return fmt.Errorf("draft approval failed")
	}
	if !approved {
		return &bot.RejectedActionError{Action: draftReplyToolName, Cause: agent.ErrToolDenied}
	}
	return nil
}
