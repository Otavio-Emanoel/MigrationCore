package replayer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/contracts"
)

const maxResponseBodyBytes = 10 << 20 // 10 MiB

// HTTPResponseCapture records one observed HTTP response from a twin.
type HTTPResponseCapture struct {
	StatusCode int               `json:"status_code"`
	Headers    map[string]string `json:"headers"`
	Body       any               `json:"body"`
	LatencyMS  float64           `json:"latency_ms"`
}

// CaseExchange pairs the legacy and target HTTP responses for a single TestCase.
type CaseExchange struct {
	Legacy HTTPResponseCapture `json:"legacy"`
	Target HTTPResponseCapture `json:"target"`
}

// Replayer executes synchronized differential HTTP requests and load scenarios against twin endpoints.
type Replayer struct {
	client             *http.Client
	requestTimeout     time.Duration
	sideEffectSettleMS int
}

// NewReplayer builds a Replayer configured from ValidationConfig.
func NewReplayer(cfg config.ValidationConfig) *Replayer {
	reqTimeout := 5000 * time.Millisecond
	if cfg.RequestTimeoutMS > 0 {
		reqTimeout = time.Duration(cfg.RequestTimeoutMS) * time.Millisecond
	}
	settle := 300
	if cfg.SideEffectSettleMS != nil {
		settle = *cfg.SideEffectSettleMS
	}

	client := &http.Client{
		Timeout: reqTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			// Preserve 3xx responses so status/Location differences are caught directly.
			return http.ErrUseLastResponse
		},
	}

	return &Replayer{
		client:             client,
		requestTimeout:     reqTimeout,
		sideEffectSettleMS: settle,
	}
}

// ExecuteCase dispatches identical HTTP requests concurrently to legacyBaseURL and targetBaseURL.
func (r *Replayer) ExecuteCase(ctx context.Context, legacyBaseURL, targetBaseURL string, tc contracts.TestCase) (*CaseExchange, error) {
	var bodyBytes []byte
	if tc.Request.Body != nil {
		var err error
		bodyBytes, err = json.Marshal(tc.Request.Body)
		if err != nil {
			return nil, fmt.Errorf("marshal request body for %s: %w", tc.ID, err)
		}
	}

	var (
		wg      sync.WaitGroup
		legResp HTTPResponseCapture
		tgtResp HTTPResponseCapture
		legErr  error
		tgtErr  error
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		legResp, legErr = r.doSingle(ctx, legacyBaseURL, tc.Request, bodyBytes)
	}()
	go func() {
		defer wg.Done()
		tgtResp, tgtErr = r.doSingle(ctx, targetBaseURL, tc.Request, bodyBytes)
	}()
	wg.Wait()

	if legErr != nil {
		return nil, fmt.Errorf("legacy request %s: %w", tc.ID, legErr)
	}
	if tgtErr != nil {
		return nil, fmt.Errorf("target request %s: %w", tc.ID, tgtErr)
	}

	if hasActiveSideEffects(tc.SideEffectProbes) && r.sideEffectSettleMS > 0 {
		timer := time.NewTimer(time.Duration(r.sideEffectSettleMS) * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}

	return &CaseExchange{
		Legacy: legResp,
		Target: tgtResp,
	}, nil
}

func (r *Replayer) doSingle(ctx context.Context, baseURL string, spec contracts.HTTPRequestSpec, bodyBytes []byte) (HTTPResponseCapture, error) {
	fullURL, err := buildTargetURL(baseURL, spec.Path, spec.Query)
	if err != nil {
		return HTTPResponseCapture{}, err
	}

	var bodyReader io.Reader
	if bodyBytes != nil {
		bodyReader = bytes.NewReader(bodyBytes)
	}

	reqCtx, cancel := context.WithTimeout(ctx, r.requestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, spec.Method, fullURL, bodyReader)
	if err != nil {
		return HTTPResponseCapture{}, fmt.Errorf("build request: %w", err)
	}
	for k, v := range spec.Headers {
		req.Header.Set(k, v)
	}

	start := time.Now()
	resp, err := r.client.Do(req)
	elapsedMS := float64(time.Since(start).Microseconds()) / 1000.0
	if err != nil {
		return HTTPResponseCapture{}, fmt.Errorf("execute %s %s: %w", spec.Method, fullURL, err)
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes))
	if err != nil {
		return HTTPResponseCapture{}, fmt.Errorf("read response body: %w", err)
	}

	headers := make(map[string]string, len(resp.Header))
	for k, vals := range resp.Header {
		headers[k] = strings.Join(vals, ", ")
	}

	return HTTPResponseCapture{
		StatusCode: resp.StatusCode,
		Headers:    headers,
		Body:       decodeResponseBody(rawBody),
		LatencyMS:  math.Round(elapsedMS*100) / 100,
	}, nil
}

