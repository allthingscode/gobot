package vector_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/allthingscode/gobot/internal/memory/vector"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type r051Transport func(*http.Request) (*http.Response, error)

func (f r051Transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGeminiProvider_Embed_RedactsCredentialErrors(t *testing.T) {
	const key = "synthetic-gemini-key"
	sentinel := errors.New("transport failure")
	for _, tc := range []struct {
		name         string
		transport    r051Transport
		wantSentinel bool
	}{
		{"transport", func(*http.Request) (*http.Response, error) { return nil, sentinel }, true},
		{"response", func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader("credential: " + key)), Header: make(http.Header)}, nil
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Ensure the test span is sampled regardless of the ambient OTel configuration.
			t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
			recorder := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			old := otel.GetTracerProvider()
			otel.SetTracerProvider(tp)
			defer otel.SetTracerProvider(old)
			defer func() { _ = tp.Shutdown(context.Background()) }()
			p := vector.NewGeminiProvider(key, "model")
			vector.SetGeminiHTTPClient(p, &http.Client{Transport: tc.transport})
			_, err := p.Embed(context.Background(), "synthetic input")
			assertR051Error(t, err, key, sentinel, tc.wantSentinel)
			assertR051Span(t, recorder, key)
		})
	}
}

func assertR051Error(t *testing.T, err error, key string, sentinel error, wantSentinel bool) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), key) {
		t.Error("error exposes credential")
	}
	if wantSentinel && !errors.Is(err, sentinel) {
		t.Errorf("error lost sentinel: %v", err)
	}
}

func assertR051Span(t *testing.T, recorder *tracetest.SpanRecorder, key string) {
	t.Helper()
	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("got %d ended spans, want 1", len(spans))
	}
	if strings.Contains(spans[0].Status().Description, key) || strings.Contains(fmt.Sprint(spans[0].Events()), key) {
		t.Error("span exposes credential")
	}
}
