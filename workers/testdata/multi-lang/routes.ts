import express from 'express';

const router = express.Router();
const queueUrl = process.env.SQS_ORDERS_QUEUE_URL;

router.post('/v1/orders', (req, res) => res.status(201).json({}));
router.get('/v1/orders/:id', (req, res) => res.status(200).json({}));
