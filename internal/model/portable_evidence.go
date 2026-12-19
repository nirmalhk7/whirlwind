package model

// PortableEvidence contains only fixed statuses, approved identity digests and
// positional references. It is safe to serialize without walking source records.
type PortableEvidence struct {
	IdeaCRC32 string              `json:"idea_crc32,omitempty"`
	Version   int                 `json:"version"`
	Status    string              `json:"status"`
	Reason    string              `json:"reason,omitempty"`
	Revision  *EvidenceRevision   `json:"revision,omitempty"`
	Criteria  []EvidenceCriterion `json:"criteria,omitempty"`
	Checks    []EvidenceCheck     `json:"checks,omitempty"`
}

type EvidenceRevision struct {
	PlanVersion          int    `json:"plan_version"`
	DocumentSHA256       string `json:"document_sha256"`
	ConfigurationSHA256  string `json:"configuration_sha256"`
	PolicySHA256         string `json:"policy_sha256"`
	BaseCommit           string `json:"base_commit"`
	CandidateCommit      string `json:"candidate_commit"`
	CandidateTree        string `json:"candidate_tree"`
	DeliveredCommit      string `json:"delivered_commit"`
	DeliveredTree        string `json:"delivered_tree"`
	RunnerManifestSHA256 string `json:"runner_manifest_sha256,omitempty"`
}

type EvidenceCriterion struct {
	Judgment string              `json:"judgment"`
	Checks   []EvidenceCheckLink `json:"checks"`
}

type EvidenceCheckLink struct {
	Status      string `json:"status"`
	ResultIndex *int   `json:"result_index,omitempty"`
}

type EvidenceCheck struct {
	Status   string           `json:"status"`
	Artifact EvidenceArtifact `json:"artifact"`
}

type EvidenceArtifact struct {
	State  string `json:"state"`
	SHA256 string `json:"sha256,omitempty"`
	Bytes  *int   `json:"bytes,omitempty"`
}
