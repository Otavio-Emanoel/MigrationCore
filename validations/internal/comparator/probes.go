package comparator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/jackc/pgx/v5"

	"github.com/migrationcore/migrationcore/shared/contracts"
)

var safeSQLIdentRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// SQSQueueSnapshot records the observable state of one SQS queue and its companion DLQ.
type SQSQueueSnapshot struct {
	QueueName     string   `json:"queue_name"`
	MessagesCount int      `json:"messages_count"`
	DLQName       string   `json:"dlq_name,omitempty"`
	DLQCount      int      `json:"dlq_count"`
	Messages      []string `json:"messages"`
}

// S3ObjectSnapshot captures metadata and content SHA-256 for one S3 object.
type S3ObjectSnapshot struct {
	Key         string `json:"key"`
	SizeBytes   int64  `json:"size_bytes"`
	ContentType string `json:"content_type"`
	SHA256      string `json:"sha256"`
}

// SideEffectSnapshot captures PostgreSQL and LocalStack AWS state at a point in time.
type SideEffectSnapshot struct {
	PostgresRows   map[string][]map[string]any   `json:"postgres_rows"`
	SQSQueues      map[string]SQSQueueSnapshot   `json:"sqs_queues"`
	S3Buckets      map[string][]S3ObjectSnapshot `json:"s3_buckets"`
	DynamoDBTables map[string][]map[string]any   `json:"dynamodb_tables"`
}

// NewEmptySnapshot initializes all maps in SideEffectSnapshot.
func NewEmptySnapshot() SideEffectSnapshot {
	return SideEffectSnapshot{
		PostgresRows:   make(map[string][]map[string]any),
		SQSQueues:      make(map[string]SQSQueueSnapshot),
		S3Buckets:      make(map[string][]S3ObjectSnapshot),
		DynamoDBTables: make(map[string][]map[string]any),
	}
}

// ProbeCollector captures side-effect snapshots for a running twin environment.
type ProbeCollector interface {
	Capture(ctx context.Context, probes contracts.SideEffectProbes) (SideEffectSnapshot, error)
}

// TwinCollector reads PostgreSQL tables and LocalStack AWS services via dynamic loopback URLs.
type TwinCollector struct {
	postgresDSN      string
	localstackURL    string
	localstackRegion string
	sqsClient        *sqs.Client
	s3Client         *s3.Client
	dynamoClient     *dynamodb.Client
}

// NewTwinCollector constructs a collector pointing at dynamic host ports using dummy LocalStack credentials.
func NewTwinCollector(ctx context.Context, postgresDSN, localstackEndpoint, region string) (*TwinCollector, error) {
	tc := &TwinCollector{
		postgresDSN:      postgresDSN,
		localstackURL:    localstackEndpoint,
		localstackRegion: region,
	}

	if localstackEndpoint != "" {
		if region == "" {
			region = "us-east-1"
		}
		awsCfg, err := awsconfig.LoadDefaultConfig(ctx,
			awsconfig.WithRegion(region),
			awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "test")),
		)
		if err != nil {
			return nil, fmt.Errorf("init localstack aws config: %w", err)
		}
		tc.sqsClient = sqs.NewFromConfig(awsCfg, func(o *sqs.Options) {
			o.BaseEndpoint = aws.String(localstackEndpoint)
		})
		tc.s3Client = s3.NewFromConfig(awsCfg, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(localstackEndpoint)
			o.UsePathStyle = true
		})
		tc.dynamoClient = dynamodb.NewFromConfig(awsCfg, func(o *dynamodb.Options) {
			o.BaseEndpoint = aws.String(localstackEndpoint)
		})
	}

	return tc, nil
}

