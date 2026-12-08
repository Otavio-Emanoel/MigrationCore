package security

import (
	"strings"
	"testing"
)

func TestRedactorMasksAllSecretCategories(t *testing.T) {
	t.Parallel()

	r, err := NewRedactor(
		WithEnvSecrets([]string{"super_secret_db_pass_99", "short"}),
		WithCustomPatterns([]string{`MC_INTERNAL_[A-Z0-9_]+`}),
	)
	if err != nil {
		t.Fatalf("NewRedactor failed: %v", err)
	}

	tests := []struct {
		name      string
		input     string
		wantSub   string
		forbidSub string
	}{
		{
			name:      "aws access key",
			input:     "failed auth with key AKIAIOSFODNN7EXAMPLE in logs",
			wantSub:   "[REDACTED:AWS_KEY]",
			forbidSub: "AKIAIOSFODNN7EXAMPLE",
		},
		{
			name:      "bearer jwt",
			input:     "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjMifQ.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
			wantSub:   "Bearer [REDACTED:JWT]",
			forbidSub: "eyJhbGciOiJIUzI1NiJ9",
		},
		{
			name:      "postgres dsn credentials",
			input:     "connecting to postgres://orders_user:my_real_password@db.internal:5432/orders",
			wantSub:   "postgres://[REDACTED:DSN_CREDENTIALS]@db.internal:5432/orders",
			forbidSub: "my_real_password",
		},
		{
			name:      "pem private key",
			input:     "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEAtoken\n-----END RSA PRIVATE KEY-----",
			wantSub:   "[REDACTED:PRIVATE_KEY]",
			forbidSub: "MIIEpAIBAAKCAQEAtoken",
		},
		{
			name:      "env literal secret >= 6 chars",
			input:     "config loaded pass=super_secret_db_pass_99 ok",
			wantSub:   "[REDACTED:ENV_SECRET]",
			forbidSub: "super_secret_db_pass_99",
		},
		{
			name:      "short env secret ignored",
			input:     "short word remains intact",
			wantSub:   "short word remains intact",
			forbidSub: "[REDACTED:ENV_SECRET]",
		},
		{
			name:      "custom pattern",
			input:     "token MC_INTERNAL_TOKEN_ABC123 leaked",
			wantSub:   "[REDACTED:CUSTOM]",
			forbidSub: "MC_INTERNAL_TOKEN_ABC123",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := r.RedactString(tt.input)
			if !strings.Contains(got, tt.wantSub) {
				t.Errorf("got %q; want substring %q", got, tt.wantSub)
			}
			if tt.forbidSub != "" && strings.Contains(got, tt.forbidSub) {
				t.Errorf("got %q; forbidden substring %q still present", got, tt.forbidSub)
			}
		})
	}
}

func TestRedactHeadersEntropyAndSafeHeaders(t *testing.T) {
	t.Parallel()

	r, err := NewRedactor()
	if err != nil {
		t.Fatal(err)
	}

	headers := map[string]string{
		"X-Api-Key":    "a9F4kL2mP8qR1tV7wX3zB6nC5vY0dE2j",
		"Content-Type": "application/json",
		"X-Request-Id": "order-1234567890-abcdef",
	}

	got := r.RedactHeaders(headers)
	if got["X-Api-Key"] != "[REDACTED:HIGH_ENTROPY]" {
		t.Errorf("expected high-entropy X-Api-Key to be redacted, got %q", got["X-Api-Key"])
	}
	if got["Content-Type"] != "application/json" {
		t.Errorf("expected Content-Type unchanged, got %q", got["Content-Type"])
	}
	if got["X-Request-Id"] != "order-1234567890-abcdef" {
		t.Errorf("expected non-sensitive header unchanged, got %q", got["X-Request-Id"])
	}
}

func TestRedactMapRecursiveAndDisabled(t *testing.T) {
	t.Parallel()

	r, err := NewRedactor(WithEnvSecrets([]string{"secret_value_123"}))
	if err != nil {
		t.Fatal(err)
	}

	in := map[string]any{
		"note": "using secret_value_123",
		"nested": map[string]any{
			"dsn": "postgresql://admin:pass123@host:5432/db",
		},
		"items": []any{"AKIAIOSFODNN7EXAMPLE", 42},
	}

	out := r.RedactMap(in)
	if out["note"] != "using [REDACTED:ENV_SECRET]" {
		t.Errorf("unexpected redacted note: %v", out["note"])
	}
	nested := out["nested"].(map[string]any)
	if nested["dsn"] != "postgresql://[REDACTED:DSN_CREDENTIALS]@host:5432/db" {
		t.Errorf("unexpected redacted dsn: %v", nested["dsn"])
	}
	items := out["items"].([]any)
	if items[0] != "[REDACTED:AWS_KEY]" || items[1] != 42 {
		t.Errorf("unexpected redacted items: %v", items)
	}

	disabled, err := NewRedactor(WithEnabled(false))
	if err != nil {
		t.Fatal(err)
	}
	if got := disabled.RedactString("AKIAIOSFODNN7EXAMPLE"); got != "AKIAIOSFODNN7EXAMPLE" {
		t.Errorf("disabled redactor modified string: %q", got)
	}
}
