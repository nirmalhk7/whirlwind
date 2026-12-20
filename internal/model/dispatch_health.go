package model

// DispatchHealth describes the latest settings and sandbox readiness in this
// supervisor process. An online supervisor can still be unable to dispatch.
type DispatchHealth struct {
	Warning     string `json:"warning,omitempty"`
	Checked     bool   `json:"checked"`
	BlockReason string `json:"block_reason,omitempty"`
}
