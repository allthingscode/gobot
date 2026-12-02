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

//nolint:gocognit,cyclop,goconst // each check fails closed before the write.
func (t *draftReplyTool) executeApproved(ctx context.Context, session string, args map[string]any, hitl *agent.HITLManager) (string, error) {
	if hitl == nil || !bot.IsTelegramSession(session) || bot.IsCronSession(session) {
		return "", fmt.Errorf("%w: draft requires interactive Telegram approval", agent.ErrToolDenied)
	}
	for k := range args {
		if k != "message_id" && k != "body" {
			return "", fmt.Errorf("unsupported draft argument")
		}
	}
	id, ok := args["message_id"].(string)
	if !ok || (len(id) > 256 || !regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(id)) {
		return "", fmt.Errorf("message_id required")
	}
	body, ok := args["body"].(string)
	if !ok || !utf8.ValidString(body) || strings.TrimSpace(body) == "" || strings.ContainsFunc(body, func(r rune) bool {
		return (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Cf, r)
	}) {
		return "", fmt.Errorf("plain text body required")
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
	recipient, err := new(mime.WordDecoder).DecodeHeader(source.Recipient)
	if err != nil {
		return "", fmt.Errorf("cannot display Gmail recipient")
	}
	approval := map[string]any{"operation_id": rand.Text(), "source_id": source.ID, "thread_id": source.ThreadID, "recipient": recipient, "subject": source.Subject, "reply": body}
	// Conservative UTF-8 byte bound leaves ample room for labels and Telegram's limit.
	if len(source.ID)+len(source.ThreadID)+len(recipient)+len(source.Subject)+len(body) > 3000 {
		return "", fmt.Errorf("approval too large to display completely")
	}
	approved, err := hitl.RequestApproval(ctx, session, draftReplyToolName, approval)
	if err != nil {
		return "", fmt.Errorf("draft approval failed")
	}
	if !approved {
		return "", &bot.RejectedActionError{Action: draftReplyToolName, Cause: agent.ErrToolDenied}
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
