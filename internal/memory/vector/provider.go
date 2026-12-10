package vector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// EmbeddingDimensions is the fixed Gemini output dimension used by vector
// requests and cache identities. Keeping it here prevents cache compatibility
// from drifting from the provider request.
const EmbeddingDimensions = 768

// EmbeddingProvider defines the interface for generating vector embeddings from text.
type EmbeddingProvider interface {
	Embed(ctx context.Context, text string) ([]float32, error)
}

// GeminiProvider implements EmbeddingProvider via the Gemini REST embedContent API.
// It bypasses the genai SDK's batchEmbedContents which does not support text-embedding-004.
type GeminiProvider struct {
	apiKey string
	model  string

	// baseURL and httpClient are seams for testing; they default to the real
	// Gemini endpoint and http.DefaultClient so runtime behavior is unchanged.
	baseURL    string
	httpClient *http.Client

	// requestTimeout bounds each Embed call; zero means defaultEmbedRequestTimeout.
	requestTimeout time.Duration
}

const geminiEmbedBaseURL = "https://generativelanguage.googleapis.com"

// defaultEmbedRequestTimeout bounds one whole embedContent HTTP request (headers
// and full body read). It is a compile-time default; a caller can bound it
// shorter with an earlier ctx deadline, which always wins.
const defaultEmbedRequestTimeout = 60 * time.Second

// NewGeminiProvider creates a new EmbeddingProvider using the Gemini REST API directly.
// Each Embed call is bounded by defaultEmbedRequestTimeout (60 seconds).
func NewGeminiProvider(apiKey, model string) *GeminiProvider {
	return &GeminiProvider{
		apiKey:     apiKey,
		model:      model,
		baseURL:    geminiEmbedBaseURL,
		httpClient: http.DefaultClient,
	}
}

type embedContentRequest struct {
	Content struct {
		Parts []struct {
			Text string `json:"text"`
		} `json:"parts"`
	} `json:"content"`
	OutputDimensionality int `json:"output_dimensionality"`
}

type embedContentResponse struct {
	Embedding struct {
		Values []float32 `json:"values"`
	} `json:"embedding"`
}

// Embed generates an embedding for the given text via the Gemini embedContent REST API.
func (p *GeminiProvider) Embed(ctx context.Context, text string) ([]float32, error) {
	ctx, span := otel.Tracer("gobot-strategic").Start(ctx, "gemini.embed")
	defer span.End()

	if strings.TrimSpace(text) == "" {
		err := fmt.Errorf("gemini embed: empty text")
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	body, err := p.marshalRequest(text)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	timeout := p.requestTimeout
	if timeout <= 0 {
		timeout = defaultEmbedRequestTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	url := p.buildURL()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		err = fmt.Errorf("gemini embed: create request: %w", err)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-goog-api-key", p.apiKey)

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		err = fmt.Errorf("gemini embed: http: %w", err)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	return p.parseResponse(resp, span)
}

func (p *GeminiProvider) marshalRequest(text string) ([]byte, error) {
	var req embedContentRequest
	req.Content.Parts = []struct {
		Text string `json:"text"`
	}{{Text: text}}
	req.OutputDimensionality = EmbeddingDimensions

	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("gemini embed: marshal: %w", err)
	}
	return body, nil
}

// CacheFilename returns a deterministic filesystem-safe cache filename for an
// embedding model and its fixed output dimension. The hash preserves distinct
// identities where model names normalize to the same filesystem-safe slug.
func CacheFilename(model string) string {
	slug := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, model)
	slug = strings.Trim(slug, "-")
	if slug == "" {
		slug = "model"
	}
	digest := sha256.Sum256([]byte(model))
	return fmt.Sprintf("vectors-%s-%d-%x.db", slug, EmbeddingDimensions, digest[:6])
}

func (p *GeminiProvider) buildURL() string {
	model := p.model
	if !strings.HasPrefix(model, "models/") {
		model = "models/" + model
	}
	return fmt.Sprintf("%s/v1beta/%s:embedContent", p.baseURL, model)
}

func (p *GeminiProvider) parseResponse(resp *http.Response, span trace.Span) ([]float32, error) {
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		err = fmt.Errorf("gemini embed: read response: %w", err)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		body := string(respBody)
		if p.apiKey != "" {
			body = strings.ReplaceAll(body, p.apiKey, "[REDACTED]")
		}
		err = fmt.Errorf("gemini embed content: HTTP %d: %s", resp.StatusCode, body)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	var embedResp embedContentResponse
	if err := json.Unmarshal(respBody, &embedResp); err != nil {
		err = fmt.Errorf("gemini embed: parse response: %w", err)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	if len(embedResp.Embedding.Values) == 0 {
		err = fmt.Errorf("gemini embed returned no embeddings")
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	return embedResp.Embedding.Values, nil
}
