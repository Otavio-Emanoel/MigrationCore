package orders

import (
	"net/http"
	"os"
)

type OrderItemInput struct {
	SKU       string  `json:"sku"`
	Quantity  int     `json:"quantity"`
	UnitPrice float64 `json:"unit_price"`
}

type CreateOrderInput struct {
	CustomerID string           `json:"customer_id"`
	Currency   string           `json:"currency"`
	Items      []OrderItemInput `json:"items"`
}

type Router interface {
	Route(pattern string, fn func(r Router))
	Post(pattern string, h http.HandlerFunc)
	Get(pattern string, h http.HandlerFunc)
}

func RegisterRoutes(r Router) {
	_ = os.Getenv("DATABASE_URL")
	_ = os.Getenv("SQS_ORDERS_QUEUE_URL")
	_ = os.Getenv("S3_INVOICES_BUCKET")
	_ = os.Getenv("DYNAMODB_AUDIT_TABLE")

	r.Route("/v1/orders", func(r Router) {
		r.Post("/", handleCreateOrder(CreateOrderInput{}))
		r.Get("/{id}", handleGetOrder)
	})
}

func handleCreateOrder(_ CreateOrderInput) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {}
}

func handleGetOrder(w http.ResponseWriter, r *http.Request) {}
