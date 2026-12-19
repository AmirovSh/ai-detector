package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestVLLMCompatibility(t *testing.T) {
	data, err := os.ReadFile("testdata/vllm-0.33.0.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Key   uint64
		Cases []struct {
			Name, Text string
			Tokens     []uint32
			Expected   detection
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	d := detector{key: fixture.Key, threshold: 0.01}
	for _, sample := range fixture.Cases {
		t.Run(sample.Name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Model            string `json:"model"`
					Prompt           string `json:"prompt"`
					AddSpecialTokens *bool  `json:"add_special_tokens"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("invalid tokenization request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/tokenize" ||
					request.Model != "watermarked-model" || request.Prompt != sample.Text ||
					request.AddSpecialTokens == nil || *request.AddSpecialTokens {
					t.Error("expected the original text and add_special_tokens=false in POST /tokenize")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"count": len(sample.Tokens), "tokens": sample.Tokens})
			}))
			defer upstream.Close()
			tok, closeTokenizer, err := newVLLMTokenizer(tokenizeConfig{endpoint: upstream.URL + "/tokenize", model: "watermarked-model"})
			if err != nil {
				t.Fatal(err)
			}
			defer closeTokenizer()
			body, err := json.Marshal(map[string]string{"text": sample.Text})
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/detect", bytes.NewReader(body))
			serveDetector(tok, d, maxTokens, map[string]struct{}{tok.model: {}}).ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("detect replied with HTTP %d: %s", rec.Code, rec.Body)
			}
			var got detectionResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			want := sample.Expected
			if math.Abs(got.PValue-want.PValue) > 1e-11 || math.Abs(got.Score-want.Score) > 1e-11 ||
				got.NumScoredTokens != want.NumScoredTokens || got.IsWatermarked != want.IsWatermarked ||
				got.TextTokens != len(sample.Tokens) {
				t.Fatalf("detector result differs\n got %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestTokenizationFailureAndLimit(t *testing.T) {
	for _, tc := range []struct {
		name           string
		upstreamStatus int
		upstreamBody   string
		want           int
		tokenizerCode  int
	}{
		{"upstream 404", http.StatusNotFound, "", http.StatusBadGateway, http.StatusNotFound},
		{"upstream 503", http.StatusServiceUnavailable, "", http.StatusBadGateway, http.StatusServiceUnavailable},
		{"invalid token list", http.StatusOK, `{"count":3,"tokens":[1,2]}`, http.StatusBadGateway, http.StatusBadGateway},
		{"token limit", http.StatusOK, `{"count":2,"tokens":[1,2]}`, http.StatusBadRequest, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.upstreamStatus)
				_, _ = w.Write([]byte(tc.upstreamBody))
			}))
			defer upstream.Close()
			tok, closeTokenizer, err := newVLLMTokenizer(tokenizeConfig{endpoint: upstream.URL + "/tokenize", model: "watermarked-model"})
			if err != nil {
				t.Fatal(err)
			}
			defer closeTokenizer()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/detect", strings.NewReader(`{"text":"Hello, world!"}`))
			serveDetector(tok, detector{threshold: 0.01}, 1, map[string]struct{}{tok.model: {}}).ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("detect replied with HTTP %d, want HTTP %d: %s", rec.Code, tc.want, rec.Body)
			}
			wantHeader := ""
			if tc.tokenizerCode != 0 {
				wantHeader = strconv.Itoa(tc.tokenizerCode)
			}
			if got := rec.Header().Get("X-Tokenizer-Status"); got != wantHeader {
				t.Fatalf("X-Tokenizer-Status = %q, want %q", got, wantHeader)
			}
		})
	}
}

func TestConfiguredModelProbesAndSelection(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tokenize" {
			t.Errorf("unexpected upstream request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var request struct {
			Model  string `json:"model"`
			Prompt string `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch request.Model {
		case "default":
			_, _ = io.WriteString(w, `{"tokens":[1]}`)
		case "other":
			_, _ = io.WriteString(w, `{"tokens":[1,2]}`)
		case "offline":
			if request.Prompt != "Hello" {
				t.Errorf("probe sent unexpected prompt %q", request.Prompt)
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		case "empty":
			_, _ = io.WriteString(w, `{"tokens":[]}`)
		default:
			t.Errorf("unexpected tokenization model %q", request.Model)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer upstream.Close()
	tokenizer, closeTokenizer, err := newVLLMTokenizer(tokenizeConfig{
		endpoint: upstream.URL + "/v1/tokenize", model: "default",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTokenizer()
	allowed := map[string]struct{}{"default": {}, "empty": {}, "offline": {}, "other": {}}
	handler := serveDetector(tokenizer, detector{key: 1, threshold: 0.01}, maxTokens, allowed)

	for _, tc := range []struct {
		method, path, body, wantJSON string
		status                       int
	}{
		{http.MethodGet, "/api/models", "", `{"models":["default","empty","offline","other"],"default_model":"default","allowed_models":["default","empty","offline","other"],"tokenizer_status":{"default":200,"empty":502,"offline":503,"other":200}}`, http.StatusOK},
		{http.MethodPost, "/api/detect", `{"text":"sample","model":"other"}`, `"model":"other","text_tokens":2`, http.StatusOK},
		{http.MethodPost, "/api/detect", `{"text":"sample","model":"blocked"}`, `"code":"model_not_enabled"`, http.StatusForbidden},
		{http.MethodPost, "/detect", `{"text":"sample","model":"blocked"}`, `"code":"model_not_enabled"`, http.StatusForbidden},
		{http.MethodGet, "/api/health", "", `{"status":"ok"}`, http.StatusOK},
		{http.MethodPost, "/api/detect", `{"text":"sample"}`, `"model":"default","text_tokens":1`, http.StatusOK},
		{http.MethodPost, "/api/detect", `{"text":"sample","model":""}`, `"code":"invalid_model"`, http.StatusBadRequest},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.wantJSON) {
			t.Errorf("%s %s returned HTTP %d and %s, expected HTTP %d with %s", tc.method, tc.path, rec.Code, rec.Body, tc.status, tc.wantJSON)
		}
	}

	rec := httptest.NewRecorder()
	handler = serveDetector(tokenizer, detector{key: 1, threshold: 0.01}, maxTokens, map[string]struct{}{"other": {}})
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/detect", strings.NewReader(`{"text":"sample"}`)))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"code":"model_not_enabled"`) {
		t.Errorf("disabled default model yielded HTTP %d: %s", rec.Code, rec.Body)
	}
}

func TestDetectionThresholdAppliesOnlyToTheRequest(t *testing.T) {
	const defaultThreshold = 0.01
	baseDetector := detector{key: 1, threshold: defaultThreshold}
	tokenizerCalls := 0
	tok := &vllmTokenizer{
		model: "test-model",
		post: func(context.Context, []byte) (int, []byte, error) {
			tokenizerCalls++
			return http.StatusOK, []byte(`{"count":4,"tokens":[9419,11,1814,0]}`), nil
		},
	}
	handler := serveDetector(tok, baseDetector, maxTokens, map[string]struct{}{tok.model: {}})
	p := baseDetector.detect([]uint32{9419, 11, 1814, 0}).PValue
	lower, higher := p/2, p+(1-p)/2
	for _, tc := range []struct {
		name          string
		override      any
		threshold     float64
		isWatermarked bool
		wantStatus    int
	}{
		{"lower threshold", lower, lower, false, http.StatusOK},
		{"higher threshold", higher, higher, true, http.StatusOK},
		{"server threshold on next request", nil, defaultThreshold, p <= defaultThreshold, http.StatusOK},
		{"zero threshold", 0, 0, false, http.StatusBadRequest},
		{"threshold of one", 1, 0, false, http.StatusBadRequest},
		{"string threshold", "0.05", 0, false, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := map[string]any{"text": "Hello, world!"}
			if tc.override != nil {
				request["threshold"] = tc.override
			}
			body, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/detect", bytes.NewReader(body)))
			if rec.Code != tc.wantStatus {
				t.Fatalf("POST /api/detect returned HTTP %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body)
			}
			if tc.wantStatus == http.StatusOK {
				var got detectionResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				if got.Threshold != tc.threshold || got.IsWatermarked != tc.isWatermarked || got.PValue != p {
					t.Fatalf("unexpected assessment: %+v", got)
				}
			}
		})
	}
	if tokenizerCalls != 3 {
		t.Fatalf("tokenizer got %d calls, want 3 valid requests", tokenizerCalls)
	}
}

func TestWebShowsConfiguredThreshold(t *testing.T) {
	tokenizer := &vllmTokenizer{model: "test-model"}
	handler := serveDetector(tokenizer, detector{threshold: 0.037}, 43210, map[string]struct{}{tokenizer.model: {}})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	page := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(page, `id="threshold-input" type="number"`) ||
		!strings.Contains(page, `step="0.01"`) || !strings.Contains(page, `value="0.037"`) {
		t.Fatal("expected the configured threshold in a number input with a 0.01 step")
	}
	_, help, _ := strings.Cut(page, `id="help-title"`)
	if !strings.Contains(help, `используется <strong>0.037</strong>`) || !strings.Contains(help, `Как проходит проверка`) ||
		strings.Contains(help, `<dt>Модель</dt>`) {
		t.Fatal("expected the help to describe the check and show the configured threshold")
	}
}

func TestWebRemainsAvailableDuringTokenizerOutage(t *testing.T) {
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"count":3,"tokens":[1,2,3]}`))
	}))
	defer upstream.Close()
	tok, closeTokenizer, err := newVLLMTokenizer(tokenizeConfig{endpoint: upstream.URL + "/tokenize", model: "watermarked-model"})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTokenizer()
	handler := serveDetector(tok, detector{threshold: 0.01}, maxTokens, map[string]struct{}{tok.model: {}})

	for _, path := range []string{"/", "/app.css", "/app.js"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Fatalf("GET %s returned HTTP %d", path, rec.Code)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("loading web assets contacted the tokenizer")
	}
	for _, request := range []struct {
		method, path, code string
		want               int
	}{
		{http.MethodPost, "/api/detect", "tokenize_failed", http.StatusBadGateway},
		{http.MethodGet, "/api/health", "", http.StatusOK},
		{http.MethodGet, "/api/unknown", "not_found", http.StatusNotFound},
		{http.MethodGet, "/api", "not_found", http.StatusNotFound},
		{http.MethodGet, "/api/detect", "method_not_allowed", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/detect", "", http.StatusOK},
		{http.MethodPost, "/detect", "", http.StatusOK},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(request.method, request.path, strings.NewReader(`{"text":"Hello, world!"}`)))
		if rec.Code != request.want {
			t.Fatalf("%s %s returned HTTP %d, want HTTP %d: %s", request.method, request.path, rec.Code, request.want, rec.Body)
		}
		if request.code != "" {
			var failure map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &failure); err != nil || failure["code"] != request.code || failure["error"] == "" {
				t.Fatalf("expected JSON error with code %q, got %s", request.code, rec.Body)
			}
		}
		if request.path == "/api/health" && strings.TrimSpace(rec.Body.String()) != `{"status":"ok"}` {
			t.Fatalf("unexpected health response: %s", rec.Body)
		}
	}
	if requests.Load() != 3 {
		t.Fatalf("tokenizer got %d requests, want exactly the three detection calls", requests.Load())
	}
}
