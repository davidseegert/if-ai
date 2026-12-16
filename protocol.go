package main

import (
	"fmt"
	"io"
	"strings"
)

const (
	SupportedProtocol = 1
	MaxRequestBytes   = 256 * 1024
)

type ResolveRequest struct {
	Input   string
	Catalog string
	Room    string
	Reason  string
	Context string
	Prompt  string
}

func readRequest(r io.Reader) (ResolveRequest, error) {
	limited := io.LimitReader(r, MaxRequestBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return ResolveRequest{}, fmt.Errorf("read stdin: %w", err)
	}
	if len(raw) > MaxRequestBytes {
		return ResolveRequest{}, fmt.Errorf("request exceeds max size (%d bytes)", MaxRequestBytes)
	}
	return parseRequest(string(raw))
}

func parseRequest(raw string) (ResolveRequest, error) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(raw, "\n")
	// Drop a single trailing empty element caused by final LF.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	fields := make(map[string]string)

	for i := 0; i < len(lines); {
		line := lines[i]
		if line == "" {
			i++
			continue
		}
		if strings.HasPrefix(line, "    ") {
			return ResolveRequest{}, fmt.Errorf("unexpected indented line %d outside block", i+1)
		}

		colonIdx := strings.IndexByte(line, ':')
		if colonIdx <= 0 {
			return ResolveRequest{}, fmt.Errorf("malformed field on line %d", i+1)
		}
		key := line[:colonIdx]
		if !isValidFieldKey(key) {
			return ResolveRequest{}, fmt.Errorf("invalid field key %q on line %d", key, i+1)
		}
		rest := line[colonIdx+1:]
		i++

		if rest == "" {
			// Block field (or empty scalar): consume all 4-space indented lines
			// and bare empty lines until the next non-empty line at column 0.
			var blockLines []string
			for i < len(lines) {
				bl := lines[i]
				if strings.HasPrefix(bl, "    ") {
					blockLines = append(blockLines, bl[4:])
					i++
					continue
				}
				if bl == "" {
					// Peek ahead: if another indented line follows, keep blank line inside block;
					// if EOF or next column-0 field follows, stop without adding stray trailing blanks.
					if hasMoreIndentedInBlock(lines, i+1) {
						blockLines = append(blockLines, "")
						i++
						continue
					}
					i++
					break
				}
				break
			}
			fields[key] = strings.Join(blockLines, "\n")
		} else if strings.HasPrefix(rest, " ") {
			fields[key] = rest[1:]
		} else {
			return ResolveRequest{}, fmt.Errorf("missing space after ':' for key %q on line %d", key, i)
		}
	}

	req := ResolveRequest{
		Input:   strings.TrimSpace(fields["input"]),
		Catalog: strings.TrimSpace(fields["catalog"]),
		Room:    strings.TrimSpace(fields["room"]),
		Reason:  strings.TrimSpace(fields["reason"]),
		Context: strings.TrimSpace(fields["context"]),
		Prompt:  strings.TrimSpace(fields["prompt"]),
	}
	if req.Input == "" {
		return ResolveRequest{}, fmt.Errorf("missing required field: input")
	}
	if req.Catalog == "" {
		return ResolveRequest{}, fmt.Errorf("missing required field: catalog")
	}
	return req, nil
}

func hasMoreIndentedInBlock(lines []string, start int) bool {
	for j := start; j < len(lines); j++ {
		if lines[j] == "" {
			continue
		}
		return strings.HasPrefix(lines[j], "    ")
	}
	return false
}

func isValidFieldKey(k string) bool {
	if k == "" {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}
