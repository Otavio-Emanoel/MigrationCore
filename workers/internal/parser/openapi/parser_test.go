package openapi

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestParseOrdersLegacyOpenAPI(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..", "..", "..", "testdata", "orders-legacy")
	routes, err := ParseFile(repoRoot, "openapi.yaml")
	if err != nil {
		t.Fatalf("ParseFile failed: %v", err)
	}
	if len(routes) != 2 {
		t.Fatalf("got %d routes; want 2 (%+v)", len(routes), routes)
	}

	postRoute := routes[0]
	if postRoute.Method != "POST" || postRoute.Path != "/v1/orders" || postRoute.SourceOrigin != "openapi" {
		t.Errorf("unexpected POST route: %+v", postRoute)
	}
	if !slices.Equal(postRoute.ResponseStatuses, []int{201, 422}) {
		t.Errorf("unexpected response statuses: %v", postRoute.ResponseStatuses)
	}
	props, ok := postRoute.RequestSchema["properties"].(map[string]any)
	if !ok || props["customer_id"] == nil || props["items"] == nil {
		t.Errorf("expected resolved CreateOrderRequest properties, got %+v", postRoute.RequestSchema)
	}

	getRoute := routes[1]
	if getRoute.Method != "GET" || getRoute.Path != "/v1/orders/{id}" {
		t.Errorf("unexpected GET route: %+v", getRoute)
	}
}

func TestParseBytesHandlesRecursiveRefWithoutInfiniteLoop(t *testing.T) {
	t.Parallel()

	spec := []byte(`
openapi: "3.0.0"
paths:
  /nodes:
    post:
      requestBody:
        content:
          application/json:
            schema:
              $ref: "#/components/schemas/Node"
      responses:
        "200":
          description: ok
components:
  schemas:
    Node:
      type: object
      properties:
        name:
          type: string
        next:
          $ref: "#/components/schemas/Node"
`)

	routes, err := ParseBytes(spec)
	if err != nil {
		t.Fatalf("ParseBytes failed: %v", err)
	}
	if len(routes) != 1 || routes[0].RequestSchema == nil {
		t.Fatalf("unexpected routes: %+v", routes)
	}
}
