package vector

import "net/http"

// SetGeminiHTTPClient installs a client for provider tests.
func SetGeminiHTTPClient(p *GeminiProvider, client *http.Client) {
	p.httpClient = client
}
