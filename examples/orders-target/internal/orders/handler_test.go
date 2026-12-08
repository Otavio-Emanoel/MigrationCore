package orders

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreateOrderRejectsInvalidPayload(t *testing.T) {
	h := NewHandler(nil, nil, nil, nil, Config{})
	mux := h.Routes()

	req := httptest.NewRequest(http.MethodPost, "/v1/orders", strings.NewReader(`{"customer_id":"cust-1","items":[]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for empty items, got %d", rec.Code)
	}
}

func TestRound2(t *testing.T) {
	if got := round2(10.005); got != 10.01 {
		t.Fatalf("round2(10.005) = %v, want 10.01", got)
	}
}
