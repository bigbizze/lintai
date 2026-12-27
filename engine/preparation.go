package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/facts"
	"github.com/bigbizze/lintai/runtime"
)

func (rule *ruleRecord) addError(id, phase string, version int, message string, location *diagnostics.SourceLocation, entry *diagnostics.ConfigEntry) {
	item := errorDiagnostic(id, phase, version, "", nil, message)
	item.SourceLocation, item.ConfigEntry = location, entry
	rule.diagnostics = append(rule.diagnostics, item)
}

func classifyRuleIDs(catalog *ruleCatalog, options Config) (map[string]struct{}, int) {
	known := make(map[string]struct{})
	byID := make(map[string][]*ruleRecord)
	loaded := 0
	for _, rule := range catalog.rules {
		if rule.metadata.ID != "" {
			loaded++
		}
		id := rule.metadata.ID
		if id != "" {
			known[id] = struct{}{}
			if runtime.ValidateRuleID(id) == nil {
				byID[id] = append(byID[id], rule)
			}
		}
	}
	for _, rule := range catalog.rules {
		peers := byID[rule.metadata.ID]
		if len(peers) < 2 {
			continue
		}
		keys := make([]string, len(peers))
		for i, peer := range peers {
			keys[i] = peer.path
		}
		rule.addError(rule.metadata.ID, "config", rule.metadata.Version, duplicateIDMessage(rule.metadata.ID, keys), options.configLocation(options.ConfigLocations.Entry(rule.path)), nil)
		rule.disposition = ruleDuplicate
	}
	return known, loaded
}

// ruleStatuses lists the entries of the catalog that have a valid ID that no
// other entry has, sorted by ID. An entry is listed even when it failed to load
// or to evaluate.
func ruleStatuses(catalog *ruleCatalog, options Config) []RuleStatus {
	entries := make(map[string]int, len(catalog.rules))
	for _, rule := range catalog.rules {
		if id := rule.metadata.ID; id != "" && runtime.ValidateRuleID(id) == nil {
			entries[id]++
		}
	}
	statuses := make([]RuleStatus, 0, len(entries))
	for id, count := range entries {
		if count == 1 {
			statuses = append(statuses, RuleStatus{ID: id, Severity: severityOf(options, id)})
		}
	}
	slices.SortFunc(statuses, func(left, right RuleStatus) int { return strings.Compare(left.ID, right.ID) })
	return statuses
}

func generateRulePrograms(catalog *ruleCatalog, options Config) {
	for _, rule := range catalog.rules {
		if rule.loadError != nil {
			rule.addError(ruleIDOrPath(rule.metadata.ID, rule.path), "load", rule.metadata.Version, fmt.Sprintf("%s: %v", rule.path, rule.loadError), options.configLocation(options.ConfigLocations.Entry(rule.path)), nil)
			continue
		}
		if rule.disposition != rulePending {
			continue
		}
		rule.severity = severityOf(options, rule.metadata.ID)
		if rule.severity == diagnostics.SeverityOff {
			rule.disposition = ruleDisabled
			continue
		}
		if err := rule.loaded.Configure(options.Rule[rule.metadata.ID].Options); err != nil {
			var issues *runtime.ConfigIssuesError
			if errors.As(err, &issues) {
				for _, issue := range issues.Issues {
					message := "options: " + issue.Message
					if issue.Pointer != "" {
						message = "option " + issue.Pointer + ": " + issue.Message
					}
					rule.addError(rule.metadata.ID, "config", rule.metadata.Version, message,
						options.configLocation(options.ConfigLocations.Option(rule.metadata.ID, issue.Pointer)), &diagnostics.ConfigEntry{Pointer: issue.Pointer})
				}
			} else {
				rule.addError(rule.metadata.ID, "config", rule.metadata.Version, err.Error(),
					options.configLocation(options.ConfigLocations.Option(rule.metadata.ID, "")), &diagnostics.ConfigEntry{Pointer: ""})
			}
			rule.disposition = ruleFailed
			continue
		}
		output, err := rule.loaded.Program()
		if err != nil {
			rule.addError(rule.metadata.ID, "program", rule.metadata.Version, err.Error(), nil, nil)
			rule.disposition = ruleFailed
			continue
		}
		rule.output, rule.disposition = output, ruleGenerated
	}
}

func prepareRulePlans(catalog *ruleCatalog, producers producerCatalog, enableVirtual bool) {
	for _, rule := range catalog.rules {
		if rule.disposition != ruleGenerated {
			continue
		}
		metadata := rule.metadata
		key, keyErr := generatedRulePlanKey(producers.identity, rule.output, metadata.Report, metadata.ReportConfig, metadata.ExpectNonEmpty, metadata.Suppressions)
		entry := rule.retained
		var plan *rulePlan
		if keyErr == nil && key != "" && entry.planKey == key && entry.planVirtual == enableVirtual {
			plan = entry.plan
		}
		var perr *phaseError
		if plan == nil {
			plan, perr = prepareProgramWithVirtual(producers.sources, producers.schemaDecls, producers.graph, producers.namespaces,
				rule.output, metadata.Report, metadata.ReportConfig, metadata.ExpectNonEmpty, metadata.Suppressions, enableVirtual)
			if perr == nil && keyErr == nil && key != "" {
				entry.planKey, entry.planVirtual, entry.plan = key, enableVirtual, plan
			}
		}
		if perr != nil {
			rule.addError(rule.metadata.ID, perr.phase, rule.metadata.Version, perr.Error(), nil, nil)
			rule.disposition = ruleFailed
			continue
		}
		rule.plan, rule.disposition = plan, rulePlanned
	}
}

func ruleRelationDemand(catalog *ruleCatalog) ([]*ruleRecord, map[string]map[facts.Predicate]struct{}) {
	var jobs []*ruleRecord
	requested := make(map[string]map[facts.Predicate]struct{})
	for _, rule := range catalog.rules {
		if rule.disposition != rulePlanned {
			continue
		}
		// Validated catalog declarations make every base predicate a qualified
		// producer relation with its exact arity.
		for predicate := range rule.plan.basePredicates {
			namespace, _, _ := strings.Cut(predicate.Symbol, ".")
			if requested[namespace] == nil {
				requested[namespace] = make(map[facts.Predicate]struct{})
			}
			requested[namespace][facts.Predicate{Name: predicate.Symbol, Arity: predicate.Arity}] = struct{}{}
		}
		jobs = append(jobs, rule)
	}
	return jobs, requested
}
