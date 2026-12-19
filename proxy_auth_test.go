package main

import (
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestProxyIdentityOnTokenizeRequests(t *testing.T) {
	t.Setenv("WATERMARK_KEY", "1")
	t.Setenv("DETECTOR_TRUSTED_PROXY_IPS", "192.0.2.20, ::1")
	t.Setenv("DETECTOR_ALLOWED_MODELS", "test-model")
	t.Setenv("VLLM_TOKENIZE_MODEL", "test-model")
	t.Setenv("VLLM_TOKENIZE_API_KEY", "")

	type tokenization struct {
		user   string
		prompt string
	}
	var mu sync.Mutex
	var requests []tokenization
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/detector/tokenize" {
			t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
		}
		var payload struct {
			Prompt string `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Forwarded-For") != "" {
			t.Error("unexpected client headers forwarded to the tokenizer")
		}
		mu.Lock()
		requests = append(requests, tokenization{r.Header.Get("X-Auth-Request-User"), payload.Prompt})
		mu.Unlock()
		_, _ = w.Write([]byte(`{"count":5,"tokens":[1,2,3,4,5]}`))
	}))
	defer upstream.Close()
	t.Setenv("VLLM_TOKENIZE_URL", upstream.URL+"/detector/tokenize")

	config, err := parseTestServerConfig(t)
	if err != nil {
		t.Fatal(err)
	}
	tokenizer, closeTokenizer, err := newVLLMTokenizer(config.tokenizer)
	if err != nil {
		t.Fatal(err)
	}
	defer closeTokenizer()
	handler := newDetectorServer(config, tokenizer).Handler

	for _, tc := range []struct {
		name, method, path, peer string
		users                    []string
		status                   int
	}{
		{"untrusted peer", "POST", "/api/detect", "192.0.2.21:55100", []string{"alice"}, http.StatusForbidden},
		{"missing identity", "GET", "/", "192.0.2.20:55100", nil, http.StatusUnauthorized},
		{"empty identity", "POST", "/api/detect", "192.0.2.20:55100", []string{"  "}, http.StatusUnauthorized},
		{"duplicate identity", "POST", "/detect", "192.0.2.20:55100", []string{"alice", "bob"}, http.StatusUnauthorized},
		{"combined identity", "GET", "/api/models", "192.0.2.20:55100", []string{"alice,bob"}, http.StatusUnauthorized},
		{"authorized web page", "GET", "/", "192.0.2.20:55100", []string{"alice"}, http.StatusOK},
		{"detect", "POST", "/api/detect", "192.0.2.20:55100", []string{"alice"}, http.StatusOK},
		{"model probe", "GET", "/api/models", "[::1]:55100", []string{"bob"}, http.StatusOK},
		{"legacy detect", "POST", "/detect", "192.0.2.20:55100", []string{"carol"}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"text":"sample"}`))
			r.RemoteAddr = tc.peer
			r.Header.Set("X-Forwarded-For", "192.0.2.20")
			r.Header.Set("Authorization", "Bearer client-token")
			for _, user := range tc.users {
				r.Header.Add("X-Auth-Request-User", user)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
		})
	}

	localConfig, err := parseServerConfig(flag.NewFlagSet("test-detector", flag.ContinueOnError),
		[]string{"-local", "-listen", "127.0.0.1:8767"})
	if err != nil {
		t.Fatal(err)
	}
	localRequest := httptest.NewRequest("POST", "/api/detect", strings.NewReader(`{"text":"local sample"}`))
	localRequest.Header.Set("X-Auth-Request-User", "ignored")
	localResponse := httptest.NewRecorder()
	newDetectorServer(localConfig, tokenizer).Handler.ServeHTTP(localResponse, localRequest)
	if localResponse.Code != http.StatusOK {
		t.Fatalf("local detection status = %d, want 200", localResponse.Code)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []tokenization{{"alice", "sample"}, {"bob", "Hello"}, {"carol", "sample"}, {"", "local sample"}}
	if len(requests) != len(want) {
		t.Fatalf("unexpected tokenizer requests: %+v", requests)
	}
	for i, request := range requests {
		if request != want[i] {
			t.Errorf("tokenizer request %d = %+v, want %+v", i, request, want[i])
		}
	}
}