// RunLoadScenarios runs concurrent latency regression benchmarks against legacy and target twins.
func (r *Replayer) RunLoadScenarios(
	ctx context.Context,
	legacyBaseURL, targetBaseURL string,
	scenarios []contracts.LoadScenario,
	lp config.LoadProfileConfig,
) (*contracts.LoadMetrics, error) {
	if lp.Enabled == nil || !*lp.Enabled || len(scenarios) == 0 {
		return &contracts.LoadMetrics{
			Enabled: false,
			Passed:  true,
		}, nil
	}

	legStats, err := r.runTargetLoad(ctx, legacyBaseURL, scenarios, lp)
	if err != nil {
		return nil, fmt.Errorf("legacy load run: %w", err)
	}
	tgtStats, err := r.runTargetLoad(ctx, targetBaseURL, scenarios, lp)
	if err != nil {
		return nil, fmt.Errorf("target load run: %w", err)
	}

	baseP95 := math.Max(legStats.p95, 1.0)
	regPct := math.Max(0.0, ((tgtStats.p95-legStats.p95)/baseP95)*100.0)
	passed := tgtStats.errorRatePct <= lp.MaxErrorRatePct && regPct <= lp.MaxP95RegressionPct

	return &contracts.LoadMetrics{
		Enabled:            true,
		Passed:             passed,
		LegacyP50MS:        round2(legStats.p50),
		TargetP50MS:        round2(tgtStats.p50),
		LegacyP95MS:        round2(legStats.p95),
		TargetP95MS:        round2(tgtStats.p95),
		LegacyP99MS:        round2(legStats.p99),
		TargetP99MS:        round2(tgtStats.p99),
		LegacyErrorRatePct: round2(legStats.errorRatePct),
		TargetErrorRatePct: round2(tgtStats.errorRatePct),
	}, nil
}

type loadStats struct {
	p50          float64
	p95          float64
	p99          float64
	errorRatePct float64
}

func (r *Replayer) runTargetLoad(
	ctx context.Context,
	baseURL string,
	scenarios []contracts.LoadScenario,
	lp config.LoadProfileConfig,
) (loadStats, error) {
	duration := lp.DurationSeconds
	if duration <= 0 {
		duration = scenarios[0].DurationSeconds
	}
	if duration <= 0 {
		duration = 5
	}
	concurrency := lp.Concurrency
	if concurrency <= 0 {
		concurrency = scenarios[0].Concurrency
	}
	if concurrency <= 0 {
		concurrency = 4
	}

	loadCtx, cancel := context.WithTimeout(ctx, time.Duration(duration)*time.Second)
	defer cancel()

	var (
		mu        sync.Mutex
		latencies []float64
		totalReqs atomic.Int64
		errReqs   atomic.Int64
		wg        sync.WaitGroup
	)

	for workerID := 0; workerID < concurrency; workerID++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			idx := w % len(scenarios)
			for {
				if loadCtx.Err() != nil {
					return
				}
				sc := scenarios[idx]
				idx = (idx + 1) % len(scenarios)

				var bodyBytes []byte
				if sc.Body != nil {
					bodyBytes, _ = json.Marshal(sc.Body)
				}
				spec := contracts.HTTPRequestSpec{
					Method:  sc.Method,
					Path:    sc.Path,
					Headers: sc.Headers,
					Query:   map[string]string{},
					Body:    sc.Body,
				}
				resp, err := r.doSingle(loadCtx, baseURL, spec, bodyBytes)
				if loadCtx.Err() != nil && err != nil {
					return
				}
				totalReqs.Add(1)
				if err != nil || resp.StatusCode >= 500 {
					errReqs.Add(1)
					continue
				}
				mu.Lock()
				latencies = append(latencies, resp.LatencyMS)
				mu.Unlock()
			}
		}(workerID)
	}
	wg.Wait()

	if ctx.Err() != nil {
		return loadStats{}, ctx.Err()
	}

	total := totalReqs.Load()
	errPct := 0.0
	if total > 0 {
		errPct = (float64(errReqs.Load()) / float64(total)) * 100.0
	}

	sort.Float64s(latencies)
	return loadStats{
		p50:          percentile(latencies, 0.50),
		p95:          percentile(latencies, 0.95),
		p99:          percentile(latencies, 0.99),
		errorRatePct: errPct,
	}, nil
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func buildTargetURL(baseURL, path string, query map[string]string) (string, error) {
	base := strings.TrimRight(baseURL, "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u, err := url.Parse(base + path)
	if err != nil {
		return "", fmt.Errorf("invalid target URL %s%s: %w", base, path, err)
	}
	if len(query) > 0 {
		q := u.Query()
		keys := make([]string, 0, len(query))
		for k := range query {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			q.Set(k, query[k])
		}
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

func decodeResponseBody(raw []byte) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var parsed any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err == nil {
		return normalizeJSONNumbers(parsed)
	}
	return string(raw)
}

func normalizeJSONNumbers(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		for k, val := range tv {
			tv[k] = normalizeJSONNumbers(val)
		}
		return tv
	case []any:
		for i, val := range tv {
			tv[i] = normalizeJSONNumbers(val)
		}
		return tv
	case json.Number:
		if f, err := tv.Float64(); err == nil {
			return f
		}
		return tv.String()
	default:
		return tv
	}
}

func hasActiveSideEffects(p contracts.SideEffectProbes) bool {
	return len(p.PostgresTables) > 0 || len(p.SQSQueues) > 0 || len(p.S3Buckets) > 0 || len(p.DynamoDBTables) > 0
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
