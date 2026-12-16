package main

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Config struct {
	Path             string
	Provider         string
	URL              string
	Model            string
	APIKey           string
	APIKeyEnv        string
	Temperature      float64
	MaxTokens        int
	ReasoningEffort  string
	MinConfidence    float64
	AnthropicVersion string
	SiteURL          string
	AppName          string
	SystemPrompt     string
}

func resolveConfigPath(explicit string) string {
	if strings.TrimSpace(explicit) != "" {
		return explicit
	}
	if envPath := strings.TrimSpace(os.Getenv("IF_AI_CONFIG")); envPath != "" {
		return envPath
	}
	// Default: ./ai.if in CWD
	if fileExists("ai.if") {
		return "ai.if"
	}
	// Next to executable
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "ai.if")
		if fileExists(cand) {
			return cand
		}
	}
	// User config dir (~/.config/if/ai.if)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cand := filepath.Join(home, ".config", "if", "ai.if")
		if fileExists(cand) {
			return cand
		}
	}
	return "ai.if"
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func loadConfig(explicitPath string) (Config, error) {
	cfg := Config{
		Provider:         "openai",
		Temperature:      0,
		MaxTokens:        1024,
		MinConfidence:    0.70,
		AnthropicVersion: "2023-06-01",
	}

	path := resolveConfigPath(explicitPath)
	cfg.Path = path

	kv := make(map[string]string)
	data, err := os.ReadFile(path)
	if err != nil {
		// If an explicit --config path was provided, missing file is always an error.
		if strings.TrimSpace(explicitPath) != "" {
			return cfg, fmt.Errorf("failed to read config %s: %w", path, err)
		}
		// Without an explicit path, allow purely env-configured setups.
		if os.Getenv("IF_AI_PROVIDER") == "" && os.Getenv("IF_AI_URL") == "" && os.Getenv("IF_AI_MODEL") == "" {
			return cfg, fmt.Errorf("config file not found: %s", path)
		}
	} else {
		kv = parseIFConfig(string(data))
	}

	if v := kv["provider"]; v != "" {
		cfg.Provider = strings.ToLower(strings.TrimSpace(v))
	}
	if v := kv["url"]; v != "" {
		cfg.URL = strings.TrimSpace(v)
	}
	if v := kv["model"]; v != "" {
		cfg.Model = strings.TrimSpace(v)
	}
	if v := kv["api_key_env"]; v != "" {
		cfg.APIKeyEnv = strings.TrimSpace(v)
	}
	if v := kv["api_key"]; v != "" {
		cfg.APIKey = strings.TrimSpace(v)
	}
	if v := kv["temperature"]; v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			cfg.Temperature = f
		}
	}
	if v := kv["max_tokens"]; v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.MaxTokens = n
		}
	}
	if v := kv["reasoning_effort"]; v != "" {
		cfg.ReasoningEffort = strings.ToLower(strings.TrimSpace(v))
	}
	if v := kv["min_confidence"]; v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 && f <= 1 {
			cfg.MinConfidence = f
		}
	}
	if v := kv["anthropic_version"]; v != "" {
		cfg.AnthropicVersion = strings.TrimSpace(v)
	}
	if v := kv["site_url"]; v != "" {
		cfg.SiteURL = strings.TrimSpace(v)
	}
	if v := kv["app_name"]; v != "" {
		cfg.AppName = strings.TrimSpace(v)
	}
	if v := kv["system_prompt"]; v != "" {
		cfg.SystemPrompt = strings.TrimSpace(v)
	}

	// Environment variable overrides
	if v := strings.TrimSpace(os.Getenv("IF_AI_PROVIDER")); v != "" {
		cfg.Provider = strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("IF_AI_URL")); v != "" {
		cfg.URL = v
	}
	if v := strings.TrimSpace(os.Getenv("IF_AI_MODEL")); v != "" {
		cfg.Model = v
	}
	if v := strings.TrimSpace(os.Getenv("IF_AI_API_KEY_ENV")); v != "" {
		cfg.APIKeyEnv = v
	}
	if v := strings.TrimSpace(os.Getenv("IF_AI_API_KEY")); v != "" {
		cfg.APIKey = v
	}
	if v := strings.TrimSpace(os.Getenv("IF_AI_MIN_CONFIDENCE")); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 && f <= 1 {
			cfg.MinConfidence = f
		}
	}
	if v := strings.TrimSpace(os.Getenv("IF_AI_SYSTEM_PROMPT")); v != "" {
		cfg.SystemPrompt = v
	}
	if v := strings.TrimSpace(os.Getenv("IF_AI_REASONING_EFFORT")); v != "" {
		cfg.ReasoningEffort = strings.ToLower(v)
	}

	// Default URL per provider
	if cfg.URL == "" {
		switch cfg.Provider {
		case "openai":
			cfg.URL = "http://127.0.0.1:11434/v1/chat/completions"
		case "anthropic":
			cfg.URL = "https://api.anthropic.com/v1/messages"
		case "replicate":
			cfg.URL = "https://api.replicate.com/v1/predictions"
		case "decisions":
			cfg.URL = "https://openrouter.ai/api/alpha/decisions"
		}
	}

	// Resolve API key from referenced env var (takes precedence over inline key)
	if cfg.APIKeyEnv != "" {
		if v := strings.TrimSpace(os.Getenv(cfg.APIKeyEnv)); v != "" {
			cfg.APIKey = v
		}
	}

	return cfg, nil
}

