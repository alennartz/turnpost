package llamaclient_test

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"turnpost/internal/embedding"
	"turnpost/internal/llamaclient"
)

const (
	modelTokenLimit = 8192
	modelDimensions = 384
	testAPIKey      = "customer-configured-test-key"
	largeResponse   = 64 << 20
)

func testConfig() llamaclient.Config {
	return llamaclient.Config{Dimensions: modelDimensions, TokenLimit: modelTokenLimit, APIKey: testAPIKey}
}

type serviceResponse struct {
	status int
	body   []byte
}

type embeddingService struct {
	text             string
	model            string
	apiKey           string
	tokens           int
	promptTokens     int
	vector           []float32
	tokenReply       func(withPieces bool) serviceResponse
	embeddingReply   func(format string) serviceResponse
	oversizedPath    string
	oversizedChunked bool
	blockedPath      string
	blockBody        bool
	started          chan struct{}
	canceled         chan struct{}
	release          chan struct{}
}

func newEmbeddingService(text string, tokens int) *embeddingService {
	vector := make([]float32, modelDimensions)
	vector[0], vector[1] = 3, -4
	return &embeddingService{
		text:         text,
		apiKey:       testAPIKey,
		tokens:       tokens,
		promptTokens: tokens,
		vector:       vector,
	}
}

