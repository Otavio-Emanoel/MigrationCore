const crypto = require("crypto");
const express = require("express");
const { Pool } = require("pg");
const { SQSClient, SendMessageCommand } = require("@aws-sdk/client-sqs");
const { S3Client, PutObjectCommand } = require("@aws-sdk/client-s3");
const {
  DynamoDBClient,
  PutItemCommand,
} = require("@aws-sdk/client-dynamodb");

const PORT = Number(process.env.PORT || 8080);
const DATABASE_URL =
  process.env.DATABASE_URL ||
  "postgres://orders_user:orders_test_password@localhost:5432/orders_db?sslmode=disable";
const AWS_ENDPOINT = process.env.AWS_ENDPOINT_URL || "http://localhost:4566";
const AWS_REGION = process.env.AWS_REGION || "us-east-1";

const pool = new Pool({ connectionString: DATABASE_URL });

const awsBaseConfig = {
  region: AWS_REGION,
  endpoint: AWS_ENDPOINT,
  credentials: {
    accessKeyId: process.env.AWS_ACCESS_KEY_ID || "test",
    secretAccessKey: process.env.AWS_SECRET_ACCESS_KEY || "test",
  },
};

const sqs = new SQSClient(awsBaseConfig);
const s3 = new S3Client({ ...awsBaseConfig, forcePathStyle: true });
const ddb = new DynamoDBClient(awsBaseConfig);

function round2(n) {
  return Math.round((n + Number.EPSILON) * 100) / 100;
}

const app = express();
app.use(express.json());

app.get("/healthz", async (_req, res) => {
  try {
    await pool.query("SELECT 1");
    res.status(200).json({ status: "ok", service: "orders-legacy" });
  } catch (err) {
    res.status(503).json({ status: "unhealthy", error: err.message });
  }
});

app.post("/v1/orders", async (req, res) => {
  res.setHeader("X-Order-Version", "1");
  const { customer_id, currency, items } = req.body || {};

  if (
    typeof customer_id !== "string" ||
    customer_id.trim() === "" ||
    !Array.isArray(items) ||
    items.length === 0
  ) {
    return res.status(422).json({
      error: "invalid_order",
      message: "customer_id and at least one item are required",
    });
  }

  let subtotal = 0;
  for (const item of items) {
    if (
      !item ||
      typeof item.qty !== "number" ||
      item.qty <= 0 ||
      typeof item.unit_price !== "number" ||
      item.unit_price < 0
    ) {
      return res.status(422).json({
        error: "invalid_order_item",
        message: "each item must have positive qty and non-negative unit_price",
      });
    }
    subtotal += item.qty * item.unit_price;
  }

  subtotal = round2(subtotal);
  const taxAmount = round2(subtotal * 0.1);
  const totalAmount = round2(subtotal + taxAmount);
  const orderCurrency =
    typeof currency === "string" && currency.trim() !== ""
      ? currency.trim()
      : "BRL";
  const status = "CONFIRMED";
  const orderId = crypto.randomUUID();
  const createdAt = new Date().toISOString();

  try {
    await pool.query(
      `INSERT INTO orders (id, customer_id, status, currency, subtotal, tax_amount, total_amount, created_at)
       VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
      [
        orderId,
        customer_id,
        status,
        orderCurrency,
        subtotal,
        taxAmount,
        totalAmount,
        createdAt,
      ],
    );

    if (process.env.SQS_ORDERS_QUEUE_URL) {
      await sqs.send(
        new SendMessageCommand({
          QueueUrl: process.env.SQS_ORDERS_QUEUE_URL,
          MessageBody: JSON.stringify({
            order_id: orderId,
            customer_id,
            status,
            total_amount: totalAmount,
          }),
          MessageAttributes: {
            event_type: {
              DataType: "String",
              StringValue: "OrderCreated",
            },
          },
        }),
      );
    }

    if (process.env.S3_INVOICES_BUCKET) {
      const receipt = JSON.stringify({
        customer_id,
        currency: orderCurrency,
        status,
        subtotal,
        tax_amount: taxAmount,
        total_amount: totalAmount,
      });
      await s3.send(
        new PutObjectCommand({
          Bucket: process.env.S3_INVOICES_BUCKET,
          Key: `invoices/${customer_id}-${orderCurrency}.json`,
          Body: receipt,
          ContentType: "application/json",
        }),
      );
    }

    if (process.env.DYNAMODB_AUDIT_TABLE) {
      await ddb.send(
        new PutItemCommand({
          TableName: process.env.DYNAMODB_AUDIT_TABLE,
          Item: {
            order_id: { S: orderId },
            customer_id: { S: customer_id },
            event_type: { S: "ORDER_CREATED" },
            status: { S: status },
            total_amount: { N: String(totalAmount) },
            created_at: { S: createdAt },
          },
        }),
      );
    }

    return res.status(201).json({
      order_id: orderId,
      customer_id,
      status,
      currency: orderCurrency,
      subtotal,
      tax_amount: taxAmount,
      total_amount: totalAmount,
      created_at: createdAt,
    });
  } catch (err) {
    console.error("legacy create order failed:", err);
    return res.status(500).json({ error: "internal_error" });
  }
});

app.get("/v1/orders/:id", async (req, res) => {
  res.setHeader("X-Order-Version", "1");
  try {
    const result = await pool.query(
      `SELECT id, customer_id, status, currency, subtotal, tax_amount, total_amount, created_at
       FROM orders
       WHERE id = $1`,
      [req.params.id],
    );
    if (result.rows.length === 0) {
      return res.status(404).json({
        error: "not_found",
        message: "order not found",
      });
    }
    const row = result.rows[0];
    return res.status(200).json({
      order_id: row.id,
      customer_id: row.customer_id,
      status: row.status,
      currency: row.currency,
      subtotal: Number(row.subtotal),
      tax_amount: Number(row.tax_amount),
      total_amount: Number(row.total_amount),
      created_at: new Date(row.created_at).toISOString(),
    });
  } catch (err) {
    console.error("legacy get order failed:", err);
    return res.status(500).json({ error: "internal_error" });
  }
});

app.listen(PORT, "0.0.0.0", () => {
  console.log(`orders-legacy listening on 0.0.0.0:${PORT}`);
});
