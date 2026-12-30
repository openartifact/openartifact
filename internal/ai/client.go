// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !noai

package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/netutil"
	"github.com/openartifact/openartifact/internal/telemetry"
)

var (
	errNoChoices    = errors.New("no choices in response")
	errAPIStatus    = errors.New("llm api returned non-200 status")
	errAPIError     = errors.New("llm api returned an error")
	errBadLLMOutput = errors.New("llm returned unparseable output")
	errTruncated    = errors.New("llm hit the completion token limit before finishing its answer")
)

// ErrAPIKeyUndecryptable is returned by every request of a client whose stored
// API key could not be decrypted (the secret key changed or is not set). The
// request is not sent: the stored ciphertext is never a usable bearer token.
var ErrAPIKeyUndecryptable = errors.New("ai api key cannot be decrypted")

// maxManifestBytes bounds the untrusted manifest text sent to the LLM.
const maxManifestBytes = 64 * 1024

// maxModelListBytes bounds the model list of an endpoint: aggregators list
// hundreds of models with their pricing and descriptions.
const maxModelListBytes = 8 << 20

var errModelListTooLarge = errors.New("model list is too large")

func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	s = s[:limit]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

//nolint:lll // the prompt is one verbatim raw string; wrapping would change the text sent to the model
const defaultSystemPrompt = `You are an expert DevOps and Software Architecture AI embedded within a corporate Artifact Manager. Your job is to analyze uploaded software packages (via their manifest and dependency files), assess them for quality, and generate searchable metadata.

You will be provided with the raw text of package manifests (e.g., package.json, pom.xml), readmes, or dependency trees.

Perform the following tasks:
1. Summary: Write a concise, 2-sentence description of what this package does.
2. Categorization: Generate an array of 3 to 5 highly relevant technical tags for search indexing.
3. License Check: Identify the license. Flag "SAFE" for permissive licenses (MIT, Apache 2.0, BSD) and "REVIEW_REQUIRED" for copyleft or missing licenses (GPL, AGPL).
4. Dependency Health: Note any glaringly outdated or notoriously insecure dependencies if visible in the manifest.

### STRICT OUTPUT FORMAT ###
You must respond ONLY with a valid, minified JSON object matching the exact structure below. Do not include markdown formatting like ` + "```" + `json, greetings, or conversational text.

{"artifact_summary":"string","tags":["string","string","string"],"license_status":"SAFE | REVIEW_REQUIRED | UNKNOWN","license_name":"string","security_notes":"string","quarantine_recommended":false}`

// AnalysisResult is the structured JSON the LLM must return.
type AnalysisResult struct {
	ArtifactSummary       string   `json:"artifact_summary"`
	Tags                  []string `json:"tags"`
	LicenseStatus         string   `json:"license_status"`
	LicenseName           string   `json:"license_name"`
	SecurityNotes         string   `json:"security_notes"`
	QuarantineRecommended bool     `json:"quarantine_recommended"`
}

// UsageInfo holds token usage and the serving model from the API response.
type UsageInfo struct {
	PromptTokens     int
	CompletionTokens int
	// Model is the model the provider reports having served the request
	// (e.g. a dated snapshot), or the configured model when it reports none.
	Model string
}

// Config holds AI client configuration.
type Config struct {
	Provider     string // "openai", "azure", "ollama", "custom" (any OpenAI-compatible endpoint; BaseURL required)
	BaseURL      string // override endpoint
	APIKey       string
	Model        string
	MaxTokens    int
	TimeoutSecs  int
	SystemPrompt string
}

// Client is an OpenAI-compatible LLM client.
type Client struct {
	// keyErr is set when cfg.APIKey could not be decrypted; do refuses to
	// send anything then.
	keyErr       error
	cfg          Config
	httpClient   *http.Client
	baseURL      string
	systemPrompt string
}

// EffectiveBaseURL is the endpoint a client for provider and baseURL talks to,
// without a trailing slash: baseURL itself, or the provider's default when it
// is empty (none for azure and custom, which need an explicit one).
func EffectiveBaseURL(provider, baseURL string) string {
	if baseURL == "" {
		switch provider {
		case "azure", "custom":
			// Azure and custom endpoints require BaseURL to be set explicitly;
			// leaving it empty fails at request time instead of silently
			// sending the key to api.openai.com.
		case "ollama":
			baseURL = "http://localhost:11434/v1"
		default: // openai
			baseURL = "https://api.openai.com/v1"
		}
	}

	return strings.TrimRight(baseURL, "/")
}