func jsonBytes(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

func tokenResponse(count int, withPieces bool) []byte {
	if withPieces {
		tokens := make([]map[string]any, count)
		for i := range tokens {
			tokens[i] = map[string]any{"id": i + 1, "piece": "x"}
		}
		return jsonBytes(map[string]any{"tokens": tokens})
	}
	tokens := make([]int, count)
	for i := range tokens {
		tokens[i] = i + 1
	}
	return jsonBytes(map[string]any{"tokens": tokens})
}

func encodedVector(vector []float32, format string) any {
	if format != "base64" {
		return vector
	}
	bytes := make([]byte, len(vector)*4)
	for i, value := range vector {
		binary.LittleEndian.PutUint32(bytes[i*4:], math.Float32bits(value))
	}
	return base64.StdEncoding.EncodeToString(bytes)
}

func embeddingResponse(vector []float32, format string, usage any) []byte {
	response := map[string]any{
		"object": "list",
		"model":  "test-model",
		"data": []any{map[string]any{
			"object":    "embedding",
			"index":     0,
			"embedding": encodedVector(vector, format),
		}},
	}
	if usage != nil {
		response["usage"] = usage
	}
	return jsonBytes(response)
}

func (s *embeddingService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !hasExpectedAuthorization(r.Header, s.apiKey) ||
		r.Header.Get("X-Test-Client") != "configured" {
		http.Error(w, "invalid method or credentials", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}

	var response serviceResponse
	switch r.URL.Path {
	case "/tokenize":
		var request struct {
			Content      *string `json:"content"`
			AddSpecial   *bool   `json:"add_special"`
			ParseSpecial *bool   `json:"parse_special"`
			WithPieces   bool    `json:"with_pieces"`
		}
		if json.Unmarshal(body, &request) != nil || request.Content == nil || *request.Content != s.text ||
			request.AddSpecial == nil || !*request.AddSpecial || request.ParseSpecial == nil || !*request.ParseSpecial {
			http.Error(w, "invalid tokenization request", http.StatusBadRequest)
			return
		}
		response = serviceResponse{body: tokenResponse(s.tokens, request.WithPieces)}
		if s.tokenReply != nil {
			response = s.tokenReply(request.WithPieces)
		}
	case "/v1/embeddings":
		var request struct {
			Input          json.RawMessage `json:"input"`
			EncodingFormat string          `json:"encoding_format"`
			Model          json.RawMessage `json:"model"`
		}
		if json.Unmarshal(body, &request) != nil || !containsOnlyText(request.Input, s.text) ||
			!matchesModel(request.Model, s.model) ||
			(request.EncodingFormat != "" && request.EncodingFormat != "float" && request.EncodingFormat != "base64") {
			http.Error(w, "invalid embedding request", http.StatusBadRequest)
			return
		}
		response = serviceResponse{body: embeddingResponse(s.vector, request.EncodingFormat, map[string]any{
			"prompt_tokens": s.promptTokens,
			"total_tokens":  s.promptTokens,
		})}
		if s.embeddingReply != nil {
			response = s.embeddingReply(request.EncodingFormat)
		}
	default:
		http.NotFound(w, r)
		return
	}

	if r.URL.Path == s.blockedPath {
		if s.blockBody {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"`)
			w.(http.Flusher).Flush()
		}
		select {
		case s.started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
			select {
			case s.canceled <- struct{}{}:
			default:
			}
		case <-s.release:
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if response.status == 0 {
		response.status = http.StatusOK
	}
	if r.URL.Path == s.oversizedPath {
		writeOversizedResponse(w, response, s.oversizedChunked)
		return
	}
	w.WriteHeader(response.status)
	_, _ = w.Write(response.body)
}

func hasExpectedAuthorization(headers http.Header, apiKey string) bool {
	if apiKey == "" {
		return len(headers.Values("Authorization")) == 0
	}
	return headers.Get("Authorization") == "Bearer "+apiKey
}

func matchesModel(input json.RawMessage, want string) bool {
	if want == "" {
		return input == nil
	}
	var name string
	return json.Unmarshal(input, &name) == nil && name == want
}

func containsOnlyText(input json.RawMessage, want string) bool {
	var text *string
	if json.Unmarshal(input, &text) == nil {
		return text != nil && *text == want
	}
	var texts []*string
	return json.Unmarshal(input, &texts) == nil && len(texts) == 1 && texts[0] != nil && *texts[0] == want
}

func writeOversizedResponse(w http.ResponseWriter, response serviceResponse, chunked bool) {
	body := strings.TrimSpace(string(response.body))
	if !strings.HasSuffix(body, "}") {
		panic("oversized response needs a JSON object")
	}
	prefix := body[:len(body)-1] + `,"padding":"`
	const suffix = `"}`
	if !chunked {
		w.Header().Set("Content-Length", strconv.Itoa(len(prefix)+largeResponse+len(suffix)))
	}
	w.WriteHeader(response.status)
	if _, err := io.WriteString(w, prefix); err != nil {
		return
	}
	if chunked {
		w.(http.Flusher).Flush()
	}
	padding := strings.Repeat("x", 32<<10)
	for remaining := largeResponse; remaining > 0; remaining -= len(padding) {
		if _, err := io.WriteString(w, padding); err != nil {
			return
		}
	}
	_, _ = io.WriteString(w, suffix)
}

type clientTransport struct {
	next http.RoundTripper
}

func (t clientTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("X-Test-Client", "configured")
	return t.next.RoundTrip(request)
}

func newTestServer(t *testing.T, service *embeddingService) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(service)
	t.Cleanup(server.Close)
	client := server.Client()
	client.Transport = clientTransport{next: client.Transport}
	return server
}

func newTestModel(t *testing.T, service *embeddingService) (embedding.Model, *httptest.Server) {
	t.Helper()
	server := newTestServer(t, service)
	return modelAtEndpoint(t, server.URL, false, testConfig(), server.Client()), server
}

func modelAtEndpoint(t *testing.T, endpoint string, fromFile bool, config llamaclient.Config, client *http.Client) embedding.Model {
	t.Helper()
	var (
		model embedding.Model
		err   error
	)
	if fromFile {
		path := filepath.Join(t.TempDir(), "endpoint")
		mustReplaceEndpoint(t, path, endpoint+"\n")
		model, err = llamaclient.NewFromEndpointFile(path, config, client)
	} else {
		model, err = llamaclient.New(endpoint, config, client)
	}
	if err != nil {
		t.Fatalf("configure model: %v", err)
	}
	return model
}

func assertNormalizedVector(t *testing.T, got, source []float32) {
	t.Helper()
	if len(got) != len(source) {
		t.Fatalf("embedding has %d dimensions; want %d", len(got), len(source))
	}
	var sourceSquared, gotSquared float64
	for _, value := range source {
		sourceSquared += float64(value) * float64(value)
	}
	sourceNorm := math.Sqrt(sourceSquared)
	for i, value := range got {
		v := float64(value)
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("embedding[%d] is not finite: %v", i, value)
		}
		want := float64(source[i]) / sourceNorm
		if math.Abs(v-want) > 1e-5 {
			t.Fatalf("embedding[%d] = %g; want normalized value %g", i, value, want)
		}
		gotSquared += v * v
	}
	if math.Abs(gotSquared-1) > 1e-5 {
		t.Fatalf("embedding squared norm = %g; want 1", gotSquared)
	}
}

func TestCustomModelWithoutAuthentication(t *testing.T) {
	const text = "a message"
	config := llamaclient.Config{Model: "custom-embed", Dimensions: 3, TokenLimit: 7}
	tests := []struct {
		name    string
		tokens  int
		vector  []float32
		wantErr bool
	}{
		{name: "at configured limit", tokens: 7, vector: []float32{3, 0, -4}},
		{name: "over configured limit", tokens: 8, vector: []float32{3, 0, -4}, wantErr: true},
		{name: "unexpected dimensions", tokens: 7, vector: []float32{3, -4}, wantErr: true},
	}
	for _, fromFile := range []bool{false, true} {
		for _, tt := range tests {
			t.Run(fmt.Sprintf("file=%t/%s", fromFile, tt.name), func(t *testing.T) {
				service := newEmbeddingService(text, tt.tokens)
				service.model = "custom-embed"
				service.apiKey = ""
				service.vector = tt.vector
				server := newTestServer(t, service)
				model := modelAtEndpoint(t, server.URL, fromFile, config, server.Client())
				if got := model.TokenLimit(); got != config.TokenLimit {
					t.Fatalf("TokenLimit = %d; want %d", got, config.TokenLimit)
				}
				ctx := context.Background()
				if count, err := model.CountTokens(ctx, text); err != nil || count != tt.tokens {
					t.Fatalf("CountTokens = %d, %v; want %d", count, err, tt.tokens)
				}
				vector, err := model.Embed(ctx, text)
				if tt.wantErr {
					if err == nil {
						t.Fatal("Embed accepted an invalid input or vector")
					}
					return
				}
				if err != nil {
					t.Fatalf("Embed: %v", err)
				}
				assertNormalizedVector(t, vector, tt.vector)
			})
		}
	}
}

func TestCountTokensUsesFullServiceTokenization(t *testing.T) {
	tests := []struct {
		name   string
		text   string
		tokens int
	}{
		{name: "empty text with specials", text: "", tokens: 2},
		{name: "raw Unicode and special text", text: "  café 🦊\n[CLS] query: [SEP]  ", tokens: 7},
		{name: "at limit", text: "at the limit", tokens: modelTokenLimit},
		{name: "over limit", text: "the tokenizer expands this", tokens: modelTokenLimit + 93},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model, _ := newTestModel(t, newEmbeddingService(tt.text, tt.tokens))
			if got := model.TokenLimit(); got != modelTokenLimit {
				t.Fatalf("TokenLimit = %d; want %d", got, modelTokenLimit)
			}
			got, err := model.CountTokens(context.Background(), tt.text)
			if err != nil || got != tt.tokens {
				t.Fatalf("CountTokens = %d, %v; want %d", got, err, tt.tokens)
			}
		})
	}
}

