package security

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
)

var (
	pemPrivateKeyPattern = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`)
	dsnCredsPattern      = regexp.MustCompile(`((?:postgres|postgresql|mysql|mongodb|amqp|redis):\/\/)([^:\s\/]+):([^@\s\/]+)@`)
	bearerJWTPattern     = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9\-_]+\.[A-Za-z0-9\-_]+\.[A-Za-z0-9\-_]+`)
	awsAccessKeyPattern  = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	highEntropyTokenRe   = regexp.MustCompile(`[A-Za-z0-9\-_=+/]{24,}`)

	sensitiveHeaderNames = map[string]struct{}{
		"authorization": {},
		"x-api-key":     {},
		"cookie":        {},
		"set-cookie":    {},
	}
)

// Redactor masks credentials, tokens, and high-entropy secrets before text is persisted
// to SQLite, emitted over SSE, or sent to local BYO-CLI agents.
type Redactor struct {
	enabled        bool
	envSecrets     []string
	customPatterns []*regexp.Regexp
}

// Option configures a Redactor instance.
type Option func(*Redactor) error

// WithEnabled toggles secret redaction (defaults to true).
func WithEnabled(enabled bool) Option {
	return func(r *Redactor) error {
		r.enabled = enabled
		return nil
	}
}

// WithEnvSecrets registers literal sensitive values loaded from .env files.
// Values shorter than 6 characters are ignored to avoid false-positive masking.
func WithEnvSecrets(values []string) Option {
	return func(r *Redactor) error {
		seen := make(map[string]struct{}, len(values))
		for _, v := range values {
			if len(v) < 6 {
				continue
			}
			if _, ok := seen[v]; ok {
				continue
			}
			seen[v] = struct{}{}
			r.envSecrets = append(r.envSecrets, v)
		}
		// Replace longer secrets first to prevent partial replacements.
		sort.Slice(r.envSecrets, func(i, j int) bool {
			return len(r.envSecrets[i]) > len(r.envSecrets[j])
		})
		return nil
	}
}

// WithCustomPatterns compiles additional regex patterns from security.custom_redact_patterns.
func WithCustomPatterns(patterns []string) Option {
	return func(r *Redactor) error {
		for _, p := range patterns {
			if strings.TrimSpace(p) == "" {
				continue
			}
			re, err := regexp.Compile(p)
			if err != nil {
				return fmt.Errorf("compile custom redact pattern %q: %w", p, err)
			}
			r.customPatterns = append(r.customPatterns, re)
		}
		return nil
	}
}

// NewRedactor constructs a Redactor with deterministic default rules.
func NewRedactor(opts ...Option) (*Redactor, error) {
	r := &Redactor{enabled: true}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(r); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// RedactString replaces all recognized secret patterns in s.
func (r *Redactor) RedactString(s string) string {
	if r == nil || !r.enabled || s == "" {
		return s
	}

	out := pemPrivateKeyPattern.ReplaceAllString(s, "[REDACTED:PRIVATE_KEY]")
	out = dsnCredsPattern.ReplaceAllString(out, "${1}[REDACTED:DSN_CREDENTIALS]@")
	out = bearerJWTPattern.ReplaceAllString(out, "Bearer [REDACTED:JWT]")
	out = awsAccessKeyPattern.ReplaceAllString(out, "[REDACTED:AWS_KEY]")

	for _, secret := range r.envSecrets {
		if strings.Contains(out, secret) {
			out = strings.ReplaceAll(out, secret, "[REDACTED:ENV_SECRET]")
		}
	}

	for _, re := range r.customPatterns {
		out = re.ReplaceAllString(out, "[REDACTED:CUSTOM]")
	}

	return out
}

// RedactHeaders returns a redacted copy of HTTP headers, applying Shannon entropy checks
// on sensitive headers (Authorization, X-Api-Key, Cookie, Set-Cookie).
func (r *Redactor) RedactHeaders(headers map[string]string) map[string]string {
	if headers == nil {
		return nil
	}
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		redacted := r.RedactString(v)
		if r != nil && r.enabled {
			if _, sensitive := sensitiveHeaderNames[strings.ToLower(k)]; sensitive {
				redacted = redactHighEntropyTokens(redacted)
			}
		}
		out[k] = redacted
	}
	return out
}

// RedactMap returns a deep-copied map with all string values sanitized.
func (r *Redactor) RedactMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = r.redactValue(v)
	}
	return out
}

func (r *Redactor) redactValue(v any) any {
	switch tv := v.(type) {
	case string:
		return r.RedactString(tv)
	case map[string]any:
		return r.RedactMap(tv)
	case []any:
		cp := make([]any, len(tv))
		for i, elem := range tv {
			cp[i] = r.redactValue(elem)
		}
		return cp
	case []string:
		cp := make([]string, len(tv))
		for i, elem := range tv {
			cp[i] = r.RedactString(elem)
		}
		return cp
	default:
		return v
	}
}

func redactHighEntropyTokens(s string) string {
	return highEntropyTokenRe.ReplaceAllStringFunc(s, func(tok string) string {
		if strings.Contains(tok, "REDACTED") {
			return tok
		}
		if shannonEntropy(tok) >= 4.2 {
			return "[REDACTED:HIGH_ENTROPY]"
		}
		return tok
	})
}

func shannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	var counts [256]int
	for i := 0; i < len(s); i++ {
		counts[s[i]]++
	}
	n := float64(len(s))
	var entropy float64
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		entropy -= p * math.Log2(p)
	}
	return entropy
}