// Capture inspects PostgreSQL, SQS, S3, and DynamoDB resources requested by probes.
func (c *TwinCollector) Capture(ctx context.Context, probes contracts.SideEffectProbes) (SideEffectSnapshot, error) {
	snap := NewEmptySnapshot()

	if c.postgresDSN != "" && len(probes.PostgresTables) > 0 {
		pgRows, err := capturePostgresTables(ctx, c.postgresDSN, probes.PostgresTables)
		if err != nil {
			return snap, err
		}
		snap.PostgresRows = pgRows
	}

	if c.sqsClient != nil && len(probes.SQSQueues) > 0 {
		sqsSnaps, err := c.captureSQSQueues(ctx, probes.SQSQueues)
		if err != nil {
			return snap, err
		}
		snap.SQSQueues = sqsSnaps
	}

	if c.s3Client != nil && len(probes.S3Buckets) > 0 {
		s3Snaps, err := c.captureS3Buckets(ctx, probes.S3Buckets)
		if err != nil {
			return snap, err
		}
		snap.S3Buckets = s3Snaps
	}

	if c.dynamoClient != nil && len(probes.DynamoDBTables) > 0 {
		ddbSnaps, err := c.captureDynamoTables(ctx, probes.DynamoDBTables)
		if err != nil {
			return snap, err
		}
		snap.DynamoDBTables = ddbSnaps
	}

	return snap, nil
}

func capturePostgresTables(ctx context.Context, dsn string, tables []string) (map[string][]map[string]any, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect postgres probe: %w", err)
	}
	defer conn.Close(ctx)

	out := make(map[string][]map[string]any, len(tables))
	for _, tbl := range tables {
		if !safeSQLIdentRe.MatchString(tbl) {
			return nil, fmt.Errorf("unsafe SQL table identifier %q", tbl)
		}
		rows, err := conn.Query(ctx, "SELECT * FROM "+tbl)
		if err != nil {
			return nil, fmt.Errorf("query table %q: %w", tbl, err)
		}
		fields := rows.FieldDescriptions()
		var tableRows []map[string]any
		for rows.Next() {
			vals, err := rows.Values()
			if err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan row from %q: %w", tbl, err)
			}
			rowMap := make(map[string]any, len(fields))
			for i, fd := range fields {
				rowMap[string(fd.Name)] = normalizeDBValue(vals[i])
			}
			tableRows = append(tableRows, rowMap)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("iterate table %q: %w", tbl, err)
		}
		rows.Close()
		out[tbl] = tableRows
	}
	return out, nil
}

func (c *TwinCollector) captureSQSQueues(ctx context.Context, queues []string) (map[string]SQSQueueSnapshot, error) {
	out := make(map[string]SQSQueueSnapshot, len(queues))
	for _, q := range queues {
		if strings.HasSuffix(q, "-dlq") {
			continue
		}
		count, msgs, err := c.readQueueSnapshot(ctx, q)
		if err != nil {
			return nil, err
		}
		dlqName := q + "-dlq"
		dlqCount, _, dlqErr := c.readQueueSnapshot(ctx, dlqName)
		if dlqErr != nil {
			dlqName = ""
			dlqCount = 0
		}
		out[q] = SQSQueueSnapshot{
			QueueName:     q,
			MessagesCount: count,
			DLQName:       dlqName,
			DLQCount:      dlqCount,
			Messages:      msgs,
		}
	}
	return out, nil
}

func (c *TwinCollector) readQueueSnapshot(ctx context.Context, queueName string) (int, []string, error) {
	urlOut, err := c.sqsClient.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: aws.String(queueName)})
	if err != nil {
		return 0, nil, fmt.Errorf("get sqs queue url %q: %w", queueName, err)
	}
	attrOut, err := c.sqsClient.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
		QueueUrl: urlOut.QueueUrl,
		AttributeNames: []sqstypes.QueueAttributeName{
			sqstypes.QueueAttributeNameApproximateNumberOfMessages,
		},
	})
	if err != nil {
		return 0, nil, fmt.Errorf("get sqs attributes %q: %w", queueName, err)
	}
	count, _ := strconv.Atoi(attrOut.Attributes[string(sqstypes.QueueAttributeNameApproximateNumberOfMessages)])

	recvOut, err := c.sqsClient.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
		QueueUrl:            urlOut.QueueUrl,
		MaxNumberOfMessages: 10,
		VisibilityTimeout:   0,
		WaitTimeSeconds:     0,
	})
	if err != nil {
		return count, nil, nil
	}
	msgs := make([]string, 0, len(recvOut.Messages))
	for _, m := range recvOut.Messages {
		if m.Body != nil {
			msgs = append(msgs, *m.Body)
		}
	}
	sort.Strings(msgs)
	return max(count, len(msgs)), msgs, nil
}

