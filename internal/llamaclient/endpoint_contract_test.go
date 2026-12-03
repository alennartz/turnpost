package llamaclient_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"turnpost/internal/embedding"
	"turnpost/internal/llamaclient"
)

func replaceEndpoint(path, endpoint string) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".endpoint-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := io.WriteString(file, endpoint); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func mustReplaceEndpoint(t *testing.T, path, endpoint string) {
	t.Helper()
	if err := replaceEndpoint(path, endpoint); err != nil {
		t.Fatalf("replace endpoint: %v", err)
	}
}

func endpointModel(t *testing.T, path string, server *httptest.Server) embedding.Model {
	t.Helper()
	client := server.Client()
	client.Transport = clientTransport{next: client.Transport}
	model, err := llamaclient.NewFromEndpointFile(path, testAPIKey, client)
	if err != nil {
		t.Fatalf("NewFromEndpointFile: %v", err)
	}
	return model
}

func TestEndpointFileChangesAndRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "endpoint")
	const text = "a message"
	first := newEmbeddingService(text, 7)
	second := newEmbeddingService(text, 9)
	second.vector[0], second.vector[1], second.vector[2] = 0, 0, 5
	firstServer := httptest.NewServer(first)
	defer firstServer.Close()
	secondServer := httptest.NewServer(second)
	defer secondServer.Close()
	model := endpointModel(t, path, firstServer)
	if model.TokenLimit() != modelTokenLimit {
		t.Fatalf("TokenLimit = %d; want %d", model.TokenLimit(), modelTokenLimit)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := model.CountTokens(ctx, text); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled CountTokens error = %v", err)
	}
	if _, err := model.Embed(ctx, text); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Embed error = %v", err)
	}
	assertEndpointFailure(t, model, text)

	mustReplaceEndpoint(t, path, "http://user:"+testAPIKey+"@localhost\n")
	assertEndpointFailure(t, model, text)
	mustReplaceEndpoint(t, path, "  "+firstServer.URL+"  \n")
	assertEndpointResult(t, model, first)
	mustReplaceEndpoint(t, path, secondServer.URL+"\n")
	assertEndpointResult(t, model, second)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	assertEndpointFailure(t, model, text)
	mustReplaceEndpoint(t, path, firstServer.URL+"\n")
	assertEndpointResult(t, model, first)
}

func assertEndpointFailure(t *testing.T, model embedding.Model, text string) {
	t.Helper()
	_, countErr := model.CountTokens(context.Background(), text)
	_, embedErr := model.Embed(context.Background(), text)
	for _, err := range []error{countErr, embedErr} {
		if err == nil {
			t.Fatal("operation accepted a missing or invalid endpoint")
		}
		if strings.Contains(err.Error(), testAPIKey) {
			t.Fatal("endpoint error exposed the configured API key")
		}
	}
}

func assertEndpointResult(t *testing.T, model embedding.Model, service *embeddingService) {
	t.Helper()
	count, err := model.CountTokens(context.Background(), service.text)
	if err != nil || count != service.tokens {
		t.Fatalf("CountTokens = %d, %v; want %d", count, err, service.tokens)
	}
	vector, err := model.Embed(context.Background(), service.text)
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	assertNormalizedVector(t, vector, service.vector)
}

func TestEmbedUsesOneEndpointDuringFileReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "endpoint")
	const text = "a message"
	first := newEmbeddingService(text, 7)
	second := newEmbeddingService(text, 9)
	second.vector[0], second.vector[1], second.vector[2] = 0, 0, 5
	secondServer := httptest.NewServer(second)
	defer secondServer.Close()
	changed := make(chan error, 1)
	var once sync.Once
	firstServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		once.Do(func() {
			err = replaceEndpoint(path, secondServer.URL+"\n")
			changed <- err
		})
		if err != nil {
			http.Error(w, "cannot replace endpoint", http.StatusInternalServerError)
			return
		}
		first.ServeHTTP(w, r)
	}))
	defer firstServer.Close()
	mustReplaceEndpoint(t, path, firstServer.URL+"\n")
	model := endpointModel(t, path, firstServer)

	vector, err := model.Embed(context.Background(), text)
	if err != nil {
		t.Fatalf("Embed during endpoint replacement: %v", err)
	}
	assertNormalizedVector(t, vector, first.vector)
	select {
	case err := <-changed:
		if err != nil {
			t.Fatalf("replace endpoint: %v", err)
		}
	default:
		t.Fatal("service did not replace the endpoint")
	}
	assertEndpointResult(t, model, second)
}

func TestEndpointFileKeepsAPIKeyFromRedirects(t *testing.T) {
	path := filepath.Join(t.TempDir(), "endpoint")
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
	mustReplaceEndpoint(t, path, source.URL+"\n")
	model := endpointModel(t, path, source)
	assertEndpointFailure(t, model, "text")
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

func TestEndpointFileRequiresAnAPIKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "endpoint")
	for _, key := range []string{"", "  ", "key\r\ninjected-header: value"} {
		if _, err := llamaclient.NewFromEndpointFile(path, key, nil); err == nil {
			t.Error("NewFromEndpointFile accepted an empty or invalid API key")
		}
	}
}

func TestOversizedEndpointFileIsRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "endpoint")
	service := newEmbeddingService("text", 7)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/tokenize"):
			r.URL.Path = "/tokenize"
		case strings.HasSuffix(r.URL.Path, "/v1/embeddings"):
			r.URL.Path = "/v1/embeddings"
		}
		service.ServeHTTP(w, r)
	}))
	defer server.Close()
	model := endpointModel(t, path, server)
	mustReplaceEndpoint(t, path, server.URL+"/"+strings.Repeat("a", 512<<10))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := model.CountTokens(ctx, "text"); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CountTokens oversized endpoint error = %v", err)
	}
	if _, err := model.Embed(ctx, "text"); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Embed oversized endpoint error = %v", err)
	}
}
