package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"turnpost/internal/board"
	"turnpost/internal/embedding"
	"turnpost/internal/llamaclient"
)

func embeddingConfig() (board.EmbeddingConfig, error) {
	mode := envOr("TURNPOST_EMBEDDING_MODE", "off")
	if mode == "off" {
		return board.EmbeddingConfig{}, nil
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	config := llamaclient.Config{}
	var modelID string
	var endpointFile string
	keyFile := os.Getenv("TURNPOST_EMBEDDING_API_KEY_FILE")
	switch mode {
	case "local":
		configDir, err := os.UserConfigDir()
		if err != nil {
			return board.EmbeddingConfig{}, fmt.Errorf("find configuration directory: %w", err)
		}
		shared := filepath.Join(configDir, "llama-embeddings")
		endpointFile = envOr("TURNPOST_EMBEDDING_ENDPOINT_FILE", filepath.Join(shared, "endpoint"))
		keyFile = envOr("TURNPOST_EMBEDDING_API_KEY_FILE", filepath.Join(shared, "api-key"))
		if keyFile == "" {
			return board.EmbeddingConfig{}, errors.New("local mode requires an embedding API key file")
		}
		config.Dimensions, config.TokenLimit = 384, 8192
		modelID = board.BundledModel
	case "custom":
		config.Model = strings.TrimSpace(os.Getenv("TURNPOST_EMBEDDING_MODEL"))
		if config.Model == "" {
			return board.EmbeddingConfig{}, errors.New("TURNPOST_EMBEDDING_MODEL is required in custom mode")
		}
		id := strings.TrimSpace(envOr("TURNPOST_EMBEDDING_MODEL_ID", config.Model))
		if id == "" {
			return board.EmbeddingConfig{}, errors.New("TURNPOST_EMBEDDING_MODEL_ID must not be blank")
		}
		modelID = "custom:" + id
		var err error
		config.Dimensions, err = positiveEmbeddingSetting("TURNPOST_EMBEDDING_DIMENSIONS")
		if err != nil {
			return board.EmbeddingConfig{}, err
		}
		config.TokenLimit, err = positiveEmbeddingSetting("TURNPOST_EMBEDDING_TOKEN_LIMIT")
		if err != nil {
			return board.EmbeddingConfig{}, err
		}
	default:
		return board.EmbeddingConfig{}, errors.New("TURNPOST_EMBEDDING_MODE must be off, local, or custom")
	}
	if keyFile != "" {
		key, err := os.ReadFile(keyFile)
		if err != nil {
			return board.EmbeddingConfig{}, fmt.Errorf("read embedding API key: %w", err)
		}
		config.APIKey = strings.TrimSpace(string(key))
		if config.APIKey == "" {
			return board.EmbeddingConfig{}, errors.New("embedding API key file is empty")
		}
	}
	var model embedding.Model
	var err error
	if endpoint, configured := os.LookupEnv("TURNPOST_EMBEDDING_URL"); configured || mode == "custom" {
		if endpoint == "" {
			return board.EmbeddingConfig{}, errors.New("TURNPOST_EMBEDDING_URL must not be empty")
		}
		model, err = llamaclient.New(endpoint, config, client)
	} else {
		model, err = llamaclient.NewFromEndpointFile(endpointFile, config, client)
	}
	if err != nil {
		return board.EmbeddingConfig{}, err
	}
	return board.EmbeddingConfig{Embedder: embedding.New(model), Model: modelID, Dimensions: config.Dimensions}, nil
}

func positiveEmbeddingSetting(name string) (int, error) {
	value, err := strconv.Atoi(os.Getenv(name))
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return value, nil
}
