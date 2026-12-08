package orders

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Config holds database and LocalStack AWS endpoints for the orders target service.
type Config struct {
	SQSQueueURL        string
	SQSDLQURL          string
	S3InvoicesBucket   string
	DynamoDBAuditTable string
}

// CreateOrderRequest represents the incoming JSON payload for POST /v1/orders.
type CreateOrderRequest struct {
	CustomerID string      `json:"customer_id"`
	Currency   string      `json:"currency"`
	Items      []OrderItem `json:"items"`
}

// OrderItem describes one purchased line item.
type OrderItem struct {
	SKU       string  `json:"sku"`
	Qty       int     `json:"qty"`
	UnitPrice float64 `json:"unit_price"`
}

// OrderResponse mirrors the JSON payload returned by GET/POST order endpoints.
type OrderResponse struct {
	OrderID     string  `json:"order_id"`
	CustomerID  string  `json:"customer_id"`
	Status      string  `json:"status"`
	Currency    string  `json:"currency"`
	Subtotal    float64 `json:"subtotal"`
	TaxAmount   float64 `json:"tax_amount"`
	TotalAmount float64 `json:"total_amount"`
	CreatedAt   string  `json:"created_at"`
}

type invoiceReceipt struct {
	CustomerID  string  `json:"customer_id"`
	Currency    string  `json:"currency"`
	Status      string  `json:"status"`
	Subtotal    float64 `json:"subtotal"`
	TaxAmount   float64 `json:"tax_amount"`
	TotalAmount float64 `json:"total_amount"`
}

type auditRecord struct {
	OrderID     string  `dynamodbav:"order_id"`
	CustomerID  string  `dynamodbav:"customer_id"`
	EventType   string  `dynamodbav:"event_type"`
	Status      string  `dynamodbav:"status"`
	TotalAmount float64 `dynamodbav:"total_amount"`
	CreatedAt   string  `dynamodbav:"created_at"`
}

// Handler serves HTTP endpoints for orders-target.
type Handler struct {
	pool *pgxpool.Pool
	sqs  *sqs.Client
	s3   *s3.Client
	ddb  *dynamodb.Client
	cfg  Config
}

// NewHandler constructs a Handler and registers routes on a ServeMux.
func NewHandler(pool *pgxpool.Pool, sqsCli *sqs.Client, s3Cli *s3.Client, ddbCli *dynamodb.Client, cfg Config) *Handler {
	return &Handler{
		pool: pool,
		sqs:  sqsCli,
		s3:   s3Cli,
		ddb:  ddbCli,
		cfg:  cfg,
	}
}

// Routes returns the configured HTTP handler.
func (h *Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.handleHealth)
	mux.HandleFunc("POST /v1/orders", h.handleCreateOrder)
	mux.HandleFunc("GET /v1/orders/{id}", h.handleGetOrder)
	return mux
}

func (h *Handler) handleHealth(w http.ResponseWriter, r *http.Request) {
	if h.pool != nil {
		if err := h.pool.Ping(r.Context()); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status": "unhealthy",
				"error":  err.Error(),
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"service": "orders-target",
	})
}

