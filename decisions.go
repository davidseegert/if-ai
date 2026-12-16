package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

const (
	defaultDecisionsInstructions = "Choose the single catalog command that best matches the player's intent, or NONE if no command fits."
	maxDecisionChoices           = 254 // OpenRouter/Jev allows max 255 criteria entries (254 + "NONE")
)

type decisionPlaceholder struct {
	token   string
	typ     string // word, text, number, float, object
	varName string
	rangeOp string
}

type parsedCatalog struct {
	entries    []string
	objects    []string
	aliasHints map[string]string
}

func parseCatalogForDecisions(raw string) parsedCatalog {
	out := parsedCatalog{
		aliasHints: make(map[string]string),
	}
	seenEntries := make(map[string]bool)
	seenObjects := make(map[string]bool)

	addObj := func(name string) {
		clean := strings.TrimPrefix(strings.TrimSpace(name), "@")
		if clean == "" {
			return
		}
		key := strings.ToLower(clean)
		if !seenObjects[key] {
			seenObjects[key] = true
			out.objects = append(out.objects, clean)
		}
	}

	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "#"))
			if strings.HasPrefix(rest, "@") {
				if open := strings.IndexByte(rest, '('); open > 1 {
					objName := strings.TrimSpace(rest[1:open])
					if closeIdx := strings.LastIndexByte(rest, ')'); closeIdx > open {
						aliases := strings.TrimSpace(rest[open+1 : closeIdx])
						if objName != "" && aliases != "" {
							out.aliasHints[strings.ToLower(objName)] = aliases
							addObj(objName)
						}
					}
				}
			}
			continue
		}
		if !seenEntries[trimmed] {
			seenEntries[trimmed] = true
			out.entries = append(out.entries, trimmed)
		}
		if strings.HasPrefix(trimmed, "@") {
			rest := trimmed[1:]
			if bang := strings.IndexByte(rest, '!'); bang != -1 {
				addObj(rest[:bang])
			} else {
				addObj(rest)
			}
		}
	}
	return out
}

func describeCatalogEntry(entry string, aliasHints map[string]string) string {
	if strings.HasPrefix(entry, "!") {
		return "Execute command: " + strings.TrimSpace(entry[1:])
	}
	if strings.HasPrefix(entry, "@") {
		rest := entry[1:]
		if bang := strings.IndexByte(rest, '!'); bang != -1 {
			obj := strings.TrimSpace(rest[:bang])
			cmd := strings.TrimSpace(rest[bang+1:])
			if aliases, ok := aliasHints[strings.ToLower(obj)]; ok {
				return fmt.Sprintf("On object %s (also called: %s), execute: %s", obj, aliases, cmd)
			}
			return fmt.Sprintf("On object %s, execute: %s", obj, cmd)
		}
		obj := strings.TrimSpace(rest)
		if aliases, ok := aliasHints[strings.ToLower(obj)]; ok {
			return fmt.Sprintf("Inspect or look at object %s (also called: %s)", obj, aliases)
		}
		return fmt.Sprintf("Inspect or look at object %s", obj)
	}
	return entry
}

func buildDecisionState(req ResolveRequest) string {
	var b strings.Builder
	b.WriteString("PLAYER INPUT: ")
	b.WriteString(req.Input)
	if req.Room != "" {
		b.WriteString("\nROOM: ")
		b.WriteString(req.Room)
	}
	if req.Context != "" {
		b.WriteString("\nCONTEXT: ")
		b.WriteString(req.Context)
	}
	if req.Prompt != "" {
		b.WriteString("\nGAME INSTRUCTIONS: ")
		b.WriteString(req.Prompt)
	}
	return b.String()
}

type decisionAnswer struct {
	Type          string             `json:"type"`
	Choice        string             `json:"choice"`
	Value         any                `json:"value"`
	Probabilities map[string]float64 `json:"probabilities"`
	Probability   *float64           `json:"probability"`
	Confidence    *float64           `json:"confidence"`
}

