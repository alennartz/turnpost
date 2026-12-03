// Package llamaclient uses a llama.cpp server for tokenization and embeddings.
package llamaclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"turnpost/internal/embedding"
)

const (
	maxResponseBytes     = 16 << 20
	maxEndpointFileBytes = 4096
)

// Config describes the embedding model and its credentials.
// Dimensions and TokenLimit must be positive. An empty Model uses the server
// default. An empty APIKey omits the Authorization header.
type Config struct {
	Model      string
	Dimensions int
	TokenLimit int
	APIKey     string
}

type serviceEndpoint struct {
	tokenURL     string
	embeddingURL string
}

type model struct {
	client       *http.Client
	config       Config
	endpoint     serviceEndpoint
	endpointFile string
}

// New configures the client for a llama.cpp server.
func New(baseURL string, config Config, client *http.Client) (embedding.Model, error) {
	endpoint, err := parseEndpoint(baseURL)
	if err != nil {
		return nil, err
	}
	m, err := newModel(config, client)
	if err != nil {
		return nil, err
	}
	m.endpoint = endpoint
	return m, nil
}

// NewFromEndpointFile reads the service URL from path for each operation.
// The file need not exist when NewFromEndpointFile is called.
func NewFromEndpointFile(path string, config Config, client *http.Client) (embedding.Model, error) {
	if path == "" {
		return nil, errors.New("embedding service endpoint file path is empty")
	}
	m, err := newModel(config, client)
	if err != nil {
		return nil, err
	}
	m.endpointFile = path
	return m, nil
}

func newModel(config Config, client *http.Client) (*model, error) {
	if config.Dimensions <= 0 {
		return nil, errors.New("embedding dimensions must be positive")
	}
	if config.TokenLimit <= 0 {
		return nil, errors.New("embedding token limit must be positive")
	}
	if config.APIKey != "" && !validAPIKey(config.APIKey) {
		return nil, errors.New("invalid embedding service API key")
	}
	useDefaultTransport := client == nil
	if client == nil {
		client = http.DefaultClient
	}
	safeClient := *client
	defaultTransport, defaultIsHTTP := http.DefaultTransport.(*http.Transport)
	if supplied, ok := safeClient.Transport.(*http.Transport); ok && defaultIsHTTP && supplied == defaultTransport {
		useDefaultTransport = true
	}
	if useDefaultTransport || safeClient.Transport == nil {
		var directTransport *http.Transport
		if defaultIsHTTP && defaultTransport != nil {
			directTransport = defaultTransport.Clone()
		} else {
			directTransport = &http.Transport{}
		}
		directTransport.Proxy = nil
		safeClient.Transport = directTransport
	}
	safeClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &model{client: &safeClient, config: config}, nil
}

func parseEndpoint(baseURL string) (serviceEndpoint, error) {
	base, err := url.Parse(baseURL)
	if err != nil || base == nil || (base.Scheme != "http" && base.Scheme != "https") ||
		base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || base.Opaque != "" {
		return serviceEndpoint{}, errors.New("invalid embedding service URL")
	}
	return serviceEndpoint{
		tokenURL:     base.JoinPath("tokenize").String(),
		embeddingURL: base.JoinPath("v1/embeddings").String(),
	}, nil
}

