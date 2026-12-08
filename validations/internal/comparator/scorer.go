package comparator

import (
	"fmt"
	"math"
	"strings"

	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/contracts"
)

var allDimensions = []string{"http", "postgres", "sqs", "s3", "dynamodb", "latency"}

// CaseEvaluationInput combines a TestCase definition with its normalized HTTP & side-effect comparison.
type CaseEvaluationInput struct {
	Case        contracts.TestCase
	HTTP        contracts.HTTPDiffResult
	SideEffects contracts.SideEffectsResult
}

// BuildParityReport computes weighted dimension scores, effective weight renormalization,
// blocking mismatch counts, and global pass/fail status per docs/03-data-contracts.md Section 5.2.
func BuildParityReport(
	runID string,
	iteration int,
	commitSHA string,
	cfg *config.Config,
	inputs []CaseEvaluationInput,
	loadMetrics contracts.LoadMetrics,
	infraDiag contracts.InfraDiagnostics,
	durationMS int64,
) (*contracts.ParityReport, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config is nil")
	}

	type dimAccumulator struct {
		weightedMatchSum float64
		weightSum        float64
		checksPassed     int
		checksTotal      int
	}
	acc := make(map[string]*dimAccumulator, len(allDimensions))
	for _, d := range allDimensions {
		acc[d] = &dimAccumulator{}
	}

	// Accumulate dimension statistics across cases.
	for _, in := range inputs {
		w := in.Case.Weight
		if w <= 0 {
			w = 1.0
		}

		// HTTP is always active for every case.
		acc["http"].checksTotal++
		acc["http"].weightSum += w
		if in.HTTP.Matched {
			acc["http"].checksPassed++
			acc["http"].weightedMatchSum += w
		}

		if len(in.Case.SideEffectProbes.PostgresTables) > 0 {
			acc["postgres"].checksTotal++
			acc["postgres"].weightSum += w
			if in.SideEffects.Postgres.Matched {
				acc["postgres"].checksPassed++
				acc["postgres"].weightedMatchSum += w
			}
		}
		if hasNonDLQQueues(in.Case.SideEffectProbes.SQSQueues) {
			acc["sqs"].checksTotal++
			acc["sqs"].weightSum += w
			if in.SideEffects.SQS.Matched {
				acc["sqs"].checksPassed++
				acc["sqs"].weightedMatchSum += w
			}
		}
		if len(in.Case.SideEffectProbes.S3Buckets) > 0 {
			acc["s3"].checksTotal++
			acc["s3"].weightSum += w
			if in.SideEffects.S3.Matched {
				acc["s3"].checksPassed++
				acc["s3"].weightedMatchSum += w
			}
		}
		if len(in.Case.SideEffectProbes.DynamoDBTables) > 0 {
			acc["dynamodb"].checksTotal++
			acc["dynamodb"].weightSum += w
			if in.SideEffects.DynamoDB.Matched {
				acc["dynamodb"].checksPassed++
				acc["dynamodb"].weightedMatchSum += w
			}
		}
	}

	// Latency dimension from load_metrics when enabled.
	if loadMetrics.Enabled {
		acc["latency"].checksTotal = 1
		if loadMetrics.Passed {
			acc["latency"].checksPassed = 1
		}
	}

	// Compute active configured weight sum for renormalization.
	var activeConfiguredSum float64
	rawScores := make(map[string]float64, len(allDimensions))
	activeFlags := make(map[string]bool, len(allDimensions))

	for _, dim := range allDimensions {
		da := acc[dim]
		if da.checksTotal == 0 {
			activeFlags[dim] = false
			rawScores[dim] = 0
			continue
		}
		activeFlags[dim] = true
		activeConfiguredSum += cfg.ParityScore.Weights[dim]
		if dim == "latency" {
			rawScores[dim] = computeLatencyRawScore(loadMetrics, cfg.Validation.LoadProfile)
		} else {
			rawScores[dim] = round2(100.0 * (da.weightedMatchSum / da.weightSum))
		}
	}

	dimsOut := make(map[string]contracts.DimensionScore, len(allDimensions))
	var globalScore float64
	for _, dim := range allDimensions {
		cfgW := cfg.ParityScore.Weights[dim]
		effW := 0.0
		contrib := 0.0
		if activeFlags[dim] && activeConfiguredSum > 0 {
			effW = cfgW / activeConfiguredSum
			contrib = effW * rawScores[dim]
			globalScore += contrib
		}
		dimsOut[dim] = contracts.DimensionScore{
			Active:               activeFlags[dim],
			ConfiguredWeight:     round4(cfgW),
			EffectiveWeight:      round4(effW),
			RawScore:             round2(rawScores[dim]),
			WeightedContribution: round2(contrib),
			ChecksPassed:         acc[dim].checksPassed,
			ChecksTotal:          acc[dim].checksTotal,
		}
	}
	globalScore = round2(globalScore)

	// Build per-case results and count blocking mismatches.
	casesOut := make([]contracts.CaseParityResult, 0, len(inputs))
	passedCases := 0
	failedCases := 0
	blockingMismatches := 0

	for _, in := range inputs {
		caseScore, casePassed, caseBlockingCount := evaluateSingleCase(in, cfg.ParityScore.Weights)
		if casePassed {
			passedCases++
		} else {
			failedCases++
			if in.Case.Blocking {
				blockingMismatches += caseBlockingCount
			}
		}
		casesOut = append(casesOut, contracts.CaseParityResult{
			CaseID:      in.Case.ID,
			CaseName:    in.Case.Name,
			Passed:      casePassed,
			Blocking:    in.Case.Blocking,
			CaseScore:   round2(caseScore),
			HTTP:        in.HTTP,
			SideEffects: in.SideEffects,
		})
	}

	minScore := cfg.EffectiveMinParityScore()
	failOnBlocking := cfg.ShouldFailOnBlockingMismatch()
	overallPassed := globalScore >= minScore && (!failOnBlocking || blockingMismatches == 0)

	status := "FAILED"
	if overallPassed {
		status = "PASSED"
	}

	if infraDiag.LegacyLogsTail == nil {
		infraDiag.LegacyLogsTail = []string{}
	}
	if infraDiag.TargetLogsTail == nil {
		infraDiag.TargetLogsTail = []string{}
	}

	report := &contracts.ParityReport{
		SchemaVersion: contracts.SchemaVersion,
		RunID:         runID,
		Iteration:     iteration,
		CommitSHA:     commitSHA,
		Status:        status,
		Summary: contracts.ParitySummary{
			ParityScore:        globalScore,
			Passed:             overallPassed,
			TotalCases:         len(casesOut),
			PassedCases:        passedCases,
			FailedCases:        failedCases,
			BlockingMismatches: blockingMismatches,
			DurationMS:         durationMS,
		},
		Dimensions:       dimsOut,
		Cases:            casesOut,
		LoadMetrics:      loadMetrics,
		InfraDiagnostics: infraDiag,
	}

	if err := report.Validate(); err != nil {
		return nil, fmt.Errorf("validate parity report: %w", err)
	}
	return report, nil
}

