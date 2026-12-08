INSERT INTO orders (id, customer_id, status, currency, subtotal, tax_amount, total_amount, created_at)
VALUES ('ord-seed-001', 'cust-seed-01', 'CONFIRMED', 'BRL', 100.0, 10.0, 110.0, '2026-12-07T00:00:00Z')
ON CONFLICT (id) DO NOTHING;