func TestEmbedReturnsNormalizedServiceVector(t *testing.T) {
	large := make([]float32, modelDimensions)
	large[0], large[1] = 1e30, -1e30
	small := make([]float32, modelDimensions)
	small[0], small[1] = 1e-30, -1e-30
	tests := []struct {
		name   string
		text   string
		tokens int
		vector []float32
	}{
		{name: "raw text", text: "  café 🦊\n[CLS] query: [SEP]  ", tokens: 7},
		{name: "at limit", text: "full budget", tokens: modelTokenLimit},
		{name: "large finite values", text: "large", tokens: 4, vector: large},
		{name: "small finite values", text: "small", tokens: 4, vector: small},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := newEmbeddingService(tt.text, tt.tokens)
			if tt.vector != nil {
				service.vector = tt.vector
			}
			model, _ := newTestModel(t, service)
			got, err := model.Embed(context.Background(), tt.text)
			if err != nil {
				t.Fatalf("Embed: %v", err)
			}
			assertNormalizedVector(t, got, service.vector)
		})
	}
}

func TestEmbedRejectsOversizedOrTruncatedInput(t *testing.T) {
	tests := []struct {
		name         string
		tokens       int
		promptTokens int
	}{
		{name: "over limit even when counts match", tokens: modelTokenLimit + 1, promptTokens: modelTokenLimit + 1},
		{name: "over limit and truncated", tokens: modelTokenLimit + 1, promptTokens: modelTokenLimit},
		{name: "at limit but truncated", tokens: modelTokenLimit, promptTokens: modelTokenLimit - 1},
		{name: "shorter prompt", tokens: 7, promptTokens: 6},
		{name: "longer prompt", tokens: 7, promptTokens: 8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := newEmbeddingService("text with service-defined token count", tt.tokens)
			service.promptTokens = tt.promptTokens
			model, _ := newTestModel(t, service)
			if _, err := model.Embed(context.Background(), service.text); err == nil {
				t.Fatal("Embed accepted an oversized input or mismatched prompt token count")
			}
		})
	}
}