func (h *Handler) handleCreateOrder(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Order-Version", "1")

	var req CreateOrderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error":   "invalid_json",
			"message": "malformed JSON request body",
		})
		return
	}

	if strings.TrimSpace(req.CustomerID) == "" || len(req.Items) == 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error":   "invalid_order",
			"message": "customer_id and at least one item are required",
		})
		return
	}

	var subtotal float64
	for _, it := range req.Items {
		if it.Qty <= 0 || it.UnitPrice < 0 {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
				"error":   "invalid_order_item",
				"message": "each item must have positive qty and non-negative unit_price",
			})
			return
		}
		subtotal += float64(it.Qty) * it.UnitPrice
	}
	subtotal = round2(subtotal)

	currency := strings.TrimSpace(req.Currency)
	if currency == "" {
		currency = "BRL"
	}

	// Intentional migration divergence 1 (Tax calculation omitted in target).
	taxAmount := 0.0
	totalAmount := round2(subtotal + taxAmount)

	// Intentional migration divergence 2 (Persists "PENDING" instead of "CONFIRMED").
	status := "PENDING"

	orderID := uuid.NewString()
	createdAt := time.Now().UTC().Format(time.RFC3339Nano)

	if err := h.persistOrderAndEffects(r.Context(), req.CustomerID, orderID, status, currency, subtotal, taxAmount, totalAmount, createdAt); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	resp := OrderResponse{
		OrderID:     orderID,
		CustomerID:  req.CustomerID,
		Status:      status,
		Currency:    currency,
		Subtotal:    subtotal,
		TaxAmount:   taxAmount,
		TotalAmount: totalAmount,
		CreatedAt:   createdAt,
	}

	// Intentional migration divergence 3 (Returns 200 OK instead of 201 Created).
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) persistOrderAndEffects(
	ctx context.Context,
	customerID, orderID, status, currency string,
	subtotal, taxAmount, totalAmount float64,
	createdAt string,
) error {
	if h.pool != nil {
		if _, err := h.pool.Exec(ctx, `
			INSERT INTO orders (id, customer_id, status, currency, subtotal, tax_amount, total_amount, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			orderID, customerID, status, currency, subtotal, taxAmount, totalAmount, createdAt,
		); err != nil {
			return err
		}
	}

	// Intentional migration divergence 4 (Publishes to DLQ instead of primary orders queue).
	targetQueueURL := h.cfg.SQSDLQURL
	if h.sqs != nil && targetQueueURL != "" {
		msgBytes, _ := json.Marshal(map[string]any{
			"order_id":     orderID,
			"customer_id":  customerID,
			"status":       status,
			"total_amount": totalAmount,
		})
		if _, err := h.sqs.SendMessage(ctx, &sqs.SendMessageInput{
			QueueUrl:    aws.String(targetQueueURL),
			MessageBody: aws.String(string(msgBytes)),
			MessageAttributes: map[string]sqstypes.MessageAttributeValue{
				"event_type": {
					DataType:    aws.String("String"),
					StringValue: aws.String("OrderCreated"),
				},
			},
		}); err != nil {
			return err
		}
	}

	if h.s3 != nil && h.cfg.S3InvoicesBucket != "" {
		receiptBytes, err := json.Marshal(invoiceReceipt{
			CustomerID:  customerID,
			Currency:    currency,
			Status:      status,
			Subtotal:    subtotal,
			TaxAmount:   taxAmount,
			TotalAmount: totalAmount,
		})
		if err != nil {
			return err
		}
		if _, err := h.s3.PutObject(ctx, &s3.PutObjectInput{
			Bucket:      aws.String(h.cfg.S3InvoicesBucket),
			Key:         aws.String("invoices/" + customerID + "-" + currency + ".json"),
			Body:        bytes.NewReader(receiptBytes),
			ContentType: aws.String("application/json"),
		}); err != nil {
			return err
		}
	}

	if h.ddb != nil && h.cfg.DynamoDBAuditTable != "" {
		avMap, err := attributevalue.MarshalMap(auditRecord{
			OrderID:     orderID,
			CustomerID:  customerID,
			EventType:   "ORDER_CREATED",
			Status:      status,
			TotalAmount: totalAmount,
			CreatedAt:   createdAt,
		})
		if err != nil {
			return err
		}
		if _, err := h.ddb.PutItem(ctx, &dynamodb.PutItemInput{
			TableName: aws.String(h.cfg.DynamoDBAuditTable),
			Item:      avMap,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) handleGetOrder(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Order-Version", "1")
	id := r.PathValue("id")
	if h.pool == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error":   "not_found",
			"message": "order not found",
		})
		return
	}

	var resp OrderResponse
	var created time.Time
	err := h.pool.QueryRow(r.Context(), `
		SELECT id, customer_id, status, currency, subtotal, tax_amount, total_amount, created_at
		FROM orders
		WHERE id = $1`, id,
	).Scan(
		&resp.OrderID,
		&resp.CustomerID,
		&resp.Status,
		&resp.Currency,
		&resp.Subtotal,
		&resp.TaxAmount,
		&resp.TotalAmount,
		&created,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{
				"error":   "not_found",
				"message": "order not found",
			})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	resp.CreatedAt = created.UTC().Format(time.RFC3339Nano)
	writeJSON(w, http.StatusOK, resp)
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
