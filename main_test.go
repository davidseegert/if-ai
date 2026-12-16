package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseRequest(t *testing.T) {
	raw := strings.Join([]string{
		"room: bank",
		"reason: unknown_command",
		"unknown_future_field: ignored",
		"input:",
		"    grab the lantern",
		"catalog:",
		"    !look",
		"    ",
		"    @lamp!take",
		"",
		"    @door!open",
		"prompt:",
		"    Prefer in-room objects.",
		"",
	}, "\n")

	req, err := parseRequest(raw)
	if err != nil {
		t.Fatalf("parseRequest failed: %v", err)
	}
	if req.Room != "bank" {
		t.Errorf("Room = %q, want %q", req.Room, "bank")
	}
	if req.Reason != "unknown_command" {
		t.Errorf("Reason = %q, want %q", req.Reason, "unknown_command")
	}
	if req.Input != "grab the lantern" {
		t.Errorf("Input = %q, want %q", req.Input, "grab the lantern")
	}
	wantCatalog := "!look\n\n@lamp!take\n\n@door!open"
	if req.Catalog != wantCatalog {
		t.Errorf("Catalog = %q, want %q", req.Catalog, wantCatalog)
	}
	if req.Prompt != "Prefer in-room objects." {
		t.Errorf("Prompt = %q", req.Prompt)
	}
}

func TestParseRequestCRLFAndErrors(t *testing.T) {
	raw := "input:\r\n    look around\r\ncatalog:\r\n    !look\r\n"
	req, err := parseRequest(raw)
	if err != nil {
		t.Fatalf("CRLF parseRequest failed: %v", err)
	}
	if req.Input != "look around" || req.Catalog != "!look" {
		t.Fatalf("unexpected CRLF parse: %+v", req)
	}

	if _, err := parseRequest("input:\n    hello\n"); err == nil {
		t.Error("expected error for missing catalog")
	}
	if _, err := parseRequest("    stray indent\n"); err == nil {
		t.Error("expected error for stray indented line")
	}
}

