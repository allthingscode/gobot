package google

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const ownerKey = "google_oauth_token"
const migrationKey = "google_oauth_token_migrated"

// UnreadableTokenMessage is the remedy shown when the stored token cannot be read.
const UnreadableTokenMessage = "stored Google token unreadable on this machine; run gobot reauth"

// Token contains Google OAuth credentials in the existing on-disk format.
type Token = storedToken

// SaveToken persists credentials in the canonical encrypted store.
func SaveToken(ctx context.Context, secretsRoot string, tok *Token) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("save Google token: %w", err)
	}
	if tok == nil || (tok.Token == "" && tok.RefreshToken == "") {
		return fmt.Errorf("save Google token: %w", ErrNeedsReauth)
	}
	data, err := json.Marshal(tok)
	if err != nil {
		return fmt.Errorf("marshal Google token: %w", err)
	}
	store := tokenStore(secretsRoot)
	if err := store.Set(ownerKey, string(data)); err != nil {
		return fmt.Errorf("save Google token: %w", err)
	}
	if err := store.Set(migrationKey, "1"); err != nil {
		return fmt.Errorf("save Google token migration marker: %w", err)
	}
	return nil
}

// InspectToken reads the owner without migration or refresh. A nil token and nil
// error means that no owner exists. Errors never include credential contents.
func InspectToken(secretsRoot string) (*Token, error) {
	store := tokenStore(secretsRoot)
	keys, err := store.List()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", UnreadableTokenMessage, ErrNeedsReauth)
	}
	for _, key := range keys {
		if key != ownerKey {
			continue
		}
		raw, getErr := store.Get(ownerKey)
		if getErr == nil {
			var tok *Token
			tok, getErr = parseOwnerToken([]byte(raw))
			if getErr == nil {
				return tok, nil
			}
		}
		return nil, fmt.Errorf("%s: %w", UnreadableTokenMessage, ErrNeedsReauth)
	}
	return nil, nil
}

// LoadToken migrates and refreshes credentials through the canonical store.
func LoadToken(ctx context.Context, secretsRoot string) (*Token, error) {
	return loadTokenWithClient(ctx, secretsRoot, TimeoutClient)
}

func loadTokenWithClient(ctx context.Context, secretsRoot string, client *http.Client) (*Token, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("load Google token: %w", err)
	}
	tok, err := loadOwnedToken(ctx, secretsRoot)
	if err != nil {
		return nil, err
	}
	if !tok.expired() {
		return tok, nil
	}
	if tok.RefreshToken == "" {
		return nil, fmt.Errorf("expired Google token: %w", ErrNeedsReauth)
	}
	if err := refreshToken(ctx, tok, client); err != nil {
		if strings.Contains(err.Error(), "invalid_grant") {
			return nil, fmt.Errorf("refresh Google token: %w", ErrNeedsReauth)
		}
		return nil, fmt.Errorf("refresh Google token: %w", err)
	}
	if err := SaveToken(ctx, secretsRoot, tok); err != nil {
		slog.Warn("save refreshed Google token", "owner", ownerKey, "err", err)
	}
	return tok, nil
}

func parseOwnerToken(data []byte) (*Token, error) {
	var tok Token
	if err := json.Unmarshal(data, &tok); err != nil {
		return nil, fmt.Errorf("parse token: %w", err)
	}
	if tok.Token == "" && tok.RefreshToken == "" {
		return nil, errors.New("empty token")
	}
	return &tok, nil
}

func loadOwnedToken(ctx context.Context, root string) (*Token, error) {
	store := tokenStore(root)
	keys, err := store.List()
	if err != nil {
		return nil, fmt.Errorf("read Google token store: %w", err)
	}
	present := false
	for _, key := range keys {
		if key == ownerKey {
			present = true
		}
	}
	var chosen *Token
	if present {
		raw, getErr := store.Get(ownerKey)
		if getErr == nil {
			chosen, getErr = parseOwnerToken([]byte(raw))
		}
		if getErr != nil {
			return nil, fmt.Errorf("%s: %w", UnreadableTokenMessage, ErrNeedsReauth)
		}
	}
	marker, err := store.Get(migrationKey)
	if err != nil {
		return nil, fmt.Errorf("read Google token migration marker: %w", err)
	}
	if marker == "1" {
		if chosen == nil {
			return nil, ErrNeedsReauth
		}
		return chosen, nil
	}
	return migrateToken(ctx, root, chosen)
}

func migrateToken(ctx context.Context, root string, chosen *Token) (*Token, error) {
	paths := []string{GoogleTokenPath(root), filepath.Join(root, "gmail", "token.json")}
	valid := make([]string, 0, len(paths))
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			slog.Warn("read legacy Google token", "path", path, "err", err)
			continue
		}
		tok, err := parseOwnerToken(data)
		if err != nil {
			slog.Warn("parse legacy Google token", "path", path, "err", err)
			continue
		}
		valid = append(valid, path)
		if chosen == nil || tok.Expiry.After(chosen.Expiry) {
			chosen = tok
		}
	}
	if chosen == nil {
		return nil, ErrNeedsReauth
	}
	if err := SaveToken(ctx, root, chosen); err != nil {
		return nil, fmt.Errorf("migrate Google token: %w", err)
	}
	for _, path := range valid {
		renameMigratedToken(path)
	}
	return chosen, nil
}

func renameMigratedToken(path string) {
	target := path + ".migrated"
	if _, err := os.Lstat(target); err == nil {
		slog.Warn("legacy Google token migration target exists", "path", target)
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		slog.Warn("inspect legacy Google token migration target", "path", target, "err", err)
		return
	}
	if err := os.Rename(path, target); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("rename legacy Google token", "path", path, "err", err)
	}
}