func TestCountTokensRejectsMalformedResponses(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "empty body", body: ""},
		{name: "invalid JSON", body: `{"tokens":[1,`},
		{name: "missing tokens", body: `{}`},
		{name: "null tokens", body: `{"tokens":null}`},
		{name: "tokens are not an array", body: `{"tokens":"1,2"}`},
		{name: "invalid token", body: `{"tokens":[1,"not a token"]}`},
		{name: "null token", body: `{"tokens":[1,null]}`},
		{name: "trailing JSON", body: `{"tokens":[1,2]} {}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := newEmbeddingService("text", 2)
			service.tokenReply = func(bool) serviceResponse { return serviceResponse{body: []byte(tt.body)} }
			model, _ := newTestModel(t, service)
			if _, err := model.CountTokens(context.Background(), service.text); err == nil {
				t.Fatal("CountTokens accepted a malformed response")
			}
			if _, err := model.Embed(context.Background(), service.text); err == nil {
				t.Fatal("Embed accepted a malformed tokenization response")
			}
		})
	}
}

func TestEmbedRejectsInvalidVectors(t *testing.T) {
	short := make([]float32, modelDimensions-1)
	short[0] = 1
	long := make([]float32, modelDimensions+1)
	long[0] = 1
	tests := []struct {
		name   string
		vector []float32
	}{
		{name: "too few dimensions", vector: short},
		{name: "too many dimensions", vector: long},
		{name: "zero vector", vector: make([]float32, modelDimensions)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := newEmbeddingService("text", 7)
			service.vector = tt.vector
			model, _ := newTestModel(t, service)
			if _, err := model.Embed(context.Background(), service.text); err == nil {
				t.Fatal("Embed accepted an invalid vector")
			}
		})
	}
}

func TestEmbedRejectsMalformedResponses(t *testing.T) {
	validVector := newEmbeddingService("", 7).vector
	vectorJSON := string(jsonBytes(validVector))
	bodyWithVector := func(vector string) string {
		return fmt.Sprintf(`{"data":[{"index":0,"embedding":%s}],"usage":{"prompt_tokens":7}}`, vector)
	}
	cases := []struct {
		name  string
		reply func(format string) []byte
	}{
		{name: "empty body", reply: func(string) []byte { return nil }},
		{name: "invalid JSON", reply: func(string) []byte { return []byte(`{"data":[`) }},
		{name: "missing data", reply: func(string) []byte { return []byte(`{"usage":{"prompt_tokens":7}}`) }},
		{name: "null data", reply: func(string) []byte { return []byte(`{"data":null,"usage":{"prompt_tokens":7}}`) }},
		{name: "empty data", reply: func(string) []byte { return []byte(`{"data":[],"usage":{"prompt_tokens":7}}`) }},
		{name: "multiple results", reply: func(string) []byte {
			return []byte(fmt.Sprintf(`{"data":[{"index":0,"embedding":%s},{"index":1,"embedding":%s}],"usage":{"prompt_tokens":7}}`, vectorJSON, vectorJSON))
		}},
		{name: "missing vector", reply: func(string) []byte {
			return []byte(`{"data":[{"index":0}],"usage":{"prompt_tokens":7}}`)
		}},
		{name: "null vector", reply: func(string) []byte { return []byte(bodyWithVector(`null`)) }},
		{name: "null component", reply: func(string) []byte {
			return []byte(bodyWithVector(`[null,` + strings.Repeat(`0,`, modelDimensions-2) + `1]`))
		}},
		{name: "string component", reply: func(string) []byte {
			return []byte(bodyWithVector(`["NaN",` + strings.Repeat(`0,`, modelDimensions-2) + `1]`))
		}},
		{name: "non-finite number", reply: func(string) []byte {
			return []byte(bodyWithVector(`[1e9999,` + strings.Repeat(`0,`, modelDimensions-2) + `1]`))
		}},
		{name: "missing usage", reply: func(format string) []byte {
			return embeddingResponse(validVector, format, nil)
		}},
		{name: "missing prompt token count", reply: func(format string) []byte {
			return embeddingResponse(validVector, format, map[string]any{"total_tokens": 7})
		}},
		{name: "null prompt token count", reply: func(format string) []byte {
			return embeddingResponse(validVector, format, map[string]any{"prompt_tokens": nil, "total_tokens": 7})
		}},
		{name: "trailing JSON", reply: func(format string) []byte {
			return append(embeddingResponse(validVector, format, map[string]any{"prompt_tokens": 7}), []byte(` {}`)...)
		}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			service := newEmbeddingService("text", 7)
			service.embeddingReply = func(format string) serviceResponse { return serviceResponse{body: tt.reply(format)} }
			model, _ := newTestModel(t, service)
			if _, err := model.Embed(context.Background(), service.text); err == nil {
				t.Fatal("Embed accepted a malformed response")
			}
		})
	}
}

func TestServiceFailuresReachCaller(t *testing.T) {
	operations := []struct {
		name string
		path string
		call func(context.Context, embedding.Model, string) error
	}{
		{name: "count tokens", path: "/tokenize", call: func(ctx context.Context, model embedding.Model, text string) error {
			_, err := model.CountTokens(ctx, text)
			return err
		}},
		{name: "embed tokenization", path: "/tokenize", call: func(ctx context.Context, model embedding.Model, text string) error {
			_, err := model.Embed(ctx, text)
			return err
		}},
		{name: "embed inference", path: "/v1/embeddings", call: func(ctx context.Context, model embedding.Model, text string) error {
			_, err := model.Embed(ctx, text)
			return err
		}},
	}
	for _, operation := range operations {
		for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
			t.Run(fmt.Sprintf("%s/status %d", operation.name, status), func(t *testing.T) {
				service := newEmbeddingService("text", 7)
				response := serviceResponse{status: status, body: jsonBytes(map[string]any{
					"error": map[string]any{"message": "rejected key " + testAPIKey},
				})}
				if operation.path == "/tokenize" {
					service.tokenReply = func(bool) serviceResponse { return response }
				} else {
					service.embeddingReply = func(string) serviceResponse { return response }
				}
				model, _ := newTestModel(t, service)
				err := operation.call(context.Background(), model, service.text)
				if err == nil {
					t.Fatal("service failure was not returned")
				}
				if strings.Contains(err.Error(), testAPIKey) {
					t.Fatal("error exposed the configured API key")
				}
			})
		}
	}
}

func TestConstructorsRejectInvalidConfig(t *testing.T) {
	tests := []struct {
		name   string
		config llamaclient.Config
	}{
		{name: "zero dimensions", config: llamaclient.Config{Dimensions: 0, TokenLimit: 7}},
		{name: "negative dimensions", config: llamaclient.Config{Dimensions: -1, TokenLimit: 7}},
		{name: "zero token limit", config: llamaclient.Config{Dimensions: 3, TokenLimit: 0}},
		{name: "negative token limit", config: llamaclient.Config{Dimensions: 3, TokenLimit: -1}},
		{name: "space in API key", config: llamaclient.Config{Dimensions: 3, TokenLimit: 7, APIKey: " "}},
		{name: "newline in API key", config: llamaclient.Config{Dimensions: 3, TokenLimit: 7, APIKey: "key\r\ninjected-header: value"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := llamaclient.New("http://localhost:8080", tt.config, nil); err == nil {
				t.Error("New accepted invalid configuration")
			}
			path := filepath.Join(t.TempDir(), "endpoint")
			if _, err := llamaclient.NewFromEndpointFile(path, tt.config, nil); err == nil {
				t.Error("NewFromEndpointFile accepted invalid configuration")
			}
		})
	}
}

func TestRedirectDoesNotDiscloseTheAPIKey(t *testing.T) {
	received := make(chan string, 2)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Get("Authorization")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	model, err := llamaclient.New(source.URL, testConfig(), source.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := model.CountTokens(context.Background(), "text"); err == nil {
		t.Error("CountTokens accepted a redirected service failure")
	}
	if _, err := model.Embed(context.Background(), "text"); err == nil {
		t.Error("Embed accepted a redirected service failure")
	}
	for {
		select {
		case authorization := <-received:
			if strings.Contains(authorization, testAPIKey) {
				t.Fatal("redirect disclosed the configured API key")
			}
		default:
			return
		}
	}
}

func TestUnavailableServiceReturnsErrors(t *testing.T) {
	service := newEmbeddingService("text", 7)
	model, server := newTestModel(t, service)
	server.Close()
	if _, err := model.CountTokens(context.Background(), service.text); err == nil {
		t.Error("CountTokens accepted an unavailable service")
	}
	if _, err := model.Embed(context.Background(), service.text); err == nil {
		t.Error("Embed accepted an unavailable service")
	}
}

func TestOversizedServiceResponsesAreRejected(t *testing.T) {
	for _, path := range []string{"/tokenize", "/v1/embeddings"} {
		for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
			for _, chunked := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/status %d/chunked=%t", path, status, chunked), func(t *testing.T) {
					service := newEmbeddingService("text", 7)
					service.oversizedPath = path
					service.oversizedChunked = chunked
					if status != http.StatusOK {
						response := serviceResponse{status: status, body: jsonBytes(map[string]any{"error": testAPIKey})}
						if path == "/tokenize" {
							service.tokenReply = func(bool) serviceResponse { return response }
						} else {
							service.embeddingReply = func(string) serviceResponse { return response }
						}
					}
					model, _ := newTestModel(t, service)
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					var err error
					if path == "/tokenize" {
						_, err = model.CountTokens(ctx, service.text)
					} else {
						_, err = model.Embed(ctx, service.text)
					}
					if err == nil || errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("oversized response error = %v", err)
					}
					if len(err.Error()) > 64<<10 || strings.Contains(err.Error(), testAPIKey) {
						t.Fatal("oversized response produced an unsafe error")
					}
				})
			}
		}
	}
}

func TestCanceledContextsReturnTheirErrors(t *testing.T) {
	model, _ := newTestModel(t, newEmbeddingService("text", 7))
	for _, deadline := range []bool{false, true} {
		t.Run(fmt.Sprintf("deadline=%t", deadline), func(t *testing.T) {
			var ctx context.Context
			var cancel context.CancelFunc
			want := context.Canceled
			if deadline {
				ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				want = context.DeadlineExceeded
			} else {
				ctx, cancel = context.WithCancel(context.Background())
				cancel()
			}
			defer cancel()
			if _, err := model.CountTokens(ctx, "text"); !errors.Is(err, want) {
				t.Errorf("CountTokens error = %v; want %v", err, want)
			}
			if _, err := model.Embed(ctx, "text"); !errors.Is(err, want) {
				t.Errorf("Embed error = %v; want %v", err, want)
			}
		})
	}
}

func TestCancellationInterruptsInFlightRequests(t *testing.T) {
	operations := []struct {
		name string
		path string
		call func(context.Context, embedding.Model, string) error
	}{
		{name: "count tokens", path: "/tokenize", call: func(ctx context.Context, model embedding.Model, text string) error {
			_, err := model.CountTokens(ctx, text)
			return err
		}},
		{name: "embed tokenization", path: "/tokenize", call: func(ctx context.Context, model embedding.Model, text string) error {
			_, err := model.Embed(ctx, text)
			return err
		}},
		{name: "embed inference", path: "/v1/embeddings", call: func(ctx context.Context, model embedding.Model, text string) error {
			_, err := model.Embed(ctx, text)
			return err
		}},
	}
	for _, operation := range operations {
		for _, blockBody := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/response body=%t", operation.name, blockBody), func(t *testing.T) {
				service := newEmbeddingService("text", 7)
				service.blockedPath = operation.path
				service.blockBody = blockBody
				service.started = make(chan struct{}, 1)
				service.canceled = make(chan struct{}, 1)
				service.release = make(chan struct{})
				defer close(service.release)
				model, _ := newTestModel(t, service)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				result := make(chan error, 1)
				go func() { result <- operation.call(ctx, model, service.text) }()
				select {
				case <-service.started:
				case <-time.After(10 * time.Second):
					t.Fatal("service did not receive the request")
				}
				cancel()
				select {
				case err := <-result:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("request error = %v; want context.Canceled", err)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("request did not return after cancellation")
				}
				select {
				case <-service.canceled:
				case <-time.After(10 * time.Second):
					t.Fatal("service request was not canceled")
				}
			})
		}
	}
}