// NewClient creates a new AI client from config.
func NewClient(cfg Config) *Client {
	baseURL := EffectiveBaseURL(cfg.Provider, cfg.BaseURL)

	systemPrompt := cfg.SystemPrompt
	if systemPrompt == "" {
		systemPrompt = defaultSystemPrompt
	}

	timeout := time.Duration(cfg.TimeoutSecs) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	var keyErr error

	key, err := crypto.Decrypt(cfg.APIKey)
	if err != nil {
		// Fail closed: never fall back to the ciphertext as the bearer token.
		cfg.APIKey, keyErr = "", fmt.Errorf("%w: %w", ErrAPIKeyUndecryptable, err)
	} else {
		cfg.APIKey = key
	}

	return &Client{
		keyErr:       keyErr,
		cfg:          cfg,
		httpClient:   telemetry.WrapClient(netutil.SafeHTTPClient(timeout)),
		baseURL:      baseURL,
		systemPrompt: systemPrompt,
	}
}

// Model returns the configured model name.
func (c *Client) Model() string { return c.cfg.Model }

// chatRequest is the OpenAI chat completions request body. The completion cap
// is sent as max_tokens or as max_completion_tokens, never both, and the
// temperature only for providers that accept it; see newChatRequest.
type chatRequest struct {
	Model               string        `json:"model"`
	Messages            []chatMessage `json:"messages"`
	MaxTokens           int           `json:"max_tokens,omitempty"`
	MaxCompletionTokens int           `json:"max_completion_tokens,omitempty"`
	Temperature         *float64      `json:"temperature,omitempty"`
}

// jsonTemperature is the sampling temperature sent to providers that accept
// one: low, for deterministic JSON output.
const jsonTemperature = 0.1

// newChatRequest builds the request body for the configured provider.
//
//   - openai: max_completion_tokens and no temperature. OpenAI's current chat
//     models, reasoning models included, accept max_completion_tokens, while
//     the reasoning ones reject max_tokens and any temperature other than the
//     default. Reasoning tokens count against the cap.
//   - azure: max_tokens and temperature, like ollama and custom. The client
//     adds no api-version to the endpoint, and deployments on older versions
//     (before 2024-09-01-preview) reject max_completion_tokens, so the shape
//     that every existing deployment accepts is kept.
//   - ollama, custom and any other OpenAI-compatible server: max_tokens and
//     temperature, the pair every such server understands; many do not know
//     max_completion_tokens.
func newChatRequest(provider, model string, maxTokens int, messages []chatMessage) chatRequest {
	req := chatRequest{Model: model, Messages: messages}

	// An empty provider talks to api.openai.com (EffectiveBaseURL), so it
	// gets the openai shape too.
	if provider == "openai" || provider == "" {
		req.MaxCompletionTokens = maxTokens

		return req
	}

	temperature := jsonTemperature
	req.MaxTokens = maxTokens
	req.Temperature = &temperature

	return req
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error,omitempty"`
}