func (c *TwinCollector) captureS3Buckets(ctx context.Context, buckets []string) (map[string][]S3ObjectSnapshot, error) {
	out := make(map[string][]S3ObjectSnapshot, len(buckets))
	for _, bucket := range buckets {
		listOut, err := c.s3Client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket)})
		if err != nil {
			return nil, fmt.Errorf("list s3 bucket %q: %w", bucket, err)
		}
		objs := make([]S3ObjectSnapshot, 0, len(listOut.Contents))
		for _, item := range listOut.Contents {
			if item.Key == nil {
				continue
			}
			getOut, err := c.s3Client.GetObject(ctx, &s3.GetObjectInput{
				Bucket: aws.String(bucket),
				Key:    item.Key,
			})
			if err != nil {
				return nil, fmt.Errorf("get s3 object %s/%s: %w", bucket, *item.Key, err)
			}
			bodyBytes, readErr := io.ReadAll(io.LimitReader(getOut.Body, 10<<20))
			_ = getOut.Body.Close()
			if readErr != nil {
				return nil, fmt.Errorf("read s3 object %s/%s: %w", bucket, *item.Key, readErr)
			}
			sum := sha256.Sum256(bodyBytes)
			ct := ""
			if getOut.ContentType != nil {
				ct = *getOut.ContentType
			}
			objs = append(objs, S3ObjectSnapshot{
				Key:         *item.Key,
				SizeBytes:   int64(len(bodyBytes)),
				ContentType: ct,
				SHA256:      hex.EncodeToString(sum[:]),
			})
		}
		sort.Slice(objs, func(i, j int) bool { return objs[i].Key < objs[j].Key })
		out[bucket] = objs
	}
	return out, nil
}

func (c *TwinCollector) captureDynamoTables(ctx context.Context, tables []string) (map[string][]map[string]any, error) {
	out := make(map[string][]map[string]any, len(tables))
	for _, tbl := range tables {
		scanOut, err := c.dynamoClient.Scan(ctx, &dynamodb.ScanInput{TableName: aws.String(tbl)})
		if err != nil {
			return nil, fmt.Errorf("scan dynamodb table %q: %w", tbl, err)
		}
		var items []map[string]any
		if err := attributevalue.UnmarshalListOfMaps(scanOut.Items, &items); err != nil {
			return nil, fmt.Errorf("unmarshal dynamodb items %q: %w", tbl, err)
		}
		out[tbl] = items
	}
	return out, nil
}

func normalizeDBValue(v any) any {
	switch tv := v.(type) {
	case []byte:
		return string(tv)
	default:
		b, err := json.Marshal(tv)
		if err != nil {
			return fmt.Sprint(tv)
		}
		var out any
		if err := json.Unmarshal(b, &out); err != nil {
			return fmt.Sprint(tv)
		}
		return out
	}
}

