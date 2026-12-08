package replayer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/contracts"
)

func intPtr(v int) *int    { return &v }
func boolPtr(v bool) *bool { return &v }

func TestExecuteCaseSynchronizedTwinDiffAndQueryForwarding(t *testing.T) {
	t.Parallel()

	legacySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/orders":
			if r.Header.Get("X-Idempotency-Key") != "idem-001" || r.URL.Query().Get("dry") != "false" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "CONFIRMED", "total": 109.8})
		case "/redirect":
			w.Header().Set("Location", "/v1/orders/1")
			w.WriteHeader(http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("plain-text-ok"))
		}
	}))
	defer legacySrv.Close()

	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/orders":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "PENDING", "total": 109.8})
		case "/redirect":
			w.Header().Set("Location", "/v1/orders/1")
			w.WriteHeader(http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("plain-text-ok"))
		}
	}))
	defer targetSrv.Close()

	rep := NewReplayer(config.ValidationConfig{
		RequestTimeoutMS:   2000,
		SideEffectSettleMS: intPtr(0),
	})

	ex, err := rep.ExecuteCase(context.Background(), legacySrv.URL, targetSrv.URL, contracts.TestCase{
		ID: "TC-001",
		Request: contracts.HTTPRequestSpec{
			Method:  "POST",
			Path:    "/v1/orders",
			Headers: map[string]string{"Content-Type": "application/json", "X-Idempotency-Key": "idem-001"},
			Query:   map[string]string{"dry": "false"},
			Body:    map[string]any{"customer_id": "cust-1"},
		},
	})
	if err != nil {
		t.Fatalf("ExecuteCase TC-001 failed: %v", err)
	}
	if ex.Legacy.StatusCode != 201 || ex.Target.StatusCode != 201 {
		t.Fatalf("unexpected statuses: legacy=%d target=%d", ex.Legacy.StatusCode, ex.Target.StatusCode)
	}
	legBody := ex.Legacy.Body.(map[string]any)
	tgtBody := ex.Target.Body.(map[string]any)
	if legBody["status"] != "CONFIRMED" || tgtBody["status"] != "PENDING" {
		t.Fatalf("unexpected bodies: leg=%v tgt=%v", legBody, tgtBody)
	}

	// Verify 302 is NOT followed automatically.
	redirEx, err := rep.ExecuteCase(context.Background(), legacySrv.URL, targetSrv.URL, contracts.TestCase{
		ID: "TC-REDIR",
		Request: contracts.HTTPRequestSpec{
			Method:  "GET",
			Path:    "/redirect",
			Headers: map[string]string{},
			Query:   map[string]string{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if redirEx.Legacy.StatusCode != http.StatusFound || redirEx.Target.StatusCode != http.StatusFound {
		t.Errorf("expected 302 preserved without redirect follow, got %d / %d", redirEx.Legacy.StatusCode, redirEx.Target.StatusCode)
	}

	// Verify plain-text non-JSON response handling.
	plainEx, err := rep.ExecuteCase(context.Background(), legacySrv.URL, targetSrv.URL, contracts.TestCase{
		ID: "TC-PLAIN",
		Request: contracts.HTTPRequestSpec{
			Method:  "GET",
			Path:    "/plain",
			Headers: map[string]string{},
			Query:   map[string]string{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if plainEx.Legacy.Body != "plain-text-ok" || plainEx.Target.Body != "plain-text-ok" {
		t.Errorf("unexpected plain text bodies: %v / %v", plainEx.Legacy.Body, plainEx.Target.Body)
	}
}

func TestRunLoadScenariosComputesPercentilesAndErrorRate(t *testing.T) {
	t.Parallel()

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer okSrv.Close()

	failingTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failingTarget.Close()

	rep := NewReplayer(config.ValidationConfig{RequestTimeoutMS: 2000})
	scenarios := []contracts.LoadScenario{
		{
			ID:              "LOAD-001",
			Method:          "GET",
			Path:            "/v1/orders/ord-seed-001",
			Headers:         map[string]string{"Accept": "application/json"},
			DurationSeconds: 1,
			Concurrency:     2,
		},
	}

	// Healthy twins -> Passed: true
	metricsOK, err := rep.RunLoadScenarios(context.Background(), okSrv.URL, okSrv.URL, scenarios, config.LoadProfileConfig{
		Enabled:             boolPtr(true),
		DurationSeconds:     1,
		Concurrency:         2,
		MaxP95RegressionPct: 500.0,
		MaxErrorRatePct:     1.0,
	})
	if err != nil {
		t.Fatalf("RunLoadScenarios healthy failed: %v", err)
	}
	if !metricsOK.Enabled || !metricsOK.Passed || metricsOK.TargetErrorRatePct != 0 {
		t.Errorf("expected passing load metrics, got %+v", metricsOK)
	}

	// Failing target (500s) -> Passed: false
	metricsFail, err := rep.RunLoadScenarios(context.Background(), okSrv.URL, failingTarget.URL, scenarios, config.LoadProfileConfig{
		Enabled:             boolPtr(true),
		DurationSeconds:     1,
		Concurrency:         2,
		MaxP95RegressionPct: 25.0,
		MaxErrorRatePct:     0.5,
	})
	if err != nil {
		t.Fatalf("RunLoadScenarios failing failed: %v", err)
	}
	if metricsFail.Passed || metricsFail.TargetErrorRatePct < 50.0 {
		t.Errorf("expected failing load metrics due to 500 error rate, got %+v", metricsFail)
	}
}
