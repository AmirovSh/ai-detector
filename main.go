package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
)

const maxTokens = 2_000_000

type detectionResponse struct {
	detection
	Model       string  `json:"model"`
	TextTokens  int     `json:"text_tokens"`
	Threshold   float64 `json:"threshold"`
	DetectionMS float64 `json:"detection_ms"`
}

type detectionRequest struct {
	Text      *string  `json:"text"`
	Threshold *float64 `json:"threshold"`
	Model     *string  `json:"model"`
}

func readDetectionRequest(w http.ResponseWriter, r *http.Request) (detectionRequest, bool) {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType == "multipart/form-data" {
		return readUpload(w, r)
	}
	var request detectionRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&request); err != nil || dec.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid_json", "Expected a JSON object with a text string, an optional numeric threshold and an optional model ID.")
		return request, false
	}
	if request.Text == nil {
		writeError(w, http.StatusBadRequest, "missing_text", "The JSON request requires a text string.")
		return request, false
	}
	return request, true
}

func serveDetector(t *vllmTokenizer, d detector, tokenLimit int, allowedModels map[string]struct{}) http.Handler {
	mux := http.NewServeMux()
	models := make([]string, 0, len(allowedModels))
	for model := range allowedModels {
		models = append(models, model)
	}
	slices.Sort(models)
	defaultModel := t.model
	if _, allowed := allowedModels[defaultModel]; !allowed {
		defaultModel = ""
	}
	addWebRoutes(mux, d.threshold, defaultModel, models)
	handleDetect := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Use POST "+r.URL.Path+".")
			return
		}
		request, ok := readDetectionRequest(w, r)
		if !ok {
			return
		}
		model := t.model
		if request.Model != nil {
			if strings.TrimSpace(*request.Model) == "" {
				writeError(w, http.StatusBadRequest, "invalid_model", "Model must be a non-empty model ID.")
				return
			}
			model = *request.Model
		}
		if _, allowed := allowedModels[model]; !allowed {
			writeError(w, http.StatusForbidden, "model_not_enabled", "Detection is disabled for this model.")
			return
		}

		requestDetector := d
		if request.Threshold != nil {
			if !validThreshold(*request.Threshold) {
				writeError(w, http.StatusBadRequest, "invalid_threshold", "Threshold must be greater than 0 and less than 1.")
				return
			}
			requestDetector.threshold = *request.Threshold
		}

		started := time.Now()
		ids, err := t.encode(r.Context(), *request.Text, model)
		if err != nil {
			status, code, message := http.StatusBadGateway, "tokenize_failed", "vLLM tokenization failed."
			if errors.Is(err, context.DeadlineExceeded) {
				status, code, message = http.StatusGatewayTimeout, "tokenize_timeout", "vLLM tokenization timed out."
			} else {
				slog.Warn("Tokenization failed", "error", err)
			}
			w.Header().Set("X-Tokenizer-Status", fmt.Sprint(tokenizerStatus(err)))
			writeError(w, status, code, message)
			return
		}
		if len(ids) > tokenLimit {
			writeError(w, http.StatusBadRequest, "token_limit_exceeded", fmt.Sprintf("Text exceeds the limit of %d tokens.", tokenLimit))
			return
		}
		response := detectionResponse{
			detection: requestDetector.detect(ids), Model: model, TextTokens: len(ids), Threshold: requestDetector.threshold,
			DetectionMS: float64(time.Since(started)) / float64(time.Millisecond),
		}
		writeJSON(w, http.StatusOK, response)
	}
	mux.HandleFunc("/api/detect", handleDetect)
	mux.HandleFunc("/detect", handleDetect)
	mux.HandleFunc("GET /api/models", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, struct {
			Models          []string       `json:"models"`
			DefaultModel    string         `json:"default_model"`
			AllowedModels   []string       `json:"allowed_models"`
			TokenizerStatus map[string]int `json:"tokenizer_status"`
		}{Models: models, DefaultModel: defaultModel, AllowedModels: models, TokenizerStatus: t.probeModels(r.Context(), models)})
	})
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	notFound := func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "API endpoint not found")
	}
	mux.HandleFunc("/api", notFound)
	mux.HandleFunc("/api/", notFound)
	return mux
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"code": code, "error": message})
}

func writeJSON(w http.ResponseWriter, status int, response any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(response)
}

func newDetectorServer(config serverConfig, t *vllmTokenizer) *http.Server {
	const readTimeout = 10 * time.Second
	handler := serveDetector(t, config.detector, config.tokenLimit, config.allowedModels)
	if config.trustedProxyIPs != nil {
		handler = requireProxyUser(handler, config.trustedProxyIPs)
	}
	return &http.Server{
		Addr:              config.address,
		Handler:           withResponseHeaders(handler),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       readTimeout,
		WriteTimeout:      readTimeout + tokenizeTimeout + 10*time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

func main() {
	if err := run(); err != nil {
		slog.Error("Detector stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	config, err := parseServerConfig(flag.CommandLine, os.Args[1:])
	if err != nil {
		return err
	}
	t, closeTokenize, err := newVLLMTokenizer(config.tokenizer)
	if err != nil {
		return fmt.Errorf("configure vLLM tokenization: %w", err)
	}
	defer closeTokenize()
	server := newDetectorServer(config, t)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	slog.Info("Detector started", "address", "http://"+listener.Addr().String())
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		stop()
		shutdown, cancel := context.WithTimeout(context.Background(), server.WriteTimeout)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return fmt.Errorf("shut down detector: %w", err)
		}
	}
	return nil
}