// CompareSideEffects computes deterministic diffs across PostgreSQL, SQS/DLQ, S3, and DynamoDB.
func CompareSideEffects(
	probes contracts.SideEffectProbes,
	legacyBefore, legacyAfter SideEffectSnapshot,
	targetBefore, targetAfter SideEffectSnapshot,
	norm *Normalizer,
) contracts.SideEffectsResult {
	pg := diffPostgres(probes.PostgresTables, legacyBefore.PostgresRows, legacyAfter.PostgresRows, targetBefore.PostgresRows, targetAfter.PostgresRows, norm)
	sqsRes := diffSQS(probes.SQSQueues, legacyBefore.SQSQueues, legacyAfter.SQSQueues, targetBefore.SQSQueues, targetAfter.SQSQueues)
	s3Res := diffS3(probes.S3Buckets, legacyBefore.S3Buckets, legacyAfter.S3Buckets, targetBefore.S3Buckets, targetAfter.S3Buckets)
	ddbRes := diffDynamoDB(probes.DynamoDBTables, legacyBefore.DynamoDBTables, legacyAfter.DynamoDBTables, targetBefore.DynamoDBTables, targetAfter.DynamoDBTables, norm)

	return contracts.SideEffectsResult{
		Postgres: pg,
		SQS:      sqsRes,
		S3:       s3Res,
		DynamoDB: ddbRes,
	}
}

func diffPostgres(
	tables []string,
	legBefore, legAfter, tgtBefore, tgtAfter map[string][]map[string]any,
	norm *Normalizer,
) contracts.PostgresSideEffect {
	diffs := make([]contracts.PostgresTableDiff, 0, len(tables))
	matched := true

	for _, tbl := range tables {
		legDelta := len(legAfter[tbl]) - len(legBefore[tbl])
		tgtDelta := len(tgtAfter[tbl]) - len(tgtBefore[tbl])
		var rowMismatches []map[string]any

		if legDelta != tgtDelta {
			matched = false
		}

		// Compare newly added rows when counts match or overlap.
		legAdded := sliceAddedRows(legBefore[tbl], legAfter[tbl])
		tgtAdded := sliceAddedRows(tgtBefore[tbl], tgtAfter[tbl])
		minRows := min(len(legAdded), len(tgtAdded))
		for i := 0; i < minRows; i++ {
			nl, _ := norm.NormalizePayload(legAdded[i], nil)
			nt, _ := norm.NormalizePayload(tgtAdded[i], nil)
			if jDiffs := norm.CompareJSON("$", nl, nt); len(jDiffs) > 0 {
				matched = false
				rowMismatches = append(rowMismatches, map[string]any{
					"row_index": i,
					"diffs":     jDiffs,
				})
			}
		}
		if rowMismatches == nil {
			rowMismatches = []map[string]any{}
		}
		diffs = append(diffs, contracts.PostgresTableDiff{
			Table:           tbl,
			LegacyDeltaRows: legDelta,
			TargetDeltaRows: tgtDelta,
			RowMismatches:   rowMismatches,
		})
	}

	return contracts.PostgresSideEffect{
		Matched:    matched,
		TableDiffs: diffs,
	}
}

func diffSQS(
	queues []string,
	legBefore, legAfter, tgtBefore, tgtAfter map[string]SQSQueueSnapshot,
) contracts.SQSSideEffect {
	diffs := make([]contracts.SQSQueueDiff, 0, len(queues))
	matched := true

	for _, q := range queues {
		if strings.HasSuffix(q, "-dlq") {
			continue
		}
		legMsgDelta := max(0, legAfter[q].MessagesCount-legBefore[q].MessagesCount)
		tgtMsgDelta := max(0, tgtAfter[q].MessagesCount-tgtBefore[q].MessagesCount)
		tgtDLQDelta := max(0, tgtAfter[q].DLQCount-tgtBefore[q].DLQCount)

		reason := ""
		if tgtDLQDelta > 0 {
			matched = false
			reason = fmt.Sprintf("Target routed %d message(s) to DLQ %s", tgtDLQDelta, tgtAfter[q].DLQName)
		} else if legMsgDelta != tgtMsgDelta {
			matched = false
			reason = fmt.Sprintf("Queue message delta mismatch: legacy=%d target=%d", legMsgDelta, tgtMsgDelta)
		}

		diffs = append(diffs, contracts.SQSQueueDiff{
			Queue:               q,
			LegacyMessagesCount: legMsgDelta,
			TargetMessagesCount: tgtMsgDelta,
			DLQName:             tgtAfter[q].DLQName,
			TargetDLQCount:      tgtDLQDelta,
			Reason:              reason,
		})
	}

	return contracts.SQSSideEffect{
		Matched:    matched,
		QueueDiffs: diffs,
	}
}

