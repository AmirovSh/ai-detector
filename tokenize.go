package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultTokenizeURL = "http://127.0.0.1:8000/tokenize"
	tokenizeTimeout    = 30 * time.Second
)

type tokenizePost func(context.Context, []byte) (int, []byte, error)

type vllmTokenizer struct {
	model string
	post  tokenizePost
}

type tokenizeHTTPError int

func (status tokenizeHTTPError) Error() string {
	return fmt.Sprintf("vLLM /tokenize returned HTTP %d", status)
}

func tokenizerStatus(err error) int {
	var upstreamStatus tokenizeHTTPError
	switch {
	case errors.As(err, &upstreamStatus):
		return int(upstreamStatus)
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout
	case err != nil:
		return http.StatusBadGateway
	default:
		return http.StatusOK
	}
}

type tokenizeConfig struct {
	endpoint string
	model    string
	apiKey   string
}

func newVLLMTokenizer(config tokenizeConfig) (*vllmTokenizer, func(), error) {
	target, err := url.Parse(config.endpoint)
	if err != nil || target.Hostname() == "" || target.Path == "" ||
		(target.Scheme != "http" && target.Scheme != "https") || target.User != nil || target.Fragment != "" {
		return nil, nil, fmt.Errorf("tokenize-url must be a full HTTP(S) endpoint URL")
	}
	if strings.TrimSpace(config.model) == "" {
		return nil, nil, fmt.Errorf("model must be set")
	}
	tokenizer := &vllmTokenizer{model: config.model}
	var authorization string
	if config.apiKey != "" {
		if target.Scheme != "https" || strings.IndexFunc(config.apiKey, func(ch rune) bool {
			return ch <= ' ' || ch >= 127
		}) >= 0 {
			return nil, nil, fmt.Errorf("VLLM_TOKENIZE_API_KEY requires HTTPS and an ASCII token without whitespace")
		}
		authorization = "Bearer " + config.apiKey
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	client := &http.Client{
		Transport:     transport,
		Timeout:       tokenizeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	tokenizer.post = func(ctx context.Context, payload []byte) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(payload))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Content-Type", "application/json")
		if user, _ := ctx.Value(proxyUserContextKey{}).(string); user != "" {
			req.Header.Set(proxyUserHeader, user)
		}
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return resp.StatusCode, nil, nil
		}
		body, err := io.ReadAll(resp.Body)
		return resp.StatusCode, body, err
	}
	return tokenizer, transport.CloseIdleConnections, nil
}

func (t *vllmTokenizer) probeModels(ctx context.Context, models []string) map[string]int {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	type probeResult struct {
		model  string
		status int
	}
	completed := make(chan probeResult, len(models))
	for _, model := range models {
		go func() {
			tokens, err := t.encode(ctx, "Hello", model)
			status := tokenizerStatus(err)
			if status == http.StatusOK && len(tokens) == 0 {
				status = http.StatusBadGateway
			}
			completed <- probeResult{model: model, status: status}
		}()
	}
	statuses := make(map[string]int, len(models))
	for range models {
		result := <-completed
		statuses[result.model] = result.status
	}
	return statuses
}

func (t *vllmTokenizer) encode(ctx context.Context, text, model string) ([]uint32, error) {
	payload, err := json.Marshal(struct {
		Model            string `json:"model"`
		Prompt           string `json:"prompt"`
		AddSpecialTokens bool   `json:"add_special_tokens"`
	}{Model: model, Prompt: text, AddSpecialTokens: false})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, tokenizeTimeout)
	defer cancel()
	status, body, err := t.post(ctx, payload)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, tokenizeHTTPError(status)
	}
	var result struct {
		Count  *int     `json:"count"`
		Tokens []uint32 `json:"tokens"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("decode vLLM /tokenize response: %w", err)
	}
	if result.Tokens == nil || (result.Count != nil && *result.Count != len(result.Tokens)) {
		return nil, fmt.Errorf("vLLM /tokenize returned an invalid token list")
	}
	return result.Tokens, nil
}
