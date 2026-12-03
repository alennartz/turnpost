package llamaclient_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"turnpost/internal/embedding"
	"turnpost/internal/llamaclient"
)

const proxyTestText = "message visible only to the embedding service"

func serviceHandler(service *embeddingService) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Test-Client", "configured")
		service.ServeHTTP(w, r)
	})
}

func localhostURL(server *httptest.Server) string {
	port := server.Listener.Addr().(*net.TCPAddr).Port
	return "http://" + net.JoinHostPort("localhost.", strconv.Itoa(port))
}

func modelAtEndpoint(t *testing.T, endpoint string, fromFile bool, client *http.Client) embedding.Model {
	t.Helper()
	var (
		model embedding.Model
		err   error
	)
	if fromFile {
		path := filepath.Join(t.TempDir(), "endpoint")
		mustReplaceEndpoint(t, path, endpoint+"\n")
		model, err = llamaclient.NewFromEndpointFile(path, testAPIKey, client)
	} else {
		model, err = llamaclient.New(endpoint, testAPIKey, client)
	}
	if err != nil {
		t.Fatalf("configure model: %v", err)
	}
	return model
}

func exerciseProxyTestModel(t *testing.T, model embedding.Model, service *embeddingService) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	count, err := model.CountTokens(ctx, service.text)
	if err != nil || count != service.tokens {
		t.Fatalf("CountTokens = %d, %v; want %d", count, err, service.tokens)
	}
	vector, err := model.Embed(ctx, service.text)
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	assertNormalizedVector(t, vector, service.vector)
}

func TestAmbientProxyIsolation(t *testing.T) {
	if os.Getenv("TURNPOST_PROXY_TEST_CHILD") == "1" {
		endpoint := os.Getenv("TURNPOST_PROXY_TEST_ENDPOINT")
		service := newEmbeddingService(proxyTestText, 7)
		clients := []struct {
			name   string
			client *http.Client
		}{
			{name: "nil client", client: nil},
			{name: "nil transport", client: &http.Client{}},
			{name: "default transport", client: &http.Client{Transport: http.DefaultTransport}},
		}
		for _, fromFile := range []bool{false, true} {
			for _, tc := range clients {
				t.Run(fmt.Sprintf("file=%t/%s", fromFile, tc.name), func(t *testing.T) {
					model := modelAtEndpoint(t, endpoint, fromFile, tc.client)
					exerciseProxyTestModel(t, model, service)
				})
			}
		}
		return
	}

	service := newEmbeddingService(proxyTestText, 7)
	direct := httptest.NewServer(serviceHandler(service))
	defer direct.Close()
	observed := make(chan string, 64)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "cannot read request", http.StatusBadRequest)
			return
		}
		if strings.Contains(r.Header.Get("Authorization"), testAPIKey) || bytes.Contains(body, []byte(proxyTestText)) {
			observed <- r.URL.Path
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		serviceHandler(service).ServeHTTP(w, r)
	}))
	defer proxy.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAmbientProxyIsolation$", "-test.count=1")
	for _, value := range os.Environ() {
		key, _, _ := strings.Cut(value, "=")
		switch strings.ToUpper(key) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "REQUEST_METHOD", "TURNPOST_PROXY_TEST_CHILD", "TURNPOST_PROXY_TEST_ENDPOINT":
		default:
			command.Env = append(command.Env, value)
		}
	}
	command.Env = append(command.Env,
		"TURNPOST_PROXY_TEST_CHILD=1",
		"TURNPOST_PROXY_TEST_ENDPOINT="+localhostURL(direct),
		"HTTP_PROXY="+proxy.URL,
		"http_proxy="+proxy.URL,
		"HTTPS_PROXY="+proxy.URL,
		"https_proxy="+proxy.URL,
		"NO_PROXY=",
		"no_proxy=",
	)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("proxy-isolation subprocess: %v\n%s", err, output)
	}
	select {
	case path := <-observed:
		t.Fatalf("ambient proxy received credentials or message text for %s", path)
	default:
	}
}

func TestExplicitProxyTransportIsPreserved(t *testing.T) {
	service := newEmbeddingService(proxyTestText, 7)
	proxy := httptest.NewServer(serviceHandler(service))
	defer proxy.Close()
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "direct access is disabled", http.StatusServiceUnavailable)
	}))
	defer direct.Close()
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(proxyURL)
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	for _, fromFile := range []bool{false, true} {
		t.Run(fmt.Sprintf("file=%t", fromFile), func(t *testing.T) {
			model := modelAtEndpoint(t, localhostURL(direct), fromFile, client)
			exerciseProxyTestModel(t, model, service)
		})
	}
}
