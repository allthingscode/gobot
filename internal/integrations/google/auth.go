package google

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/allthingscode/gobot/internal/secrets"
	"github.com/allthingscode/gobot/internal/state"
)

const (
	// #nosec G101 - This is a public Google OAuth2 endpoint, not a secret.
	tokenRefreshURL = "https://oauth2.googleapis.com/token"
	authURL         = "https://accounts.google.com/o/oauth2/v2/auth"
)

// tokenStore returns a SecretsStore whose storage root is derived from secretsRoot.
// secretsRoot is always {storageRoot}/secrets, so storageRoot = filepath.Dir(secretsRoot).
func tokenStore(secretsRoot string) *secrets.SecretsStore {
	return secrets.NewSecretsStore(filepath.Dir(secretsRoot))
}

// clientSecrets mirrors the format of client_secrets.json.
type clientSecrets struct {
	Installed struct {
		ClientID     string   `json:"client_id"`
		ProjectID    string   `json:"project_id"`
		AuthURI      string   `json:"auth_uri"`
		TokenURI     string   `json:"token_uri"`
		ClientSecret string   `json:"client_secret"`
		RedirectURIs []string `json:"redirect_uris"`
	} `json:"installed"`
}

// storedToken mirrors the JSON written by google-auth-library (Python).
type storedToken struct {
	Token        string    `json:"token"`
	RefreshToken string    `json:"refresh_token"`
	TokenURI     string    `json:"token_uri"`
	ClientID     string    `json:"client_id"`
	ClientSecret string    `json:"client_secret"`
	Expiry       time.Time `json:"expiry"`
}

// TimeoutClient is the shared HTTP client with a 30s timeout used for all Google API calls.
//
//nolint:gochecknoglobals // HTTP client is intentionally shared for connection reuse
var TimeoutClient = &http.Client{Timeout: 30 * time.Second}

// AuthorizeInteractive starts a local server to handle the OAuth2 callback,
// prints the auth URL, and returns the exchanged token.
func AuthorizeInteractive(secretsRoot string, scopes []string) error {
	clientID, clientSecret, err := resolveClientCredentials(secretsRoot)
	if err != nil {
		return fmt.Errorf("resolve credentials: %w", err)
	}

	const port = 8080
	redirectURI := fmt.Sprintf("http://localhost:%d", port)
	stateValue, err := randomOAuthValue()
	if err != nil {
		return fmt.Errorf("generate OAuth state: %w", err)
	}
	verifier, err := randomOAuthValue()
	if err != nil {
		return fmt.Errorf("generate PKCE verifier: %w", err)
	}
	fullAuthURL := buildAuthURL(clientID, redirectURI, scopes, stateValue, verifier)

	fmt.Println("Please open the following URL in your browser to authorize gobot:")
	fmt.Println("\n" + fullAuthURL + "\n")

	code, err := waitForAuthCode(port, stateValue)
	if err != nil {
		return fmt.Errorf("wait for auth code: %w", err)
	}

	token, err := exchangeCode(context.Background(), code, clientID, clientSecret, redirectURI, verifier)
	if err != nil {
		return fmt.Errorf("token exchange: %w", err)
	}

	return persistToken(secretsRoot, token)
}

func resolveClientCredentials(secretsRoot string) (clientID, clientSecret string, err error) {
	store := tokenStore(secretsRoot)
	clientID, _ = store.Get("google_client_id")
	clientSecret, _ = store.Get("google_client_secret")

	if clientID != "" && clientSecret != "" {
		return clientID, clientSecret, nil
	}

	secretsPath := filepath.Join(secretsRoot, "client_secrets.json")
	data, err := os.ReadFile(secretsPath)
	if err != nil {
		return "", "", fmt.Errorf("client_secrets.json missing (and DPAPI keys not set): %w", err)
	}
	var cs clientSecrets
	if err := json.Unmarshal(data, &cs); err != nil {
		return "", "", fmt.Errorf("invalid client_secrets.json: %w", err)
	}
	return cs.Installed.ClientID, cs.Installed.ClientSecret, nil
}

func randomOAuthValue() (string, error) {
	var value [32]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(value[:]), nil
}

func buildAuthURL(clientID, redirectURI string, scopes []string, stateValue, verifier string) string {
	v := url.Values{}
	v.Set("client_id", clientID)
	v.Set("redirect_uri", redirectURI)
	v.Set("response_type", "code")
	v.Set("scope", strings.Join(scopes, " "))
	v.Set("access_type", "offline")
	v.Set("prompt", "consent")
	v.Set("state", stateValue)
	challenge := sha256.Sum256([]byte(verifier))
	v.Set("code_challenge", base64.RawURLEncoding.EncodeToString(challenge[:]))
	v.Set("code_challenge_method", "S256")
	return authURL + "?" + v.Encode()
}

type loopbackResult struct {
	code string
	err  error
}