func diffS3(
	buckets []string,
	legBefore, legAfter, tgtBefore, tgtAfter map[string][]S3ObjectSnapshot,
) contracts.S3SideEffect {
	diffs := make([]contracts.S3BucketDiff, 0, len(buckets))
	matched := true

	for _, b := range buckets {
		legObjs := sliceAddedS3(legBefore[b], legAfter[b])
		tgtObjs := sliceAddedS3(tgtBefore[b], tgtAfter[b])

		ctMatched := true
		shaMatched := true
		var sizeDelta int64

		if len(legObjs) != len(tgtObjs) {
			matched = false
			ctMatched = false
			shaMatched = false
		} else {
			for i := range legObjs {
				sizeDelta += tgtObjs[i].SizeBytes - legObjs[i].SizeBytes
				if legObjs[i].ContentType != tgtObjs[i].ContentType {
					ctMatched = false
					matched = false
				}
				if legObjs[i].SHA256 != tgtObjs[i].SHA256 {
					shaMatched = false
					matched = false
				}
			}
		}

		diffs = append(diffs, contracts.S3BucketDiff{
			Bucket:             b,
			LegacyObjects:      len(legObjs),
			TargetObjects:      len(tgtObjs),
			ContentTypeMatched: ctMatched,
			SizeBytesDelta:     sizeDelta,
			SHA256Matched:      shaMatched,
		})
	}

	return contracts.S3SideEffect{
		Matched:     matched,
		BucketDiffs: diffs,
	}
}

func diffDynamoDB(
	tables []string,
	legBefore, legAfter, tgtBefore, tgtAfter map[string][]map[string]any,
	norm *Normalizer,
) contracts.DynamoDBSideEffect {
	diffs := make([]contracts.DynamoDBTableDiff, 0, len(tables))
	matched := true

	for _, tbl := range tables {
		legDelta := len(legAfter[tbl]) - len(legBefore[tbl])
		tgtDelta := len(tgtAfter[tbl]) - len(tgtBefore[tbl])
		var itemMismatches []map[string]any

		if legDelta != tgtDelta {
			matched = false
		}
		legAdded := sliceAddedRows(legBefore[tbl], legAfter[tbl])
		tgtAdded := sliceAddedRows(tgtBefore[tbl], tgtAfter[tbl])
		minItems := min(len(legAdded), len(tgtAdded))
		for i := 0; i < minItems; i++ {
			nl, _ := norm.NormalizePayload(legAdded[i], nil)
			nt, _ := norm.NormalizePayload(tgtAdded[i], nil)
			if jDiffs := norm.CompareJSON("$", nl, nt); len(jDiffs) > 0 {
				matched = false
				itemMismatches = append(itemMismatches, map[string]any{
					"item_index": i,
					"diffs":      jDiffs,
				})
			}
		}
		if itemMismatches == nil {
			itemMismatches = []map[string]any{}
		}
		diffs = append(diffs, contracts.DynamoDBTableDiff{
			Table:            tbl,
			LegacyItemsDelta: legDelta,
			TargetItemsDelta: tgtDelta,
			ItemMismatches:   itemMismatches,
		})
	}

	return contracts.DynamoDBSideEffect{
		Matched:    matched,
		TableDiffs: diffs,
	}
}

func sliceAddedRows(before, after []map[string]any) []map[string]any {
	if len(after) <= len(before) {
		return nil
	}
	return after[len(before):]
}

func sliceAddedS3(before, after []S3ObjectSnapshot) []S3ObjectSnapshot {
	if len(after) <= len(before) {
		return nil
	}
	return after[len(before):]
}