func (m *model) resolveEndpoint(ctx context.Context) (serviceEndpoint, error) {
	if m.endpointFile == "" {
		return m.endpoint, nil
	}
	if err := ctx.Err(); err != nil {
		return serviceEndpoint{}, err
	}
	info, err := os.Stat(m.endpointFile)
	if err != nil || !info.Mode().IsRegular() {
		return serviceEndpoint{}, endpointFileError(ctx, "cannot read embedding service endpoint file")
	}
	if info.Size() > maxEndpointFileBytes {
		return serviceEndpoint{}, endpointFileError(ctx, "embedding service endpoint file is too large")
	}
	file, err := os.Open(m.endpointFile)
	if err != nil {
		return serviceEndpoint{}, endpointFileError(ctx, "cannot read embedding service endpoint file")
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return serviceEndpoint{}, endpointFileError(ctx, "cannot read embedding service endpoint file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxEndpointFileBytes+1))
	if ctxErr := ctx.Err(); ctxErr != nil {
		return serviceEndpoint{}, ctxErr
	}
	if err != nil {
		return serviceEndpoint{}, errors.New("cannot read embedding service endpoint file")
	}
	if len(data) > maxEndpointFileBytes {
		return serviceEndpoint{}, errors.New("embedding service endpoint file is too large")
	}
	return parseEndpoint(strings.TrimSpace(string(data)))
}

func endpointFileError(ctx context.Context, message string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New(message)
}

func validAPIKey(key string) bool {
	if key == "" {
		return false
	}
	for _, r := range key {
		if r <= ' ' || r >= 127 {
			return false
		}
	}
	return true
}

func (m *model) TokenLimit() int { return m.config.TokenLimit }

type tokenID int32

func (id *tokenID) UnmarshalJSON(data []byte) error {
	value, err := strconv.ParseInt(string(data), 10, 32)
	if err != nil || value < 0 {
		return errors.New("invalid token ID")
	}
	*id = tokenID(value)
	return nil
}

func validateInput(ctx context.Context, text string) error {
	if ctx == nil {
		return errors.New("embedding context is nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !utf8.ValidString(text) {
		return errors.New("embedding text is not valid UTF-8")
	}
	return nil
}

func (m *model) CountTokens(ctx context.Context, text string) (int, error) {
	if err := validateInput(ctx, text); err != nil {
		return 0, err
	}
	endpoint, err := m.resolveEndpoint(ctx)
	if err != nil {
		return 0, err
	}
	return m.countTokens(ctx, endpoint, text)
}

func (m *model) countTokens(ctx context.Context, endpoint serviceEndpoint, text string) (int, error) {
	request := struct {
		Content      string `json:"content"`
		AddSpecial   bool   `json:"add_special"`
		ParseSpecial bool   `json:"parse_special"`
	}{Content: text, AddSpecial: true, ParseSpecial: true}
	data, err := m.post(ctx, endpoint.tokenURL, request)
	if err != nil {
		return 0, err
	}
	var response struct {
		Tokens []tokenID `json:"tokens"`
	}
	if json.Unmarshal(data, &response) != nil || response.Tokens == nil {
		return 0, errors.New("invalid tokenization response")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return len(response.Tokens), nil
}

func (m *model) Embed(ctx context.Context, text string) ([]float32, error) {
	if err := validateInput(ctx, text); err != nil {
		return nil, err
	}
	endpoint, err := m.resolveEndpoint(ctx)
	if err != nil {
		return nil, err
	}
	count, err := m.countTokens(ctx, endpoint, text)
	if err != nil {
		return nil, err
	}
	if limit := m.TokenLimit(); count > limit {
		return nil, fmt.Errorf("embedding input has %d tokens, exceeding the limit of %d", count, limit)
	}
	request := struct {
		Input          string `json:"input"`
		EncodingFormat string `json:"encoding_format"`
		Model          string `json:"model,omitempty"`
	}{Input: text, EncodingFormat: "float", Model: m.config.Model}
	data, err := m.post(ctx, endpoint.embeddingURL, request)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data []struct {
			Index     *int       `json:"index"`
			Embedding []*float64 `json:"embedding"`
		} `json:"data"`
		Usage *struct {
			PromptTokens *int `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(data, &response) != nil || len(response.Data) != 1 ||
		response.Data[0].Index == nil || *response.Data[0].Index != 0 ||
		response.Usage == nil || response.Usage.PromptTokens == nil {
		return nil, errors.New("invalid embedding response")
	}
	if *response.Usage.PromptTokens != count {
		return nil, errors.New("embedding prompt token count does not match tokenization")
	}
	vector, err := normalize(response.Data[0].Embedding, m.config.Dimensions)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return vector, nil
}

func normalize(values []*float64, dimensions int) ([]float32, error) {
	if len(values) != dimensions {
		return nil, errors.New("invalid embedding dimensions")
	}
	var scale float64
	for _, value := range values {
		if value == nil || math.IsNaN(*value) || math.IsInf(*value, 0) {
			return nil, errors.New("invalid embedding component")
		}
		scale = math.Max(scale, math.Abs(*value))
	}
	if scale == 0 {
		return nil, errors.New("embedding has zero norm")
	}
	var squared float64
	for _, value := range values {
		scaled := *value / scale
		squared += scaled * scaled
	}
	norm := math.Sqrt(squared)
	vector := make([]float32, len(values))
	for i, value := range values {
		vector[i] = float32((*value / scale) / norm)
	}
	return vector, nil
}

func (m *model) post(ctx context.Context, endpoint string, body any) ([]byte, error) {
	if ctx == nil {
		return nil, errors.New("embedding context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, errors.New("cannot encode embedding service request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("cannot create embedding service request")
	}
	req.Header.Set("Content-Type", "application/json")
	if m.config.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.config.APIKey)
	}
	response, err := m.client.Do(req)
	if err != nil {
		return nil, requestError(ctx, err)
	}
	defer response.Body.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("embedding service returned HTTP %d", response.StatusCode)
	}
	if response.ContentLength > maxResponseBytes {
		return nil, errors.New("embedding service response is too large")
	}
	data, err = io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return nil, requestError(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(data) > maxResponseBytes {
		return nil, errors.New("embedding service response is too large")
	}
	return data, nil
}

func requestError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return errors.New("embedding service request failed")
}
