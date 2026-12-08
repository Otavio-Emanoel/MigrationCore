package orchestrator

import (
	"fmt"
	"slices"
	"time"

	"github.com/migrationcore/migrationcore/backend/internal/config"
)

// State represents a deterministic execution state of a MigrationCore run
// matching docs/01-architecture.md and docs/02-flows-and-diagrams.md.
type State string

const (
	StateIDLE           State = "IDLE"
	StatePREFLIGHT      State = "PREFLIGHT"
	StateDISCOVERING    State = "DISCOVERING"
	StatePROVISIONING   State = "PROVISIONING"
	StateVALIDATING     State = "VALIDATING"
	StateEVALUATING     State = "EVALUATING"
	StateHEALINGPREPARE State = "HEALING_PREPARE"
	StateHEALINGRUNNING State = "HEALING_RUNNING"
	StateROLLINGBACK    State = "ROLLING_BACK"
	StateVERIFIED       State = "VERIFIED"
	StateFAILED         State = "FAILED"
	StateCANCELLED      State = "CANCELLED"
)

var allStates = []State{
	StateIDLE,
	StatePREFLIGHT,
	StateDISCOVERING,
	StatePROVISIONING,
	StateVALIDATING,
	StateEVALUATING,
	StateHEALINGPREPARE,
	StateHEALINGRUNNING,
	StateROLLINGBACK,
	StateVERIFIED,
	StateFAILED,
	StateCANCELLED,
}

var transitionTable = map[State][]State{
	StateIDLE:           {StatePREFLIGHT, StateCANCELLED},
	StatePREFLIGHT:      {StateDISCOVERING, StateFAILED, StateCANCELLED},
	StateDISCOVERING:    {StatePROVISIONING, StateFAILED, StateCANCELLED},
	StatePROVISIONING:   {StateVALIDATING, StateHEALINGPREPARE, StateFAILED, StateCANCELLED},
	StateVALIDATING:     {StateEVALUATING, StateFAILED, StateCANCELLED},
	StateEVALUATING:     {StateVERIFIED, StateROLLINGBACK, StateHEALINGPREPARE, StateFAILED, StateCANCELLED},
	StateHEALINGPREPARE: {StateHEALINGRUNNING, StateFAILED, StateCANCELLED},
	StateHEALINGRUNNING: {StatePROVISIONING, StateROLLINGBACK, StateCANCELLED},
	StateROLLINGBACK:    {StateHEALINGPREPARE, StateFAILED, StateCANCELLED},
	StateVERIFIED:       nil,
	StateFAILED:         nil,
	StateCANCELLED:      nil,
}

// ValidStates returns a copy of all 12 valid run states.
func ValidStates() []State {
	out := make([]State, len(allStates))
	copy(out, allStates)
	return out
}

// ParseState converts a string into a validated State.
func ParseState(raw string) (State, error) {
	s := State(raw)
	if !slices.Contains(allStates, s) {
		return "", fmt.Errorf("unknown run state %q", raw)
	}
	return s, nil
}

// IsTerminal reports whether the state is an absorbing end state.
func (s State) IsTerminal() bool {
	return s == StateVERIFIED || s == StateFAILED || s == StateCANCELLED
}

// CanTransition reports whether transitioning directly from -> to is permitted.
func CanTransition(from, to State) bool {
	allowed, ok := transitionTable[from]
	if !ok {
		return false
	}
	return slices.Contains(allowed, to)
}

// AllowedNext returns a slice of valid target states reachable from the given state.
func AllowedNext(from State) []State {
	allowed := transitionTable[from]
	out := make([]State, len(allowed))
	copy(out, allowed)
	return out
}

// TimeoutFor returns the operational timeout budget for s per docs/02-flows-and-diagrams.md Section 1.2.
func TimeoutFor(s State, cfg *config.Config) time.Duration {
	switch s {
	case StatePREFLIGHT:
		return 30 * time.Second
	case StateDISCOVERING:
		return 120 * time.Second
	case StatePROVISIONING:
		return 300 * time.Second
	case StateVALIDATING:
		if cfg != nil && cfg.Validation.GlobalTimeoutSeconds > 0 {
			return time.Duration(cfg.Validation.GlobalTimeoutSeconds) * time.Second
		}
		return 300 * time.Second
	case StateEVALUATING:
		return 10 * time.Second
	case StateHEALINGPREPARE:
		return 20 * time.Second
	case StateHEALINGRUNNING:
		if cfg != nil && cfg.AI.TimeoutSeconds > 0 {
			return time.Duration(cfg.AI.TimeoutSeconds) * time.Second
		}
		return 180 * time.Second
	case StateROLLINGBACK:
		return 20 * time.Second
	default:
		return 0
	}
}
