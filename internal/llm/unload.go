package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
)

const (
	// callLimit is how long the server may take over one question about its
	// models, which it answers without running any.
	callLimit = 5 * time.Second
	pollEvery = 250 * time.Millisecond
)

// Unload asks m's server to unload every model it has loaded, whoever loaded it,
// and waits up to limit until it reports none. It returns the models that are
// gone and those that are loaded at the end. A model that is answering
// someone is only unloaded once it has finished.
//
// Only Ollama can be asked this. The error says why nothing, or not everything,
// was unloaded.
func Unload(ctx context.Context, m config.Model, apiKey string, limit time.Duration) (gone, left []string, err error) {
	if m.API != config.APIOllama && !strings.HasSuffix(strings.TrimRight(m.BaseURL, "/"), "/v1") {
		return nil, nil, errors.New("igor can only do this on Ollama, and this does not look like it: Ollama's OpenAI-compatible address ends in /v1")
	}
	root := ollamaRoot(m.BaseURL)
	loaded, err := loadedModels(ctx, root, apiKey)
	if err != nil {
		return nil, nil, fmt.Errorf("igor can only do this on Ollama, and the server did not answer as Ollama does: %w", err)
	}
	if len(loaded) == 0 {
		return nil, nil, nil
	}

	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var refused []error
	for _, name := range loaded {
		if err := unload(ctx, root, apiKey, name); err != nil {
			refused = append(refused, fmt.Errorf("%s: %w", name, err))
		}
	}
	left = loaded
	for len(refused) < len(loaded) {
		now, err := loadedModels(ctx, root, apiKey)
		if err == nil {
			if left = now; len(left) == 0 {
				break
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(pollEvery):
			continue
		}
		break
	}
	for _, name := range loaded {
		if !slices.Contains(left, name) {
			gone = append(gone, name)
		}
	}
	return gone, left, errors.Join(refused...)
}

// loadedModels returns the names of the models in the server's memory.
func loadedModels(ctx context.Context, root, apiKey string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, root+"/api/ps", nil)
	if err != nil {
		return nil, err
	}
	resp, err := do(nil, req, apiKey)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := readAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if !succeeded(resp.StatusCode) {
		return nil, fmt.Errorf("GET /api/ps was answered with status %d", resp.StatusCode)
	}
	// The list is there even when it is empty. Some servers answer any address
	// with status 200 and an error, or a web page.
	var parsed struct {
		Models *[]struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if json.Unmarshal(data, &parsed) != nil || parsed.Models == nil {
		return nil, errors.New("GET /api/ps was not answered with a list of models")
	}
	var names []string
	for _, m := range *parsed.Models {
		name := m.Model
		if name == "" {
			name = m.Name
		}
		// A model can be loaded more than once, in different runners.
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// unload has the server drop one model. Without a prompt nothing is generated.
func unload(ctx context.Context, root, apiKey, name string) error {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	data, resp, err := post(ctx, nil, root+"/api/generate", apiKey, map[string]any{"model": name, "keep_alive": 0, "stream": false})
	if err != nil {
		return err
	}
	if !succeeded(resp.StatusCode) {
		return statusError(resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return nil
}