func TestOpenAIProviderAndNormalization(t *testing.T) {
	const secretKey = "sk-test-secret-999"
	var gotAuth string
	var gotSystem string
	var gotUser string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var body struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		for _, m := range body.Messages {
			if m.Role == "system" {
				gotSystem = m.Content
			}
			if m.Role == "user" {
				gotUser = m.Content
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + "```\\n@lamp!take\\n```" + `"}}]}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "ai.if")
	t.Setenv("TEST_OPENAI_KEY", secretKey)
	cfgContent := strings.Join([]string{
		`' comment line`,
		`$ provider "openai"`,
		`$ url "` + srv.URL + `"`,
		`$ model "gpt-4o-mini"`,
		`$ api_key_env "TEST_OPENAI_KEY"`,
	}, "\n")
	if err := os.WriteFile(cfgPath, []byte(cfgContent), 0644); err != nil {
		t.Fatal(err)
	}

	stdin := strings.NewReader("input:\n    snatch the glowing light\ncatalog:\n    !look\n    @lamp!take\n")
	var stdout, stderr bytes.Buffer
	code := run([]string{"--protocol", "1", "--timeout", "3000", "--config", cfgPath}, stdin, &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "@lamp!take" {
		t.Errorf("stdout = %q, want %q", stdout.String(), "@lamp!take")
	}
	if gotAuth != "Bearer "+secretKey {
		t.Errorf("Authorization header = %q, want Bearer key", gotAuth)
	}
	if !strings.Contains(gotSystem, "@lamp!take") {
		t.Errorf("system prompt missing catalog")
	}
	if strings.Contains(gotSystem, "snatch the glowing light") {
		t.Errorf("player input leaked into system prompt")
	}
	if gotUser != "snatch the glowing light" {
		t.Errorf("user message = %q, want %q", gotUser, "snatch the glowing light")
	}
}

func TestAnthropicProvider(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "ant-key" {
			http.Error(w, "missing key", 401)
			return
		}
		if r.Header.Get("anthropic-version") == "" {
			http.Error(w, "missing version", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"@merchant!sell 3 apple for 50"}]}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "ai.if")
	cfgContent := "$ provider \"anthropic\"\n$ url \"" + srv.URL + "\"\n$ model \"claude-haiku\"\n$ api_key \"ant-key\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfgContent), 0644); err != nil {
		t.Fatal(err)
	}

	stdin := strings.NewReader("input:\n    sell 3 apples for 50\ncatalog:\n    @merchant!sell <number$amount> <object$item> for <number$price>\n")
	var stdout, stderr bytes.Buffer
	code := run([]string{"--protocol", "1", "--timeout", "3000", "--config", cfgPath}, stdin, &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "@merchant!sell 3 apple for 50" {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestReplicateProviderPolling(t *testing.T) {
	var polls int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{"status":"processing","urls":{"get":"` + srvURL + `/poll"}}`))
			return
		}
		if atomic.AddInt32(&polls, 1) >= 1 {
			_, _ = w.Write([]byte(`{"status":"succeeded","output":["!","look"]}`))
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "ai.if")
	cfgContent := "$ provider \"replicate\"\n$ url \"" + srv.URL + "\"\n$ api_key \"rep-key\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfgContent), 0644); err != nil {
		t.Fatal(err)
	}

	stdin := strings.NewReader("input:\n    look around\ncatalog:\n    !look\n")
	var stdout, stderr bytes.Buffer
	code := run([]string{"--protocol", "1", "--timeout", "3000", "--config", cfgPath}, stdin, &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "!look" {
		t.Errorf("stdout = %q, want !look", stdout.String())
	}
}

func TestNoneMultilineAndExitCodes(t *testing.T) {
	// 1. Unsupported protocol -> exit 2
	var stdout, stderr bytes.Buffer
	code := run([]string{"--protocol", "99"}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitBadRequest || !strings.Contains(stderr.String(), "unsupported protocol") {
		t.Errorf("protocol mismatch: code=%d stderr=%q", code, stderr.String())
	}

	// 2. Missing credentials on non-loopback -> exit 3
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "ai.if")
	_ = os.WriteFile(cfgPath, []byte("$ provider \"openai\"\n$ url \"https://api.openai.com/v1/chat/completions\"\n$ model \"gpt-4o-mini\"\n$ api_key_env \"UNSET_IF_AI_KEY_XYZ\"\n"), 0644)
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"--config", cfgPath}, strings.NewReader("input:\n    hi\ncatalog:\n    !look\n"), &stdout, &stderr)
	if code != ExitConfigError || !strings.Contains(stderr.String(), "UNSET_IF_AI_KEY_XYZ") {
		t.Errorf("missing key: code=%d stderr=%q", code, stderr.String())
	}

	// 3. NONE response -> exit 0 + empty stdout
	noneSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"NONE"}}]}`))
	}))
	defer noneSrv.Close()
	_ = os.WriteFile(cfgPath, []byte("$ provider \"openai\"\n$ url \""+noneSrv.URL+"\"\n$ model \"local\"\n"), 0644)
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"--config", cfgPath}, strings.NewReader("input:\n    dance\ncatalog:\n    !look\n"), &stdout, &stderr)
	if code != ExitOK || stdout.String() != "" {
		t.Errorf("NONE response: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	// 4. Timeout -> exit 5, no secret leaked
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer slowSrv.Close()
	_ = os.WriteFile(cfgPath, []byte("$ provider \"openai\"\n$ url \""+slowSrv.URL+"\"\n$ model \"local\"\n$ api_key \"super-secret-value\"\n"), 0644)
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"--timeout", "100", "--config", cfgPath}, strings.NewReader("input:\n    hi\ncatalog:\n    !look\n"), &stdout, &stderr)
	if code != ExitProviderTime {
		t.Errorf("timeout: code=%d want=%d stderr=%q", code, ExitProviderTime, stderr.String())
	}
	if strings.Contains(stderr.String(), "super-secret-value") {
		t.Errorf("secret leaked in stderr: %q", stderr.String())
	}

	// 5. --version and --check
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"--version"}, strings.NewReader(""), &stdout, &stderr); code != ExitOK || !strings.Contains(stdout.String(), "if-ai") {
		t.Errorf("--version: code=%d stdout=%q", code, stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"--check", "--config", cfgPath}, strings.NewReader(""), &stdout, &stderr); code != ExitOK || !strings.Contains(stdout.String(), "ok") {
		t.Errorf("--check: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestDecisionsProviderSinglePassAndConfidence(t *testing.T) {
	var calls int32
	var gotCriteria map[string]string
	prob := 0.91

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		var body struct {
			Model     string `json:"model"`
			State     string `json:"state"`
			Questions map[string]struct {
				Type     string            `json:"type"`
				Criteria map[string]string `json:"criteria"`
			} `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		gotCriteria = body.Questions["command"].Criteria
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"command": map[string]any{
					"type":   "choice",
					"choice": "@key2!take",
					"probabilities": map[string]float64{
						"@key2!take": prob,
						"NONE":       1 - prob,
					},
					"confidence": prob,
				},
			},
		})
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "ai.if")
	cfgContent := strings.Join([]string{
		`$ provider "decisions"`,
		`$ url "` + srv.URL + `"`,
		`$ model "typesafe/jev-1.13"`,
		`$ min_confidence 0.75`,
	}, "\n")
	if err := os.WriteFile(cfgPath, []byte(cfgContent), 0644); err != nil {
		t.Fatal(err)
	}

	reqText := "input:\n    grab the brass key\ncatalog:\n    # @key2 (brass key)\n    !look\n    @key2!take\n"

	// High confidence -> resolves in 1 call
	var stdout, stderr bytes.Buffer
	code := run([]string{"--protocol", "1", "--timeout", "3000", "--config", cfgPath}, strings.NewReader(reqText), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "@key2!take" {
		t.Errorf("stdout = %q, want @key2!take", stdout.String())
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Errorf("expected 1 HTTP call for parameterless command, got %d", calls)
	}
	if !strings.Contains(gotCriteria["@key2!take"], "brass key") {
		t.Errorf("expected alias hint in criteria, got %q", gotCriteria["@key2!take"])
	}

	// Low confidence -> returns empty (no match)
	prob = 0.42
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"--protocol", "1", "--timeout", "3000", "--config", cfgPath}, strings.NewReader(reqText), &stdout, &stderr)
	if code != ExitOK || stdout.String() != "" {
		t.Errorf("low confidence should return empty stdout: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestDecisionsProviderTwoPassPlaceholders(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		var body struct {
			Questions map[string]struct {
				Type string `json:"type"`
			} `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"command": map[string]any{
						"type":   "choice",
						"choice": "@merchant!sell <number$amount:1..99> <object$item> for <number$price>",
						"probabilities": map[string]float64{
							"@merchant!sell <number$amount:1..99> <object$item> for <number$price>": 0.96,
						},
						"confidence": 0.96,
					},
				},
			})
			return
		}
		// Pass 2: all placeholder questions use `choice`
		if body.Questions["p0"].Type != "choice" || body.Questions["p1"].Type != "choice" || body.Questions["p2"].Type != "choice" {
			http.Error(w, "unexpected placeholder question types", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"p0": map[string]any{"type": "choice", "choice": "3", "probabilities": map[string]float64{"3": 0.95}},
				"p1": map[string]any{"type": "choice", "choice": "apple", "probabilities": map[string]float64{"apple": 0.95}},
				"p2": map[string]any{"type": "choice", "choice": "50", "probabilities": map[string]float64{"50": 0.95}},
			},
		})
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "ai.if")
	_ = os.WriteFile(cfgPath, []byte("$ provider \"decisions\"\n$ url \""+srv.URL+"\"\n$ model \"typesafe/jev-1.13\"\n"), 0644)

	reqText := "input:\n    offer the merchant 3 apples for 50 gold\ncatalog:\n    !look\n    @apple\n    @merchant!sell <number$amount:1..99> <object$item> for <number$price>\n"
	var stdout, stderr bytes.Buffer
	code := run([]string{"--protocol", "1", "--timeout", "3000", "--config", cfgPath}, strings.NewReader(reqText), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "@merchant!sell 3 apple for 50" {
		t.Errorf("stdout = %q, want %q", stdout.String(), "@merchant!sell 3 apple for 50")
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Errorf("expected 2 HTTP calls for placeholder command, got %d", calls)
	}
}