func evaluateSingleCase(in CaseEvaluationInput, weights map[string]float64) (float64, bool, int) {
	type check struct {
		dim    string
		passed bool
	}
	checks := []check{{dim: "http", passed: in.HTTP.Matched}}
	if len(in.Case.SideEffectProbes.PostgresTables) > 0 {
		checks = append(checks, check{dim: "postgres", passed: in.SideEffects.Postgres.Matched})
	}
	if hasNonDLQQueues(in.Case.SideEffectProbes.SQSQueues) {
		checks = append(checks, check{dim: "sqs", passed: in.SideEffects.SQS.Matched})
	}
	if len(in.Case.SideEffectProbes.S3Buckets) > 0 {
		checks = append(checks, check{dim: "s3", passed: in.SideEffects.S3.Matched})
	}
	if len(in.Case.SideEffectProbes.DynamoDBTables) > 0 {
		checks = append(checks, check{dim: "dynamodb", passed: in.SideEffects.DynamoDB.Matched})
	}

	var wSum, passedWSum float64
	mismatchCount := 0
	for _, c := range checks {
		w := weights[c.dim]
		if w <= 0 {
			w = 0.05
		}
		wSum += w
		if c.passed {
			passedWSum += w
		} else {
			mismatchCount++
		}
	}
	score := 100.0
	if wSum > 0 {
		score = 100.0 * (passedWSum / wSum)
	}
	return score, mismatchCount == 0, mismatchCount
}

func computeLatencyRawScore(lm contracts.LoadMetrics, lp config.LoadProfileConfig) float64 {
	if lm.TargetErrorRatePct > lp.MaxErrorRatePct {
		return 0.0
	}
	maxReg := lp.MaxP95RegressionPct
	if maxReg <= 0 {
		if lm.TargetP95MS <= lm.LegacyP95MS {
			return 100.0
		}
		return 0.0
	}
	base := math.Max(lm.LegacyP95MS, 1.0)
	deltaPct := math.Max(0.0, ((lm.TargetP95MS-lm.LegacyP95MS)/base)*100.0)
	if deltaPct <= maxReg {
		return 100.0
	}
	if deltaPct >= 2*maxReg {
		return 0.0
	}
	return round2(100.0 * (1.0 - (deltaPct-maxReg)/maxReg))
}

func hasNonDLQQueues(queues []string) bool {
	for _, q := range queues {
		if !strings.HasSuffix(q, "-dlq") {
			return true
		}
	}
	return false
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
