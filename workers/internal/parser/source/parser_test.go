package source

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestParseJavaSpringBootFixture(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..", "..", "..", "testdata", "orders-legacy")
	res, err := ParseRepo(repoRoot, "java", []string{"src/main/java/**"}, nil)
	if err != nil {
		t.Fatalf("ParseRepo java failed: %v", err)
	}
	if len(res.HTTPRoutes) != 2 {
		t.Fatalf("got %d routes; want 2 (%+v)", len(res.HTTPRoutes), res.HTTPRoutes)
	}
	if res.HTTPRoutes[0].Method != "POST" || res.HTTPRoutes[0].Path != "/v1/orders" || res.HTTPRoutes[0].SourceOrigin != "treesitter" {
		t.Errorf("unexpected POST route: %+v", res.HTTPRoutes[0])
	}
	if res.HTTPRoutes[0].RequestSchema == nil {
		t.Error("expected DTO request schema inferred for CreateOrderRequest")
	}
	if res.HTTPRoutes[1].Method != "GET" || res.HTTPRoutes[1].Path != "/v1/orders/{id}" {
		t.Errorf("unexpected GET route: %+v", res.HTTPRoutes[1])
	}
	for _, wantEnv := range []string{"ORDER_STORAGE_DIR", "SPRING_DATASOURCE_URL"} {
		if !slices.Contains(res.EnvVars, wantEnv) {
			t.Errorf("missing env var %q in %v", wantEnv, res.EnvVars)
		}
	}
}

func TestParseGoChiFixture(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..", "..", "..", "testdata", "orders-target")
	res, err := ParseRepo(repoRoot, "go", []string{"internal/**"}, nil)
	if err != nil {
		t.Fatalf("ParseRepo go failed: %v", err)
	}
	if len(res.HTTPRoutes) != 2 {
		t.Fatalf("got %d routes; want 2 (%+v)", len(res.HTTPRoutes), res.HTTPRoutes)
	}
	if res.HTTPRoutes[0].Method != "POST" || res.HTTPRoutes[0].Path != "/v1/orders" {
		t.Errorf("unexpected POST route: %+v", res.HTTPRoutes[0])
	}
	if res.HTTPRoutes[0].RequestSchema == nil {
		t.Error("expected CreateOrderInput schema inferred for Go POST handler")
	}
	if res.HTTPRoutes[1].Method != "GET" || res.HTTPRoutes[1].Path != "/v1/orders/{id}" {
		t.Errorf("unexpected GET route: %+v", res.HTTPRoutes[1])
	}
	if !slices.Contains(res.EnvVars, "DATABASE_URL") || !slices.Contains(res.EnvVars, "SQS_ORDERS_QUEUE_URL") {
		t.Errorf("missing expected Go env vars in %v", res.EnvVars)
	}
}

func TestParseTypeScriptAndPHPFixtures(t *testing.T) {
	t.Parallel()

	multiRoot := filepath.Join("..", "..", "..", "testdata", "multi-lang")

	tsRes, err := ParseRepo(multiRoot, "typescript", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tsRes.HTTPRoutes) != 2 || tsRes.HTTPRoutes[1].Path != "/v1/orders/{id}" {
		t.Errorf("unexpected TypeScript routes: %+v", tsRes.HTTPRoutes)
	}
	if !slices.Contains(tsRes.EnvVars, "SQS_ORDERS_QUEUE_URL") {
		t.Errorf("expected SQS_ORDERS_QUEUE_URL in TS envs: %v", tsRes.EnvVars)
	}

	phpRes, err := ParseRepo(multiRoot, "php", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(phpRes.HTTPRoutes) != 2 || phpRes.HTTPRoutes[1].Path != "/v1/orders/{id}" {
		t.Errorf("unexpected PHP routes: %+v", phpRes.HTTPRoutes)
	}
	if !slices.Contains(phpRes.EnvVars, "DATABASE_URL") {
		t.Errorf("expected DATABASE_URL in PHP envs: %v", phpRes.EnvVars)
	}
}