func TestSystemPromptOverride(t *testing.T) {
	var gotSystem string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, m := range body.Messages {
			if m.Role == "system" {
				gotSystem = m.Content
			}
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"!look"}}]}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "ai.if")

	// 1. Multi-line `|` raw block preserves exact leading spaces, blank lines, and apostrophes
	cfgRaw := strings.Join([]string{
		`$ provider "openai"`,
		`$ url "` + srv.URL + `"`,
		`$ model "local"`,
		`$ system_prompt`,
		`    | LINE ONE`,
		`    |   INDENTED LINE`,
		`    |`,
		`    | ' literal apostrophe`,
	}, "\n")
	_ = os.WriteFile(cfgPath, []byte(cfgRaw), 0644)

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfgPath}, strings.NewReader("input:\n    peek\ncatalog:\n    !look\n"), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("pipe block failed: code=%d stderr=%q", code, stderr.String())
	}
	wantPipePrefix := "LINE ONE\n  INDENTED LINE\n\n' literal apostrophe"
	if !strings.HasPrefix(gotSystem, wantPipePrefix) {
		t.Errorf("pipe block system prompt = %q, want prefix %q", gotSystem, wantPipePrefix)
	}

	// 2. Plain indented multi-line block (strips ' comments)
	cfgPlain := strings.Join([]string{
		`$ provider "openai"`,
		`$ url "` + srv.URL + `"`,
		`$ model "local"`,
		`$ system_prompt`,
		`    ' comment ignored`,
		`    PLAIN LINE ONE`,
		`    PLAIN LINE TWO`,
	}, "\n")
	_ = os.WriteFile(cfgPath, []byte(cfgPlain), 0644)

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"--config", cfgPath}, strings.NewReader("input:\n    peek\ncatalog:\n    !look\n"), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("plain block failed: code=%d stderr=%q", code, stderr.String())
	}
	if !strings.HasPrefix(gotSystem, "PLAIN LINE ONE\nPLAIN LINE TWO") || strings.Contains(gotSystem, "comment ignored") {
		t.Errorf("plain block system prompt = %q", gotSystem)
	}
}