func (a decisionAnswer) selectedChoice() string {
	if strings.TrimSpace(a.Choice) != "" {
		return strings.TrimSpace(a.Choice)
	}
	if s, ok := a.Value.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

type decisionsResponse struct {
	Answers map[string]decisionAnswer `json:"answers"`
}

func postDecisions(ctx context.Context, cfg Config, state string, questions map[string]any) (decisionsResponse, error) {
	payload := map[string]any{
		"model":     cfg.Model,
		"state":     state,
		"questions": questions,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return decisionsResponse{}, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, bytes.NewReader(body))
	if err != nil {
		return decisionsResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	if cfg.SiteURL != "" {
		httpReq.Header.Set("HTTP-Referer", cfg.SiteURL)
	}
	if cfg.AppName != "" {
		httpReq.Header.Set("X-Title", cfg.AppName)
	}

	respBody, status, err := doHTTPRequest(httpReq)
	if err != nil {
		return decisionsResponse{}, err
	}
	if status < 200 || status >= 300 {
		return decisionsResponse{}, fmt.Errorf("HTTP %d: %s", status, truncateDiagnostic(string(respBody), 240))
	}

	var parsed decisionsResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return decisionsResponse{}, fmt.Errorf("decode decisions response: %w", err)
	}
	return parsed, nil
}

func callDecisions(ctx context.Context, cfg Config, req ResolveRequest) (string, error) {
	cat := parseCatalogForDecisions(req.Catalog)
	if len(cat.entries) == 0 {
		return "", nil
	}

	state := buildDecisionState(req)
	instructions := defaultDecisionsInstructions
	if cfg.SystemPrompt != "" {
		instructions = cfg.SystemPrompt
	}

	// Pass 1: chunk catalog into <=254 entries (+ "NONE" = 255 max per choice question),
	// sent together in ONE single Decisions HTTP request.
	questions := make(map[string]any)
	chunkValid := make(map[string]map[string]bool)
	var chunkKeys []string

	for start := 0; start < len(cat.entries); start += maxDecisionChoices {
		end := start + maxDecisionChoices
		if end > len(cat.entries) {
			end = len(cat.entries)
		}
		qKey := "command"
		if len(cat.entries) > maxDecisionChoices {
			qKey = fmt.Sprintf("command_%d", len(chunkKeys))
		}
		chunkKeys = append(chunkKeys, qKey)

		criteria := make(map[string]string, (end-start)+1)
		validSet := make(map[string]bool, end-start)
		for _, entry := range cat.entries[start:end] {
			criteria[entry] = describeCatalogEntry(entry, cat.aliasHints)
			validSet[entry] = true
		}
		criteria["NONE"] = "None of the commands in this list match the player's intent."
		chunkValid[qKey] = validSet

		questions[qKey] = map[string]any{
			"type":         "choice",
			"instructions": instructions,
			"criteria":     criteria,
		}
	}

	resp, err := postDecisions(ctx, cfg, state, questions)
	if err != nil {
		return "", err
	}

	winner := ""
	bestScore := -1.0
	for _, qKey := range chunkKeys {
		ans, ok := resp.Answers[qKey]
		if !ok {
			continue
		}
		cand := ans.selectedChoice()
		if cand == "" || strings.EqualFold(cand, "NONE") || !chunkValid[qKey][cand] {
			continue
		}
		prob, hasProb := choiceConfidence(ans, cand)
		if cfg.MinConfidence > 0 && hasProb && prob < cfg.MinConfidence {
			continue
		}
		score := prob
		if !hasProb {
			score = 1.0
		}
		if winner == "" || score > bestScore {
			winner = cand
			bestScore = score
		}
	}

	if winner == "" {
		return "", nil
	}

	// If winning entry has no placeholders, we're done in one fast pass!
	placeholders := extractDecisionPlaceholders(winner)
	if len(placeholders) == 0 {
		return winner, nil
	}

	// Pass 2: resolve placeholders using batched `choice` questions (universally supported by Decisions/Jev).
	return fillDecisionPlaceholders(ctx, cfg, req, state, cat, winner, placeholders)
}

func fillDecisionPlaceholders(ctx context.Context, cfg Config, req ResolveRequest, state string, cat parsedCatalog, winner string, placeholders []decisionPlaceholder) (string, error) {
	resolved := make(map[int]string, len(placeholders))
	questions := make(map[string]any)
	validSets := make(map[string]map[string]bool)

	inputNumbers := extractNumericCandidates(req.Input)
	inputWords := extractWordCandidates(req.Input)

	for i, ph := range placeholders {
		qKey := fmt.Sprintf("p%d", i)
		switch ph.typ {
		case "number", "float":
			if len(inputNumbers) == 0 {
				return "", nil
			}
			if len(inputNumbers) == 1 {
				resolved[i] = inputNumbers[0]
				continue
			}
			criteria := make(map[string]string, len(inputNumbers)+1)
			valid := make(map[string]bool, len(inputNumbers))
			for _, num := range inputNumbers {
				criteria[num] = "The number " + num + " from PLAYER INPUT"
				valid[num] = true
			}
			criteria["NONE"] = "No matching number in PLAYER INPUT."
			validSets[qKey] = valid
			desc := fmt.Sprintf("Which number from PLAYER INPUT is %q in command %q?", ph.varName, winner)
			if ph.rangeOp != "" {
				desc += fmt.Sprintf(" Expected range: %s.", ph.rangeOp)
			}
			questions[qKey] = map[string]any{
				"type":         "choice",
				"instructions": desc,
				"criteria":     criteria,
			}

		case "object":
			if len(cat.objects) == 0 {
				return "", nil
			}
			limit := len(cat.objects)
			if limit > maxDecisionChoices {
				limit = maxDecisionChoices
			}
			criteria := make(map[string]string, limit+1)
			valid := make(map[string]bool, limit)
			for _, obj := range cat.objects[:limit] {
				if aliases, ok := cat.aliasHints[strings.ToLower(obj)]; ok {
					criteria[obj] = fmt.Sprintf("Object %s (also called: %s)", obj, aliases)
				} else {
					criteria[obj] = fmt.Sprintf("Object %s", obj)
				}
				valid[obj] = true
			}
			criteria["NONE"] = "No matching object mentioned in PLAYER INPUT."
			validSets[qKey] = valid
			questions[qKey] = map[string]any{
				"type":         "choice",
				"instructions": fmt.Sprintf("Which object corresponds to %q in command %q from PLAYER INPUT?", ph.varName, winner),
				"criteria":     criteria,
			}

		case "word":
			if len(inputWords) == 0 {
				return "", nil
			}
			limit := len(inputWords)
			if limit > maxDecisionChoices {
				limit = maxDecisionChoices
			}
			criteria := make(map[string]string, limit+1)
			valid := make(map[string]bool, limit)
			for _, w := range inputWords[:limit] {
				criteria[w] = "The word " + w + " from PLAYER INPUT"
				valid[w] = true
			}
			criteria["NONE"] = "No matching word in PLAYER INPUT."
			validSets[qKey] = valid
			questions[qKey] = map[string]any{
				"type":         "choice",
				"instructions": fmt.Sprintf("Which single word from PLAYER INPUT fills %q in command %q?", ph.varName, winner),
				"criteria":     criteria,
			}

		case "text":
			// Prefer a quoted phrase from PLAYER INPUT if present; otherwise use the raw trimmed input.
			if quoted := extractQuotedPhrase(req.Input); quoted != "" {
				resolved[i] = quoted
			} else {
				resolved[i] = strings.TrimSpace(req.Input)
			}
		}
	}

	if len(questions) > 0 {
		resp, err := postDecisions(ctx, cfg, state, questions)
		if err != nil {
			return "", err
		}
		for i := range placeholders {
			if _, already := resolved[i]; already {
				continue
			}
			qKey := fmt.Sprintf("p%d", i)
			ans, ok := resp.Answers[qKey]
			if !ok {
				return "", nil
			}
			cand := ans.selectedChoice()
			if cand == "" || strings.EqualFold(cand, "NONE") || !validSets[qKey][cand] {
				return "", nil
			}
			if cfg.MinConfidence > 0 {
				if prob, hasProb := choiceConfidence(ans, cand); hasProb && prob < cfg.MinConfidence {
					return "", nil
				}
			}
			resolved[i] = strings.TrimPrefix(cand, "@")
		}
	}

	filled := winner
	for i, ph := range placeholders {
		val := strings.TrimSpace(resolved[i])
		if val == "" {
			return "", nil
		}
		filled = strings.Replace(filled, ph.token, val, 1)
	}
	return filled, nil
}

func choiceConfidence(ans decisionAnswer, winner string) (float64, bool) {
	if len(ans.Probabilities) > 0 {
		if p, ok := ans.Probabilities[winner]; ok {
			return p, true
		}
	}
	if ans.Confidence != nil {
		return *ans.Confidence, true
	}
	if ans.Probability != nil {
		return *ans.Probability, true
	}
	return 0, false
}

var wordNumbers = map[string]string{
	"zero": "0", "one": "1", "two": "2", "three": "3", "four": "4",
	"five": "5", "six": "6", "seven": "7", "eight": "8", "nine": "9",
	"ten": "10", "eleven": "11", "twelve": "12", "fifteen": "15",
	"twenty": "20", "thirty": "30", "forty": "40", "fifty": "50",
	"hundred": "100",
}

func extractNumericCandidates(input string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, raw := range strings.Fields(input) {
		tok := strings.Trim(raw, ",.!?;:\"'()")
		if tok == "" {
			continue
		}
		if _, err := strconv.ParseFloat(tok, 64); err == nil {
			if !seen[tok] {
				seen[tok] = true
				out = append(out, tok)
			}
			continue
		}
		if mapped, ok := wordNumbers[strings.ToLower(tok)]; ok && !seen[mapped] {
			seen[mapped] = true
			out = append(out, mapped)
		}
	}
	return out
}

func extractWordCandidates(input string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, raw := range strings.Fields(input) {
		tok := strings.Trim(raw, ",.!?;:\"'()")
		if tok == "" {
			continue
		}
		low := strings.ToLower(tok)
		if !seen[low] {
			seen[low] = true
			out = append(out, tok)
		}
	}
	return out
}

func extractQuotedPhrase(input string) string {
	for _, q := range []byte{'"', '\''} {
		start := strings.IndexByte(input, q)
		if start == -1 {
			continue
		}
		end := strings.IndexByte(input[start+1:], q)
		if end > 0 {
			return strings.TrimSpace(input[start+1 : start+1+end])
		}
	}
	return ""
}

func extractDecisionPlaceholders(entry string) []decisionPlaceholder {
	var out []decisionPlaceholder
	for _, tok := range strings.Fields(entry) {
		if !strings.HasPrefix(tok, "<") || !strings.HasSuffix(tok, ">") || len(tok) < 4 {
			continue
		}
		inner := tok[1 : len(tok)-1]
		mainPart, rangePart, _ := strings.Cut(inner, ":")
		varIdx := strings.IndexAny(mainPart, "$&")
		if varIdx <= 0 || varIdx >= len(mainPart)-1 {
			continue
		}
		typ := strings.ToLower(mainPart[:varIdx])
		switch typ {
		case "word", "text", "number", "float", "object":
		default:
			continue
		}
		varName := strings.TrimLeft(mainPart[varIdx:], "$&")
		if varName == "" {
			continue
		}
		out = append(out, decisionPlaceholder{
			token:   tok,
			typ:     typ,
			varName: varName,
			rangeOp: rangePart,
		})
	}
	return out
}
