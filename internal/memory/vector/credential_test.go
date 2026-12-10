package vector_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/allthingscode/gobot/internal/memory/vector"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestGeminiProvider_CredentialSafety(t *testing.T) {
	const key = "synthetic-gemini-credential-123"
	sentinel := errors.New("synthetic transport failure")
	for _, tc := range []struct {
		name     string
		response bool
	}{
		{name: "transport"},
		{name: "response_echo", response: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Ensure the test span is sampled regardless of the ambient OTel configuration.
			t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
			recorder := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			oldProvider := otel.GetTracerProvider()
			otel.SetTracerProvider(tp)
			defer otel.SetTracerProvider(oldProvider)
			defer func() { _ = tp.Shutdown(context.Background()) }()

			var logs bytes.Buffer
			oldLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(oldLogger)

			called := false
			p := vector.NewGeminiProvider(key, "model")
			vector.SetGeminiHTTPClient(p, credentialClient(t, key, sentinel, tc.response, &called))
			_, err := p.Embed(context.Background(), "input")
			if !called || err == nil {
				t.Fatalf("called = %v, error = %v; want request and error", called, err)
			}
			if !tc.response && !errors.Is(err, sentinel) {
				t.Errorf("transport error lost sentinel: %v", err)
			}
			assertCredentialOutputs(t, recorder, err, &logs, key)
			if tc.response && !strings.Contains(err.Error(), "server echoed [REDACTED]") {
				t.Errorf("response error did not retain redacted detail: %v", err)
			}
		})
	}
}

func assertCredentialOutputs(t *testing.T, recorder *tracetest.SpanRecorder, err error, logs *bytes.Buffer, key string) {
	t.Helper()
	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1", len(spans))
	}
	for name, value := range map[string]string{
		"error":                            err.Error(),
		"span status":                      spans[0].Status().Description,
		"span events and event attributes": fmt.Sprint(spans[0].Events()),
		"span attributes":                  fmt.Sprint(spans[0].Attributes()),
		"logs":                             logs.String(),
	} {
		if strings.Contains(value, key) {
			t.Errorf("%s exposes credential", name)
		}
	}
}

func credentialClient(t *testing.T, key string, sentinel error, response bool, called *bool) *http.Client {
	t.Helper()
	return &http.Client{Transport: r051Transport(func(req *http.Request) (*http.Response, error) {
		*called = true
		if got := req.Header.Get("x-goog-api-key"); got != key {
			t.Errorf("header = %q, want synthetic key", got)
		}
		if strings.Contains(req.URL.String(), key) || strings.Contains(req.URL.RawQuery, key) {
			t.Error("request URL exposes credential")
		}
		if !response {
			return nil, sentinel
		}
		return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader("server echoed " + key)), Header: make(http.Header)}, nil
	})}
}
