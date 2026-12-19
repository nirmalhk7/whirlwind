package model

// TaskRecovery explains the saved state of one execution plan.
type TaskRecovery struct {
	IdeaCRC32     string         `json:"idea_crc32,omitempty"`
	PlanID        string         `json:"plan_id"`
	RecordVersion int            `json:"record_version"`
	PlanVersion   int            `json:"plan_version"`
	Stage         string         `json:"stage"`
	Blocker       string         `json:"blocker,omitempty"`
	NextAction    string         `json:"next_action"`
	NextCheckAt   string         `json:"next_check_at,omitempty"`
	Budget        RecoveryBudget `json:"budget"`
}

type RecoveryBudget struct {
	Source                string   `json:"source"`
	TokenLimit            int64    `json:"token_limit,omitempty"`
	CostLimit             float64  `json:"cost_limit,omitempty"`
	KnownTokens           int64    `json:"known_tokens"`
	KnownCost             float64  `json:"known_cost"`
	ReservedTokens        int64    `json:"reserved_tokens"`
	ReservedCost          float64  `json:"reserved_cost"`
	UnknownTokenAttempts  int      `json:"unknown_token_attempts"`
	UnknownCostAttempts   int      `json:"unknown_cost_attempts"`
	UncertainReservations int      `json:"uncertain_reservations"`
	RemainingTokens       *int64   `json:"remaining_tokens"`
	RemainingCost         *float64 `json:"remaining_cost"`
}