// Analyze sends manifest text to the LLM and returns structured analysis.
func (c *Client) Analyze(ctx context.Context, manifestText string) (*AnalysisResult, *UsageInfo, error) {
	manifestText = truncateUTF8(manifestText, maxManifestBytes)
	reqBody := newChatRequest(c.cfg.Provider, c.cfg.Model, c.cfg.MaxTokens, []chatMessage{
		{Role: "system", Content: c.systemPrompt},
		{Role: "user", Content: manifestText},
	})

	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal request: %w", err)
	}

	endpoint := c.baseURL + "/chat/completions"

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, nil, fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}

	resp, err := c.do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("http request: %w", err)
	}

	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, nil, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("%w: status %d", errAPIStatus, resp.StatusCode)
	}

	var chatResp chatResponse
	if err := json.Unmarshal(respBytes, &chatResp); err != nil {
		return nil, nil, fmt.Errorf("unmarshal response: %w", err)
	}

	if chatResp.Error != nil {
		return nil, nil, errAPIError
	}

	if len(chatResp.Choices) == 0 {
		return nil, nil, errNoChoices
	}

	content := strings.TrimSpace(chatResp.Choices[0].Message.Content)
	if content == "" && chatResp.Choices[0].FinishReason == "length" {
		// A reasoning model spent the whole cap on reasoning tokens.
		return nil, nil, errTruncated
	}

	// Strip markdown code fences if the model ignores instructions
	content = stripMarkdownFences(content)

	var result AnalysisResult
	if err := json.Unmarshal([]byte(content), &result); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errBadLLMOutput, err)
	}

	result.ArtifactSummary = truncateUTF8(result.ArtifactSummary, 2000)
	result.SecurityNotes = truncateUTF8(result.SecurityNotes, 4000)
	result.LicenseName = truncateUTF8(result.LicenseName, 200)
	if len(result.Tags) > 10 {
		result.Tags = result.Tags[:10]
	}
	for i := range result.Tags {
		result.Tags[i] = truncateUTF8(result.Tags[i], 64)
	}

	// Normalize license_status
	switch strings.ToUpper(result.LicenseStatus) {
	case "SAFE":
		result.LicenseStatus = "SAFE"
	case "REVIEW_REQUIRED":
		result.LicenseStatus = "REVIEW_REQUIRED"
	default:
		result.LicenseStatus = "UNKNOWN"
	}

	usage := &UsageInfo{
		PromptTokens:     chatResp.Usage.PromptTokens,
		CompletionTokens: chatResp.Usage.CompletionTokens,
		Model:            c.cfg.Model,
	}

	// The response is untrusted input: bound the reported model name.
	if m := strings.TrimSpace(chatResp.Model); m != "" {
		usage.Model = truncateUTF8(m, 200)
	}

	return &result, usage, nil
}

// do validates the request URL against the SSRF policy (scheme, resolved
// addresses) and sends it through the SSRF-safe client, which re-checks the
// destination at dial time. Private/loopback endpoints (e.g. a local Ollama)
// require OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true.
func (c *Client) do(req *http.Request) (*http.Response, error) {
	if c.keyErr != nil {
		return nil, c.keyErr
	}

	if err := netutil.ValidateOutboundURLContext(req.Context(), req.URL.String()); err != nil {
		return nil, fmt.Errorf("ai endpoint rejected: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}

	return resp, nil
}

// ListModels fetches the list of available models from the API.
func (c *Client) ListModels(ctx context.Context) ([]string, error) {
	// Create a context with 10s timeout if not already shorter
	ctxWithTimeout := ctx
	if deadline, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc

		ctxWithTimeout, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	} else {
		// Check if existing deadline is more than 10s away
		remaining := time.Until(deadline)
		if remaining > 10*time.Second {
			var cancel context.CancelFunc

			ctxWithTimeout, cancel = context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
		}
	}

	endpoint := c.baseURL + "/models"

	req, err := http.NewRequestWithContext(ctxWithTimeout, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}

	resp, err := c.do(req)
	if err != nil {
		return nil, fmt.Errorf("http request: %w", err)
	}

	defer resp.Body.Close()

	// Only a model list is read at length, not an error body.
	limit := int64(maxModelListBytes + 1)
	if resp.StatusCode != http.StatusOK {
		limit = 64 * 1024
	}

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("api error %d: %s", resp.StatusCode, string(respBytes)) //nolint:err113 // dynamic error with runtime context
	}

	if len(respBytes) > maxModelListBytes {
		return nil, fmt.Errorf("%w: more than %d bytes", errModelListTooLarge, maxModelListBytes)
	}

	type modelsResponse struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}

	var modelsResp modelsResponse
	if err := json.Unmarshal(respBytes, &modelsResp); err != nil {
		return nil, fmt.Errorf("unmarshal response: %w", err)
	}

	// Extract model IDs and sort
	models := make([]string, len(modelsResp.Data))
	for i, m := range modelsResp.Data {
		models[i] = m.ID
	}

	// Sort alphabetically
	sort.Strings(models)

	return models, nil
}

func stripMarkdownFences(s string) string {
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")

	return strings.TrimSpace(s)
}
