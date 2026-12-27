package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/pya-h/JobMate/internal/domain"
)

// EnvVar holds a single parsed key/value assignment from a .env file.
type EnvVar struct {
	Key   string
	Value string
}

// LoadDotEnv reads a .env file if it exists and sets variables that are not
// already present in the process environment. Missing files are ignored.
func LoadDotEnv(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read %s: %w", path, err)
	}
	vars, err := ParseDotEnv(raw)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	// Snapshot keys already set in the process environment so duplicate lines
	// within the same .env file resolve last-wins without overriding caller env.
	existing := make(map[string]bool, len(vars))
	deduped := make([]EnvVar, 0, len(vars))
	pos := make(map[string]int, len(vars))
	for _, kv := range vars {
		if _, seen := existing[kv.Key]; !seen {
			_, present := os.LookupEnv(kv.Key)
			existing[kv.Key] = present
		}
		if existing[kv.Key] {
			continue
		}
		if idx, ok := pos[kv.Key]; ok {
			deduped[idx] = kv
			continue
		}
		pos[kv.Key] = len(deduped)
		deduped = append(deduped, kv)
	}
	for _, kv := range deduped {
		if err := os.Setenv(kv.Key, kv.Value); err != nil {
			return fmt.Errorf("set env %s from %s: %w", kv.Key, path, err)
		}
	}
	return nil
}

// ParseDotEnv parses KEY=VALUE lines supporting optional export prefixes,
// comments, and single/double quoted values without echoing secret values on error.
func ParseDotEnv(data []byte) ([]EnvVar, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	lines := strings.Split(string(data), "\n")
	out := make([]EnvVar, 0, len(lines))

	for i, rawLine := range lines {
		lineNo := i + 1
		line := strings.TrimRight(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "export ") || strings.HasPrefix(trimmed, "export\t") {
			trimmed = strings.TrimSpace(trimmed[len("export"):])
		}
		key, valRaw, ok := strings.Cut(trimmed, "=")
		if !ok {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "config.ParseDotEnv", fmt.Sprintf("line %d: expected KEY=VALUE", lineNo), nil)
		}
		key = strings.TrimSpace(key)
		if !isValidEnvKey(key) {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "config.ParseDotEnv", fmt.Sprintf("line %d: invalid environment variable name", lineNo), nil)
		}
		val, err := parseDotEnvValue(valRaw, lineNo)
		if err != nil {
			return nil, err
		}
		out = append(out, EnvVar{Key: key, Value: val})
	}
	return out, nil
}

func isValidEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func parseDotEnvValue(raw string, lineNo int) (string, error) {
	s := strings.TrimLeft(raw, " \t")
	if s == "" {
		return "", nil
	}
	quote := s[0]
	if quote == '\'' || quote == '"' {
		var b strings.Builder
		escaped := false
		closed := false
		rest := ""
		for i := 1; i < len(s); i++ {
			c := s[i]
			if quote == '"' && escaped {
				switch c {
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				case '"', '\\':
					b.WriteByte(c)
				default:
					b.WriteByte('\\')
					b.WriteByte(c)
				}
				escaped = false
				continue
			}
			if quote == '"' && c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				closed = true
				rest = strings.TrimSpace(s[i+1:])
				break
			}
			b.WriteByte(c)
		}
		if !closed {
			return "", domain.NewError(domain.ErrKindValidationFailed, "config.ParseDotEnv", fmt.Sprintf("line %d: unterminated quoted value", lineNo), nil)
		}
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", domain.NewError(domain.ErrKindValidationFailed, "config.ParseDotEnv", fmt.Sprintf("line %d: unexpected trailing characters after quoted value", lineNo), nil)
		}
		return b.String(), nil
	}

	// Strip inline comment only when preceded by whitespace so URL fragments stay intact.
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && i > 0 && (s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimSpace(s[:i]), nil
		}
	}
	return strings.TrimSpace(s), nil
}
