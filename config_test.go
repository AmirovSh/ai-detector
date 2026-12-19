package main

import (
	"flag"
	"net/netip"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestServerSettingsFromEnvironment(t *testing.T) {
	t.Setenv("DETECTOR_LISTEN", "127.0.0.1:9876")
	t.Setenv("DETECTOR_TRUSTED_PROXY_IPS", "127.0.0.1, ::1")
	t.Setenv("DETECTOR_MAX_TOKENS", "2500000")
	t.Setenv("DETECTOR_ALLOWED_MODELS", " example-model, second-model , example-model")
	t.Setenv("VLLM_TOKENIZE_URL", "https://tokenizer.example.test/tokenize")
	t.Setenv("VLLM_TOKENIZE_MODEL", "example-model")
	t.Setenv("VLLM_TOKENIZE_API_KEY", "test-api-key")
	t.Setenv("WATERMARK_KEY", "18446744073709551615")
	t.Setenv("WATERMARK_ALGORITHM", "gumbel")
	t.Setenv("WATERMARK_PRF", "philox4x32-10-v1")
	t.Setenv("WATERMARK_CONTEXT_WIDTH", "4")
	t.Setenv("WATERMARK_DEDUPLICATE_CONTEXTS", "single_turn")
	t.Setenv("WATERMARK_THRESHOLD", "0.02")

	want := serverConfig{
		address: "127.0.0.1:9876", tokenLimit: 2_500_000,
		allowedModels: map[string]struct{}{"example-model": {}, "second-model": {}},
		trustedProxyIPs: map[netip.Addr]struct{}{
			netip.MustParseAddr("127.0.0.1"): {}, netip.IPv6Loopback(): {},
		},
		tokenizer: tokenizeConfig{
			endpoint: "https://tokenizer.example.test/tokenize", model: "example-model",
			apiKey: "test-api-key",
		},
		detector: detector{key: ^uint64(0), threshold: 0.02},
	}
	flags := flag.NewFlagSet("test-detector", flag.ContinueOnError)
	config, err := parseServerConfig(flags, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(config, want) {
		t.Fatal("server settings differ from the environment")
	}

	flags = flag.NewFlagSet("test-detector", flag.ContinueOnError)
	config, err = parseServerConfig(flags, []string{"-threshold=0.03", "-model=second-model"})
	if err != nil {
		t.Fatal(err)
	}
	if config.detector.threshold != 0.03 || config.tokenizer.model != "second-model" {
		t.Fatal("explicit flags must override environment settings")
	}
	_, closeTokenizer, err := newVLLMTokenizer(config.tokenizer)
	if err != nil {
		t.Fatal(err)
	}
	closeTokenizer()

	t.Setenv("DETECTOR_ALLOWED_MODELS", "")
	config, err = parseTestServerConfig(t)
	if err != nil || len(config.allowedModels) != 0 {
		t.Fatal("an empty detection allowlist must disable all models")
	}
}

func TestTokenizerRejectsUnsafeCredentialConfiguration(t *testing.T) {
	for _, config := range []tokenizeConfig{
		{endpoint: "http://localhost/tokenize", model: "test", apiKey: "test-api-key"},
		{endpoint: "https://localhost/tokenize", model: "test", apiKey: "test-api-key\r\n"},
	} {
		_, closeTokenizer, err := newVLLMTokenizer(config)
		if err == nil {
			closeTokenizer()
			t.Fatal("expected invalid tokenization credentials to be rejected")
		}
		if strings.Contains(err.Error(), "test-api-key") {
			t.Fatal("configuration error exposed the API key")
		}
	}
}

func TestDefaultAllowlistUsesConfiguredTokenizerModel(t *testing.T) {
	t.Setenv("WATERMARK_KEY", "1")
	t.Setenv("VLLM_TOKENIZE_MODEL", "example-model")
	t.Setenv("DETECTOR_ALLOWED_MODELS", "")
	if err := os.Unsetenv("DETECTOR_ALLOWED_MODELS"); err != nil {
		t.Fatal(err)
	}
	config, err := parseTestServerConfig(t)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(config.allowedModels, map[string]struct{}{"example-model": {}}) {
		t.Fatal("the default allowlist must enable the configured tokenizer model")
	}
}

func TestRejectsUnsafeProxyConfiguration(t *testing.T) {
	t.Setenv("WATERMARK_KEY", "1")
	t.Setenv("DETECTOR_TRUSTED_PROXY_IPS", "0.0.0.0")
	if _, err := parseTestServerConfig(t); err == nil || !strings.Contains(err.Error(), "DETECTOR_TRUSTED_PROXY_IPS") {
		t.Fatal("expected an unspecified proxy IP to be rejected")
	}
	flags := flag.NewFlagSet("test-detector", flag.ContinueOnError)
	if _, err := parseServerConfig(flags, []string{"-local", "-listen", "0.0.0.0:8767"}); err == nil {
		t.Fatal("expected local mode to reject binding to a non-loopback address")
	}
}

func parseTestServerConfig(t *testing.T) (serverConfig, error) {
	t.Helper()
	return parseServerConfig(flag.NewFlagSet("test-detector", flag.ContinueOnError), nil)
}

func TestServerRejectsInvalidSettingsWithoutPrintingInput(t *testing.T) {
	t.Setenv("WATERMARK_KEY", "1")
	t.Setenv("WATERMARK_ALGORITHM", "gumbel")
	t.Setenv("WATERMARK_PRF", "philox4x32-10-v1")
	t.Setenv("WATERMARK_CONTEXT_WIDTH", "4")
	t.Setenv("WATERMARK_DEDUPLICATE_CONTEXTS", "single_turn")
	t.Setenv("WATERMARK_THRESHOLD", "0.01")

	for _, variable := range []string{
		"WATERMARK_KEY", "WATERMARK_ALGORITHM", "WATERMARK_PRF",
		"WATERMARK_CONTEXT_WIDTH", "WATERMARK_DEDUPLICATE_CONTEXTS", "WATERMARK_THRESHOLD",
	} {
		t.Run(variable, func(t *testing.T) {
			const invalidValue = "value-that-must-not-appear-in-logs"
			t.Setenv(variable, invalidValue)
			_, err := parseServerConfig(flag.NewFlagSet("test-detector", flag.ContinueOnError), nil)
			if err == nil || !strings.Contains(err.Error(), variable) || strings.Contains(err.Error(), invalidValue) {
				t.Fatal("expected a configuration error naming only the setting and its requirements")
			}
		})
	}
}