func callbackResult(r *http.Request, expectedState string) loopbackResult {
	query := r.URL.Query()
	stateValue := query.Get("state")
	if stateValue == "" || subtle.ConstantTimeCompare([]byte(stateValue), []byte(expectedState)) != 1 {
		return loopbackResult{err: fmt.Errorf("invalid or missing OAuth state")}
	}
	if oauthErr := query.Get("error"); oauthErr != "" {
		return loopbackResult{err: fmt.Errorf("OAuth authorization error: %s", oauthErr)}
	}
	if code := query.Get("code"); code != "" {
		return loopbackResult{code: code}
	}
	return loopbackResult{err: fmt.Errorf("no code in redirect")}
}

func authCallbackHandler(expectedState string, results chan<- loopbackResult) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		result := callbackResult(r, expectedState)
		if result.err != nil {
			http.Error(w, result.err.Error(), http.StatusBadRequest)
		} else {
			_, _ = fmt.Fprint(w, "Authorization successful! You can close this tab and return to your terminal.")
		}
		select {
		case results <- result:
		default:
		}
	}
}

func waitForAuthCode(port int, expectedState string) (string, error) {
	results := make(chan loopbackResult, 1)
	lc := net.ListenConfig{}
	listener, err := lc.Listen(context.Background(), "tcp", fmt.Sprintf("localhost:%d", port))
	if err != nil {
		return "", fmt.Errorf("failed to listen on localhost:%d: %w", port, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", authCallbackHandler(expectedState, results))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			_ = srv.Close()
		}
	}()
	go func() {
		if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
			select {
			case results <- loopbackResult{err: err}:
			default:
			}
		}
	}()
	select {
	case result := <-results:
		if result.err != nil {
			return "", fmt.Errorf("auth server error: %w", result.err)
		}
		return result.code, nil
	case <-time.After(5 * time.Minute):
		return "", fmt.Errorf("timeout waiting for browser authorization")
	}
}

func persistToken(secretsRoot string, token *storedToken) error {
	store := tokenStore(secretsRoot)
	//nolint:gosec // RefreshToken is a secret, but we must marshal it to persist it.
	tokenJSON, err := json.MarshalIndent(token, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal token: %w", err)
	}

	if saveErr := store.Set("google_oauth_token", string(tokenJSON)); saveErr == nil {
		fmt.Println("Saved OAuth token to DPAPI secure storage.")
	}

	googlePath := GoogleTokenPath(secretsRoot)
	if err := os.MkdirAll(filepath.Dir(googlePath), 0o755); err != nil {
		return fmt.Errorf("create google token directory: %w", err)
	}
	if err := state.WriteFileAtomic(googlePath, tokenJSON, 0o600); err != nil {
		return fmt.Errorf("failed to save google_token.json: %w", err)
	}

	gmailDir := filepath.Join(secretsRoot, "gmail")
	_ = os.MkdirAll(gmailDir, 0o755)
	gmailPath := filepath.Join(gmailDir, "token.json")
	if err := state.WriteFileAtomic(gmailPath, tokenJSON, 0o600); err != nil {
		return fmt.Errorf("failed to save gmail token: %w", err)
	}

	fmt.Printf("Successfully saved tokens to %s and %s\n", googlePath, gmailPath)
	return nil
}

func exchangeCode(ctx context.Context, code, clientID, clientSecret, redirectURI, verifier string) (*storedToken, error) {
	data := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenRefreshURL, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, fmt.Errorf("create token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := TimeoutClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("do token request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}

	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		TokenURI     string `json:"token_uri"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		Error        string `json:"error"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("exchange response: %w", err)
	}
	if result.Error != "" {
		return nil, fmt.Errorf("google error: %s", result.Error)
	}

	return &storedToken{
		Token:        result.AccessToken,
		RefreshToken: result.RefreshToken,
		TokenURI:     tokenRefreshURL,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		Expiry:       time.Now().Add(time.Duration(result.ExpiresIn) * time.Second),
	}, nil
}

func (t *storedToken) expired() bool {
	if t.Expiry.IsZero() {
		return false
	}
	return time.Now().After(t.Expiry.Add(-30 * time.Second))
}

// GoogleTokenPath returns the path to the Google Calendar/Tasks token.
//
// revive:disable:exported
func GoogleTokenPath(secretsRoot string) string {
	return filepath.Join(secretsRoot, "google_token.json")
}

// BearerToken loads the token from secretsRoot/google_token.json, refreshes if
// expired, persists the refreshed token, and returns a valid access token string.
// Returns an error if the file is missing or refresh fails.
func BearerToken(ctx context.Context, secretsRoot string) (string, error) {
	return bearerTokenWithClient(ctx, secretsRoot, TimeoutClient)
}

// bearerTokenWithClient is the testable inner implementation.
func bearerTokenWithClient(ctx context.Context, secretsRoot string, client *http.Client) (string, error) {
	if token, ok := tryLoadTokenFromDPAPI(ctx, secretsRoot, client); ok {
		return token, nil
	}

	tok, path, err := loadTokenFromFile(secretsRoot)
	if err != nil {
		return "", err
	}

	if tok.expired() {
		if err := refreshAndSaveToken(ctx, tok, path, client); err != nil {
			return "", err
		}
	}
	return tok.Token, nil
}

