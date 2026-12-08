package engine

import (
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/internal/workspace"
	"github.com/bigbizze/lintai/runtime"
)

// ConfigLocations locates rule tables, options and entries in the workspace
// configuration file. Only the configuration loader of this module builds a
// non-zero value.
type ConfigLocations = workspace.ConfigLocations

// configPlace is the location in the configuration file and the option entry
// of a diagnostic. A nil field is absent from the diagnostic.
type configPlace struct {
	location *diagnostics.SourceLocation
	entry    *diagnostics.ConfigEntry
}

func (place configPlace) apply(item *diagnostics.Diagnostic) {
	item.SourceLocation = place.location
	item.ConfigEntry = place.entry
}

// configLocator turns ranges of ConfigLocations into diagnostic locations
// named relative to the workspace root.
type configLocator struct {
	root      string
	locations ConfigLocations
}

func (options Config) locator() configLocator {
	return configLocator{root: options.WorkspaceRoot, locations: options.ConfigLocations}
}

func (locator configLocator) location(found workspace.Range, ok bool) *diagnostics.SourceLocation {
	if !ok || locator.locations.File == "" {
		return nil
	}
	return &diagnostics.SourceLocation{
		File:      reportingName(locator.root, locator.locations.File),
		StartLine: found.StartLine, StartColumn: found.StartColumn,
		EndLine: found.EndLine, EndColumn: found.EndColumn,
	}
}

// entry places a diagnostic about the rule entry path of [rules].entries.
func (locator configLocator) entry(path string) configPlace {
	return configPlace{location: locator.location(locator.locations.Entry(path))}
}

// option places a diagnostic about the option at pointer of rule id.
func (locator configLocator) option(id, pointer string) configPlace {
	return configPlace{
		location: locator.location(locator.locations.Option(id, pointer)),
		entry:    &diagnostics.ConfigEntry{Pointer: pointer},
	}
}

// ruleTable places a diagnostic about the [rule."<id>"] table.
func (locator configLocator) ruleTable(id string) configPlace {
	return configPlace{location: locator.location(locator.locations.RuleTable(id))}
}

// issueMessage is the message of one issue of a failed config.parse.
func issueMessage(issue runtime.ConfigIssue) string {
	if issue.Pointer == "" {
		return "options: " + issue.Message
	}
	return "option " + issue.Pointer + ": " + issue.Message
}
