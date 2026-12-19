package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

const defaultModel = "watermarked-model"

type serverConfig struct {
	address         string
	tokenLimit      int
	allowedModels   map[string]struct{}
	trustedProxyIPs map[netip.Addr]struct{}
	tokenizer       tokenizeConfig
	detector        detector
}

func parseServerConfig(flags *flag.FlagSet, args []string) (serverConfig, error) {
	address := flags.String("listen", "", "HTTP listen address")
	local := flags.Bool("local", false, "Run without proxy authentication on a loopback address")
	tokenizeURL := flags.String("tokenize-url", "", "Full vLLM /tokenize URL")
	model := flags.String("model", "", "Model name on the vLLM server")
	threshold := flags.String("threshold", "", "Detection p-value threshold")
	tokenLimit := flags.String("max-tokens", "", "Maximum token count per request")
	if err := flags.Parse(args); err != nil {
		return serverConfig{}, err
	}
	explicit := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	setting := func(flagName, flagValue, variable, fallback string) string {
		if explicit[flagName] {
			return flagValue
		}
		return envOrDefault(variable, fallback)
	}

	listenAddress := setting("listen", *address, "DETECTOR_LISTEN", "127.0.0.1:8767")
	trustedProxyIPs, err := proxyIPs(listenAddress, *local)
	if err != nil {
		return serverConfig{}, err
	}

	key, err := strconv.ParseUint(os.Getenv("WATERMARK_KEY"), 10, 64)
	if err != nil {
		return serverConfig{}, errors.New("set WATERMARK_KEY to an unsigned 64-bit integer")
	}
	for _, field := range []struct {
		variable string
		expected string
	}{
		{"WATERMARK_ALGORITHM", "gumbel"},
		{"WATERMARK_PRF", "philox4x32-10-v1"},
		{"WATERMARK_CONTEXT_WIDTH", strconv.Itoa(contextWidth)},
		{"WATERMARK_DEDUPLICATE_CONTEXTS", "single_turn"},
	} {
		if envOrDefault(field.variable, field.expected) != field.expected {
			return serverConfig{}, fmt.Errorf("%s must be %s for this detector", field.variable, field.expected)
		}
	}
	p, err := strconv.ParseFloat(setting("threshold", *threshold, "WATERMARK_THRESHOLD", "0.01"), 64)
	if err != nil || !validThreshold(p) {
		return serverConfig{}, errors.New("WATERMARK_THRESHOLD (-threshold) must be a number between 0 and 1")
	}
	limit, err := strconv.Atoi(setting("max-tokens", *tokenLimit, "DETECTOR_MAX_TOKENS", strconv.Itoa(maxTokens)))
	if err != nil || limit < 1 {
		return serverConfig{}, errors.New("DETECTOR_MAX_TOKENS (-max-tokens) must be a positive integer")
	}
	tokenizerModel := setting("model", *model, "VLLM_TOKENIZE_MODEL", defaultModel)
	modelList, configured := os.LookupEnv("DETECTOR_ALLOWED_MODELS")
	if !configured {
		modelList = tokenizerModel
	}
	allowedModels := make(map[string]struct{})
	for _, name := range strings.Split(modelList, ",") {
		if name = strings.TrimSpace(name); name != "" {
			allowedModels[name] = struct{}{}
		}
	}

	return serverConfig{
		address:         listenAddress,
		tokenLimit:      limit,
		allowedModels:   allowedModels,
		trustedProxyIPs: trustedProxyIPs,
		tokenizer: tokenizeConfig{
			endpoint: setting("tokenize-url", *tokenizeURL, "VLLM_TOKENIZE_URL", defaultTokenizeURL),
			model:    tokenizerModel,
			apiKey:   os.Getenv("VLLM_TOKENIZE_API_KEY"),
		},
		detector: detector{key: key, threshold: p},
	}, nil
}

func proxyIPs(listenAddress string, local bool) (map[netip.Addr]struct{}, error) {
	if local {
		host, _, _ := net.SplitHostPort(listenAddress)
		ip, _ := netip.ParseAddr(host)
		if !ip.Unmap().IsLoopback() {
			return nil, errors.New("-local requires a loopback IP in DETECTOR_LISTEN (-listen)")
		}
		return nil, nil
	}

	trusted := make(map[netip.Addr]struct{})
	for _, value := range strings.Split(envOrDefault("DETECTOR_TRUSTED_PROXY_IPS", "127.0.0.1,::1"), ",") {
		ip, err := netip.ParseAddr(strings.TrimSpace(value))
		if err != nil || ip.IsUnspecified() || ip.Zone() != "" {
			return nil, errors.New("DETECTOR_TRUSTED_PROXY_IPS must list individual proxy IP addresses separated by commas")
		}
		trusted[ip.Unmap()] = struct{}{}
	}
	return trusted, nil
}

func validThreshold(value float64) bool {
	return value > 0 && value < 1
}

func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