func (c Config) validate() error {
	switch c.Provider {
	case "openai", "anthropic", "replicate", "decisions":
	default:
		return fmt.Errorf("unsupported provider %q (expected openai, anthropic, replicate, or decisions)", c.Provider)
	}

	if c.URL == "" {
		return fmt.Errorf("missing url")
	}
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("invalid url %q", c.URL)
	}

	if c.Provider != "replicate" && c.Model == "" {
		return fmt.Errorf("missing model")
	}

	if !isLoopbackHost(u.Hostname()) && c.APIKey == "" {
		if c.APIKeyEnv != "" {
			return fmt.Errorf("missing API key: environment variable %s is empty", c.APIKeyEnv)
		}
		return fmt.Errorf("missing API key: set api_key_env or api_key")
	}

	return nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// parseIFConfig parses single-line (`$ key value`) and multi-line (`$ key` + indented block)
// variable definitions from a .if config file.
// Inside a multi-line block:
//   - `|` lines are verbatim raw lines (`| text` -> `text`, bare `|` -> empty line).
//   - plain indented lines ignore `'` comments and strip block indentation.
func parseIFConfig(content string) map[string]string {
	out := make(map[string]string)
	raw := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(raw, "\n")

	for i := 0; i < len(lines); {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "'") {
			i++
			continue
		}

		declIndent := leadingIndentWidth(line)
		tokens := tokenizeIFLine(trimmed)
		if len(tokens) < 2 || tokens[0] != "$" {
			i++
			continue
		}
		key := strings.TrimPrefix(tokens[1], "$")
		i++

		if len(tokens) >= 3 {
			val := strings.Join(tokens[2:], " ")
			if unquoted, err := strconv.Unquote(val); err == nil {
				val = unquoted
			}
			out[key] = val
			continue
		}

		// Multi-line block: `$ key` with no value on the same line.
		var blockLines []string
		for i < len(lines) {
			bl := lines[i]
			blTrim := strings.TrimSpace(bl)
			if blTrim == "" {
				if hasMoreIndentedConfigLines(lines, i+1, declIndent) {
					blockLines = append(blockLines, "")
					i++
					continue
				}
				i++
				break
			}
			blIndent := leadingIndentWidth(bl)
			if blIndent <= declIndent {
				break
			}
			if strings.HasPrefix(blTrim, "|") {
				rest := blTrim[1:]
				if strings.HasPrefix(rest, " ") {
					rest = rest[1:]
				} else if strings.HasPrefix(rest, "\u00a0") {
					rest = strings.TrimPrefix(rest, "\u00a0")
				}
				blockLines = append(blockLines, rest)
			} else if !strings.HasPrefix(blTrim, "'") {
				blockLines = append(blockLines, blTrim)
			}
			i++
		}
		out[key] = strings.Join(blockLines, "\n")
	}
	return out
}

func leadingIndentWidth(line string) int {
	n := 0
	for i := 0; i < len(line); i++ {
		if line[i] == ' ' {
			n++
		} else if line[i] == '\t' {
			n += 4
		} else {
			break
		}
	}
	return n
}

func hasMoreIndentedConfigLines(lines []string, start int, declIndent int) bool {
	for j := start; j < len(lines); j++ {
		t := strings.TrimSpace(lines[j])
		if t == "" {
			continue
		}
		return leadingIndentWidth(lines[j]) > declIndent
	}
	return false
}

func tokenizeIFLine(line string) []string {
	var tokens []string
	var cur strings.Builder
	inQuote := false
	escaped := false

	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && inQuote {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if ch == '"' {
			inQuote = !inQuote
			cur.WriteByte(ch)
			continue
		}
		if !inQuote && ch == '\'' {
			// Rest of line is a comment
			break
		}
		if !inQuote && (ch == ' ' || ch == '\t') {
			if cur.Len() > 0 {
				tokens = append(tokens, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}