func tryLoadTokenFromDPAPI(ctx context.Context, secretsRoot string, client *http.Client) (string, bool) {
	store := tokenStore(secretsRoot)
	tokenJSON, err := store.Get("google_oauth_token")
	if err != nil || tokenJSON == "" {
		return "", false
	}

	var tok storedToken
	if err := json.Unmarshal([]byte(tokenJSON), &tok); err != nil {
		return "", false
	}

	if tok.expired() {
		if tok.RefreshToken == "" {
			return "", false
		}
		if err := refreshToken(ctx, &tok, client); err != nil {
			return "", false
		}
		//nolint:gosec // RefreshToken is a secret, but we must marshal it to persist it.
		if updated, err := json.Marshal(tok); err == nil {
			if err := store.Set("google_oauth_token", string(updated)); err != nil {
				// The refreshed token is already valid for this call; secure-store
				// persistence is best-effort so transient local store issues do
				// not break long-running Google integrations.
				return tok.Token, true
			}
		}
	}
	return tok.Token, true
}

func loadTokenFromFile(secretsRoot string) (*storedToken, string, error) {
	path := GoogleTokenPath(secretsRoot)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("google_token.json not found at %s: %w", path, err)
	}

	var tok storedToken
	if err := json.Unmarshal(data, &tok); err != nil {
		return nil, "", fmt.Errorf("invalid google_token.json: %w", err)
	}
	return &tok, path, nil
}

func refreshAndSaveToken(ctx context.Context, tok *storedToken, path string, client *http.Client) error {
	if tok.RefreshToken == "" {
		return fmt.Errorf("google token expired and no refresh_token present")
	}
	if err := refreshToken(ctx, tok, client); err != nil {
		return fmt.Errorf("google token refresh: %w", err)
	}
	//nolint:gosec // RefreshToken is a secret
	if updated, err := json.Marshal(tok); err == nil {
		_ = state.WriteFileAtomic(path, updated, 0o600)
	}
	return nil
}

// refreshToken exchanges a refresh_token for a new access token, updating tok in place.
func refreshToken(ctx context.Context, tok *storedToken, client *http.Client) error {
	tokenURI := tok.TokenURI
	if tokenURI == "" {
		tokenURI = tokenRefreshURL
	}
	data := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tok.RefreshToken},
		"client_id":     {tok.ClientID},
		"client_secret": {tok.ClientSecret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURI, strings.NewReader(data.Encode()))
	if err != nil {
		return fmt.Errorf("build refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("token refresh request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response body: %w", err)
	}
	var result struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("invalid token refresh response: %w", err)
	}
	if result.Error != "" {
		return fmt.Errorf("%s", result.Error)
	}
	tok.Token = result.AccessToken
	if result.ExpiresIn > 0 {
		tok.Expiry = time.Now().Add(time.Duration(result.ExpiresIn) * time.Second)
	}
	return nil
}

type googleAPIStatusError struct {
	code    int
	message string
}

func (e *googleAPIStatusError) Error() string {
	return fmt.Sprintf("google API %d: %s", e.code, e.message)
}

// apiGet performs an authenticated GET to the given URL and decodes the JSON
// response body into dest.
func apiGet(ctx context.Context, accessToken, apiURL string, client *http.Client, dest any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, http.NoBody)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", apiURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		// Try to extract error message
		var errResp struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &errResp)
		if strings.Contains(errResp.Error.Message, "Invalid Credentials") ||
			strings.Contains(errResp.Error.Message, "401") {
			return &googleAPIStatusError{code: http.StatusUnauthorized, message: "token may be expired, run gobot reauth"}
		}
		return &googleAPIStatusError{code: resp.StatusCode, message: string(body)}
	}
	if err := json.Unmarshal(body, dest); err != nil {
		return fmt.Errorf("unmarshal response: %w", err)
	}
	return nil
}

// doGoogleRequest performs an authenticated HTTP request with a JSON body
// and decodes the JSON response into dest.
func doGoogleRequest(ctx context.Context, method, accessToken, apiURL string, body any, client *http.Client, dest any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal body: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, method, apiURL, strings.NewReader(string(payload)))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, apiURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response body: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &googleAPIStatusError{code: resp.StatusCode, message: string(respBody)}
	}
	if err := json.Unmarshal(respBody, dest); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// apiPost performs an authenticated POST with a JSON body and decodes the
// JSON response into dest.
func apiPost(ctx context.Context, accessToken, apiURL string, body any, client *http.Client, dest any) error {
	return doGoogleRequest(ctx, http.MethodPost, accessToken, apiURL, body, client, dest)
}

// apiPatch performs an authenticated PATCH with a JSON body and decodes the
// JSON response into dest.
func apiPatch(ctx context.Context, accessToken, apiURL string, body any, client *http.Client, dest any) error {
	return doGoogleRequest(ctx, http.MethodPatch, accessToken, apiURL, body, client, dest)
}
