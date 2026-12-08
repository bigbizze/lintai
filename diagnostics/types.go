package diagnostics

import "fmt"

type Kind string

const (
	KindArchitectureViolation Kind = "architecture_violation"
	KindRuleExecutionError    Kind = "rule_execution_error"
	// KindUnusedSuppression is an entry of the suppressions file that
	// allows more violations than the run found. Its rule id is the rule
	// of the entry, and its location is line 1 of the file of the entry.
	KindUnusedSuppression Kind = "unused_suppression"
	// KindRuleConfigurationError is a row of a configuration predicate: a problem
	// in the rule's own options. Its severity is always error and it is never
	// suppressed.
	KindRuleConfigurationError Kind = "rule_configuration_error"
)

// ConfigEntry names the option that a diagnostic is about.
type ConfigEntry struct {
	Pointer string `json:"pointer"`
}

type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	// SeverityOff is a configuration value only. A rule with severity off
	// is not evaluated, so no diagnostic has this severity.
	SeverityOff Severity = "off"
)

// ParseSeverity parses a configured rule severity: error, warning or off.
func ParseSeverity(value string) (Severity, error) {
	switch severity := Severity(value); severity {
	case SeverityError, SeverityWarning, SeverityOff:
		return severity, nil
	}
	return "", fmt.Errorf("invalid severity %q: use error, warning or off", value)
}

type SourceLocation struct {
	File        string `json:"file"`
	StartLine   int    `json:"startLine"`
	StartColumn int    `json:"startColumn"`
	EndLine     int    `json:"endLine"`
	EndColumn   int    `json:"endColumn"`
}

type EntityIdentity struct {
	SemanticKey string `json:"semantic_key"`
}

type Provenance struct {
	FactRevision       string   `json:"fact_revision"`
	RuleVersion        int      `json:"rule_version"`
	ProducerNamespaces []string `json:"producer_namespaces,omitempty"`
}

type Diagnostic struct {
	RuleID         string          `json:"rule_id"`
	AssertionID    string          `json:"assertion_id"`
	DiagnosticKind Kind            `json:"diagnostic_kind"`
	Severity       Severity        `json:"severity"`
	Message        string          `json:"message"`
	SourceLocation *SourceLocation `json:"source_location,omitempty"`
	EntityIdentity *EntityIdentity `json:"entity_identity,omitempty"`
	ConfigEntry    *ConfigEntry    `json:"config_entry,omitempty"`
	Provenance     Provenance      `json:"provenance"`
	Phase          string          `json:"phase,omitempty"`
	Explanation    []string        `json:"explanation,omitempty"`
}
