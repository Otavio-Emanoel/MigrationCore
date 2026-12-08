package ipc

import (
	"bytes"
	"strings"
	"testing"
)

func TestEmitterAndDecodeLine(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	em := NewEmitter(&buf, "worker", "0194f1a2-7c3d-7e8f-9a0b-1c2d3e4f5a6b", 0)

	if err := em.EmitProgress("ast_scan", "Scanning repositories", 25); err != nil {
		t.Fatalf("EmitProgress failed: %v", err)
	}
	if err := em.EmitArtifactWritten("/tmp/test-plan.json", "sha256:deadbeef"); err != nil {
		t.Fatalf("EmitArtifactWritten failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines; want 2", len(lines))
	}

	ev1, err := DecodeLine([]byte(lines[0]))
	if err != nil {
		t.Fatalf("DecodeLine[0] failed: %v", err)
	}
	if ev1.Component != "worker" || ev1.Event != "stage.progress" || ev1.Data["stage"] != "ast_scan" {
		t.Errorf("unexpected decoded event 1: %+v", ev1)
	}

	ev2, err := DecodeLine([]byte(lines[1]))
	if err != nil {
		t.Fatalf("DecodeLine[1] failed: %v", err)
	}
	if ev2.Event != "artifact.written" || ev2.Data["sha256"] != "sha256:deadbeef" {
		t.Errorf("unexpected decoded event 2: %+v", ev2)
	}
}
