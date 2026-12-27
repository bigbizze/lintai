package lintaiapi

import (
	"cmp"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/bigbizze/lintai/internal/tsgo/internal/compiler"
)

// validatedContribution is produced by buildSnapshotForGroup only after its
// collector has validated every observation origin. Aggregation accepts this
// type so an arbitrary Snapshot cannot cross the provenance boundary.
type validatedContribution struct {
	*Snapshot
}

func (e *extractor) partialSnapshot(modules []Module, directives []ModuleDirective, parseErrors []ParseError) *Snapshot {
	return &Snapshot{
		Sites:                       slices.Collect(maps.Values(e.sites)),
		siteConflict:                e.siteConflict,
		Tracking:                    e.tracking,
		trackingKeyBuilds:           e.trackingKeyBuilds,
		typeStructureVisits:         e.typeStructureVisits,
		callDeclarationObservations: e.callDeclarationObservations,
		Modules:                     modules,
		Functions:                   e.functions,
		ImportEdges:                 e.imports,
		CallEdges:                   e.calls,
		ExternalCalls:               e.externalCalls,
		CallsUnresolved:             e.unresolved,
		ImportsOpaque:               e.opaque,
		FnRefs:                      e.refs,
		FunctionEscapes:             e.functionEscapes,

		CallArguments:                  e.callArguments,
		CallArgumentsIncomplete:        e.callArgumentsIncomplete,
		ParameterReferences:            e.parameterReferences,
		ParameterReferencesUnsupported: e.parameterUnsupported,
		ParameterAssignments:           e.parameterAssignments,

		ParameterCalls:              e.parameterCalls,
		ParameterEscapes:            e.parameterEscapes,
		ArgumentFunctions:           e.argumentFunctions,
		ArgumentParameters:          e.argumentParameters,
		ArgumentNone:                e.argumentNone,
		SuspensionSites:             e.suspensionSites,
		Accesses:                    e.accesses,
		TypeRefs:                    e.typeRefs,
		TypeAssertions:              e.typeAssertions,
		AmbientUses:                 e.ambientUses,
		GlobalRefs:                  e.globalRefs,
		Directives:                  directives,
		ParseErrors:                 parseErrors,
		Types:                       e.sortedTypeFacts(),
		Exports:                     e.sortedExports(),
		ModuleExportObservations:    e.moduleExportObservations,
		ExportSites:                 e.exportSites,
		DeclarationSourceCandidates: e.declarationSourceCandidates,
		DeclarationSources:          e.declarationSources,
		DeclarationSourceOutcomes:   e.declarationSourceOutcomes,
		SourceEntries:               e.sourceEntryFacts,
		SourceBindings:              e.sourceBindingFacts,
		Declarations:                e.sortedDeclarations(),
		SourceEndpoints:             append(e.sortedSourceEndpoints(), e.sourceProgramEndpoints...),
		SourceTracking:              e.sourceTracking,
	}
}

func finalizeSnapshot(merged *Snapshot, workspaceRoot string, host compiler.CompilerHost, plan *ordinaryPlan, demand DemandMask, sourceEntries []configuredSourceEntry, configs *configCache, auxiliary *auxiliarySourcePrograms, entryResolutions *sourceEntryResolutions, trackedFS *resolutionInputFS) error {
	if demand.has(DemandSourceRecovery) {
		for _, entry := range sourceEntries {
			merged.SourceEntries = append(merged.SourceEntries, SourceEntryFact{ID: entry.ID, CheckedEntry: entry.CheckedEntry, SourceEntry: entry.SourceEntry, Tsconfig: entry.SourceConfig})
		}
	}
	if merged.siteConflict != "" {
		return fmt.Errorf("inconsistent TypeScript site ownership for %s", merged.siteConflict)
	}
	if merged.trackingConflict != "" {
		return fmt.Errorf("inconsistent TypeScript tracking support for %s", merged.trackingConflict)
	}
	entryResolutions.canonicalize(merged, sourceEntries)
	entryConfigs := make(map[string]string, len(sourceEntries))
	for _, entry := range sourceEntries {
		if entry.ConfigPath != "" {
			entryConfigs[entry.ID] = publicIdentityPath(workspaceRoot, entry.ConfigPath, host.FS().CaseSensitivity())
		}
	}
	for i := range merged.SourceEntries {
		merged.SourceEntries[i].Tsconfig = entryConfigs[merged.SourceEntries[i].ID]
	}
	if err := finalizeSemanticObservations(merged); err != nil {
		return err
	}
	if demand.has(DemandCallDeclarations) {
		finalizeCallDeclarationObservations(merged)
	}
	keepRetainedSemantics(merged)
	for i := range merged.Exports {
		merged.Exports[i].typeSubjects = nil
	}
	merged.callDeclarationObservations = nil
	ordinaryConfigs := make(map[string]bool)
	for _, owner := range plan.programs {
		if owner.group.ConfigPath != "" {
			ordinaryConfigs[owner.group.ConfigPath] = true
		}
	}
	merged.ConfigAdjustments = configs.adjustmentsFor(ordinaryConfigs)
	merged.SourceConfigAdjustments = configs.adjustmentsFor(auxiliary.usedConfigs)
	for i := range merged.SourceConfigAdjustments {
		merged.SourceConfigAdjustments[i].Config = publicIdentityPath(workspaceRoot, merged.SourceConfigAdjustments[i].Config, host.FS().CaseSensitivity())
	}
	merged.capture = trackedFS
	sortSnapshot(merged)
	return nil
}

// Retain ordinary declarations independently from correspondence endpoints.
func keepRetainedSemantics(snap *Snapshot) {
	modules := make(map[string]bool, len(snap.Modules))
	for _, module := range snap.Modules {
		modules[module.Path] = true
	}
	snap.Exports = slices.DeleteFunc(snap.Exports, func(item ExportFact) bool { return !modules[item.File] })
	exportSubjects := make(map[string][]string)
	keep := make(map[string]bool)
	for _, call := range snap.CallDeclarations {
		keep[call.Declaration] = true
	}
	for _, member := range snap.DeclarationMembers {
		keep[member.Declaration] = true
		keep[member.OwnerDeclaration] = true
	}
	sites := make(map[string]bool)
	for _, item := range snap.Exports {
		for _, id := range item.Targets {
			keep[id] = true
		}
		for _, subject := range item.typeSubjects {
			exportSubjects[subject.Declaration] = append(exportSubjects[subject.Declaration], subject.Space)
		}
		for _, id := range item.Via {
			sites[id] = true
		}
	}
	mapKeep := maps.Clone(keep)
	for _, binding := range snap.SourceBindings {
		for _, id := range binding.CheckedDeclarations {
			mapKeep[id] = true
		}
		for _, id := range binding.SourceDeclarations {
			mapKeep[id] = true
		}
	}
	mapTargets := make(map[string][]string)
	for _, links := range [][]DeclarationSourceFact{snap.DeclarationSourceCandidates, snap.DeclarationSources} {
		for _, link := range links {
			mapTargets[link.CheckedDecl] = append(mapTargets[link.CheckedDecl], link.SourceDecl)
		}
	}
	queue := slices.Sorted(maps.Keys(mapKeep))
	for index := 0; index < len(queue); index++ {
		for _, source := range mapTargets[queue[index]] {
			if !mapKeep[source] {
				mapKeep[source] = true
				queue = append(queue, source)
			}
		}
	}
	snap.DeclarationSourceCandidates = slices.DeleteFunc(snap.DeclarationSourceCandidates, func(item DeclarationSourceFact) bool { return !mapKeep[item.CheckedDecl] })
	snap.DeclarationSources = slices.DeleteFunc(snap.DeclarationSources, func(item DeclarationSourceFact) bool { return !mapKeep[item.CheckedDecl] })
	snap.DeclarationSourceOutcomes = slices.DeleteFunc(snap.DeclarationSourceOutcomes, func(item DeclarationSourceOutcomeFact) bool { return !mapKeep[item.CheckedDecl] })
	endpointDomain := make(map[string]bool)
	for _, binding := range snap.SourceBindings {
		for _, id := range append(slices.Clone(binding.CheckedDeclarations), binding.SourceDeclarations...) {
			endpointDomain[id] = true
		}
	}
	for _, links := range [][]DeclarationSourceFact{snap.DeclarationSourceCandidates, snap.DeclarationSources} {
		for _, link := range links {
			endpointDomain[link.CheckedDecl], endpointDomain[link.SourceDecl] = true, true
		}
	}
	for _, outcome := range snap.DeclarationSourceOutcomes {
		endpointDomain[outcome.CheckedDecl] = true
	}
	snap.SourceEndpoints = slices.DeleteFunc(snap.SourceEndpoints, func(item SourceEndpointFact) bool { return !endpointDomain[item.ID] })
	snap.Declarations = slices.DeleteFunc(snap.Declarations, func(item DeclarationFact) bool { return !keep[item.ID] })
	for index := range snap.Declarations {
		item := &snap.Declarations[index]
		item.TypeSubjects = sortedUnique(exportSubjects[item.ID])
		item.Types = slices.DeleteFunc(item.Types, func(value DeclarationType) bool {
			return !slices.Contains(item.TypeSubjects, value.Space)
		})
		item.TypeIncomplete = slices.DeleteFunc(item.TypeIncomplete, func(value DeclarationTypeUncertainty) bool {
			return !slices.Contains(item.TypeSubjects, value.Space)
		})
	}
	snap.ExportSites = slices.DeleteFunc(snap.ExportSites, func(item ExportSiteFact) bool { return !sites[item.ID] })
}

func mergeSnapshot(into *Snapshot, contribution *validatedContribution) error {
	partial := contribution.Snapshot
	if err := mergeOwnedFamilies(into, partial); err != nil {
		return err
	}
	mergeCrossProgramFamilies(into, partial)
	return nil
}

func mergeOwnedFamilies(into, partial *Snapshot) error {
	var err error
	if into.Modules, err = mergeOwned("module", into.Modules, partial.Modules, func(item Module) string { return item.EntityID }); err != nil {
		return err
	}
	if into.Functions, err = mergeOwned("function", into.Functions, partial.Functions, func(item Function) string { return item.EntityID }); err != nil {
		return err
	}
	if into.ImportEdges, err = mergeOwned("import", into.ImportEdges, partial.ImportEdges, func(item ImportEdge) string { return item.EntityID }); err != nil {
		return err
	}
	if into.ImportsOpaque, err = mergeOwned("opaque import", into.ImportsOpaque, partial.ImportsOpaque, func(item ImportOpaque) string { return item.EntityID }); err != nil {
		return err
	}
	if into.CallEdges, err = mergeOwned("call edge", into.CallEdges, partial.CallEdges, func(item CallEdge) string { return item.EntityID }); err != nil {
		return err
	}
	if into.ExternalCalls, err = mergeOwned("external call", into.ExternalCalls, partial.ExternalCalls, func(item ExternalCall) string { return item.EntityID }); err != nil {
		return err
	}
	if into.CallsUnresolved, err = mergeOwned("unresolved call", into.CallsUnresolved, partial.CallsUnresolved, func(item CallUnresolved) string { return item.EntityID }); err != nil {
		return err
	}
	if into.FnRefs, err = mergeOwned("function reference", into.FnRefs, partial.FnRefs, func(item FnRef) string { return item.EntityID }); err != nil {
		return err
	}
	if into.FunctionEscapes, err = mergeOwned("function escape", into.FunctionEscapes, partial.FunctionEscapes, func(item FunctionEscape) string { return item.Site }); err != nil {
		return err
	}
	if into.CallArguments, err = mergeOwned("call argument", into.CallArguments, partial.CallArguments, func(item CallArgument) string {
		return item.Call + "\x00" + strconv.Itoa(item.Position)
	}); err != nil {
		return err
	}
	if into.CallArgumentsIncomplete, err = mergeOwned("incomplete call arguments", into.CallArgumentsIncomplete, partial.CallArgumentsIncomplete, func(item CallArgumentsIncomplete) string {
		return item.Call + "\x00" + item.Reason
	}); err != nil {
		return err
	}
	if into.ParameterReferences, err = mergeOwned("parameter reference", into.ParameterReferences, partial.ParameterReferences, func(item ParameterReference) string { return item.Site }); err != nil {
		return err
	}
	if into.ParameterReferencesUnsupported, err = mergeOwned("unsupported parameter reference", into.ParameterReferencesUnsupported, partial.ParameterReferencesUnsupported, func(item ParameterReferenceUnsupported) string { return item.Site }); err != nil {
		return err
	}
	if into.ParameterAssignments, err = mergeOwned("parameter assignment", into.ParameterAssignments, partial.ParameterAssignments, func(item ParameterAssignment) string {
		return item.Function + "\x00" + strconv.Itoa(item.Position)
	}); err != nil {
		return err
	}
	if into.ParameterCalls, err = mergeOwned("parameter call", into.ParameterCalls, partial.ParameterCalls, func(item ParameterUse) string { return item.Site }); err != nil {
		return err
	}
	if into.ParameterEscapes, err = mergeOwned("parameter escape", into.ParameterEscapes, partial.ParameterEscapes, func(item ParameterUse) string { return item.Site }); err != nil {
		return err
	}
	if into.ArgumentFunctions, err = mergeOwned("argument function", into.ArgumentFunctions, partial.ArgumentFunctions, func(item ArgumentFunction) string {
		return item.Site + "\x00" + strconv.Itoa(item.Index)
	}); err != nil {
		return err
	}
	if into.ArgumentParameters, err = mergeOwned("argument parameter", into.ArgumentParameters, partial.ArgumentParameters, func(item ArgumentParameter) string {
		return item.Site + "\x00" + strconv.Itoa(item.Index)
	}); err != nil {
		return err
	}
	if into.ArgumentNone, err = mergeOwned("absent argument", into.ArgumentNone, partial.ArgumentNone, func(item ArgumentNone) string {
		return item.Site + "\x00" + strconv.Itoa(item.Index)
	}); err != nil {
		return err
	}
	if into.SuspensionSites, err = mergeOwned("suspension site", into.SuspensionSites, partial.SuspensionSites, func(item SuspensionSite) string { return item.EntityID }); err != nil {
		return err
	}
	if into.Accesses, err = mergeOwned("access", into.Accesses, partial.Accesses, func(item Access) string { return item.EntityID }); err != nil {
		return err
	}
	if into.TypeRefs, err = mergeOwned("type reference", into.TypeRefs, partial.TypeRefs, func(item TypeRef) string { return item.EntityID }); err != nil {
		return err
	}
	if into.TypeAssertions, err = mergeOwned("type assertion", into.TypeAssertions, partial.TypeAssertions, func(item TypeAssertion) string { return item.Site }); err != nil {
		return err
	}
	if into.AmbientUses, err = mergeOwned("ambient use", into.AmbientUses, partial.AmbientUses, func(item AmbientUse) string {
		return item.EntityID + "\x00" + item.Source + "\x00" + item.Capability + "\x00" + item.Key
	}); err != nil {
		return err
	}
	if into.GlobalRefs, err = mergeOwned("global reference", into.GlobalRefs, partial.GlobalRefs, func(item GlobalRef) string { return item.EntityID }); err != nil {
		return err
	}
	if into.Directives, err = mergeOwned("directive", into.Directives, partial.Directives, func(item ModuleDirective) string { return item.EntityID }); err != nil {
		return err
	}
	if into.ParseErrors, err = mergeOwned("parse error", into.ParseErrors, partial.ParseErrors, func(item ParseError) string { return item.EntityID }); err != nil {
		return err
	}
	into.callDeclarationObservations = append(into.callDeclarationObservations, partial.callDeclarationObservations...)
	return nil
}

func mergeCrossProgramFamilies(into, partial *Snapshot) {
	if partial.siteConflict != "" {
		into.siteConflict = partial.siteConflict
	}
	siteIndex := make(map[string]SourceSite, len(into.Sites))
	for _, site := range into.Sites {
		siteIndex[site.ID] = site
	}
	for _, site := range partial.Sites {
		if previous, ok := siteIndex[site.ID]; !ok {
			into.Sites = append(into.Sites, site)
			siteIndex[site.ID] = site
		} else if previous != site {
			into.siteConflict = site.ID
		}
	}
	into.typeStructureVisits += partial.typeStructureVisits
	into.trackingKeyBuilds += partial.trackingKeyBuilds
	if into.Tracking == nil {
		into.Tracking = make(map[string]TrackingSupport)
	}
	for id, support := range partial.Tracking {
		if existing, found := into.Tracking[id]; found && !reflect.DeepEqual(existing, support) {
			into.trackingConflict = id
		} else {
			into.Tracking[id] = support
		}
	}
	into.Types = mergeTypes(into.Types, partial.Types)
	into.Declarations = append(into.Declarations, partial.Declarations...)
	into.Exports = append(into.Exports, partial.Exports...)
	into.ModuleExportObservations = append(into.ModuleExportObservations, partial.ModuleExportObservations...)
	into.ExportSites = mergeExportSites(into.ExportSites, partial.ExportSites)
	into.DeclarationSourceCandidates = append(into.DeclarationSourceCandidates, partial.DeclarationSourceCandidates...)
	into.DeclarationSources = append(into.DeclarationSources, partial.DeclarationSources...)
	into.DeclarationSourceOutcomes = append(into.DeclarationSourceOutcomes, partial.DeclarationSourceOutcomes...)
	into.SourceEntries = append(into.SourceEntries, partial.SourceEntries...)
	into.SourceBindings = append(into.SourceBindings, partial.SourceBindings...)
	into.SourceEndpoints = append(into.SourceEndpoints, partial.SourceEndpoints...)
	if into.SourceTracking == nil {
		into.SourceTracking = make(map[string]TrackingSupport)
	}
	for id, support := range partial.SourceTracking {
		if _, exists := into.SourceTracking[id]; !exists {
			into.SourceTracking[id] = support
		}
	}
}

func sortSnapshot(snapshot *Snapshot) {
	slices.SortFunc(snapshot.Sites, func(a, b SourceSite) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(snapshot.Modules, func(a, b Module) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.Functions, func(a, b Function) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.ImportEdges, func(a, b ImportEdge) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.CallEdges, func(a, b CallEdge) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.ExternalCalls, func(a, b ExternalCall) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.CallsUnresolved, func(a, b CallUnresolved) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.ImportsOpaque, func(a, b ImportOpaque) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.FnRefs, func(a, b FnRef) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.CallArguments, func(a, b CallArgument) int {
		return cmp.Or(strings.Compare(a.Call, b.Call), cmp.Compare(a.Position, b.Position))
	})
	slices.SortFunc(snapshot.CallArgumentsIncomplete, func(a, b CallArgumentsIncomplete) int {
		return cmp.Or(strings.Compare(a.Call, b.Call), strings.Compare(a.Reason, b.Reason))
	})
	slices.SortFunc(snapshot.ParameterReferences, func(a, b ParameterReference) int { return strings.Compare(a.Site, b.Site) })
	slices.SortFunc(snapshot.ParameterReferencesUnsupported, func(a, b ParameterReferenceUnsupported) int { return strings.Compare(a.Site, b.Site) })
	slices.SortFunc(snapshot.ParameterAssignments, func(a, b ParameterAssignment) int {
		return cmp.Or(strings.Compare(a.Function, b.Function), cmp.Compare(a.Position, b.Position))
	})
	slices.SortFunc(snapshot.SuspensionSites, func(a, b SuspensionSite) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.Accesses, func(a, b Access) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.TypeRefs, func(a, b TypeRef) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.TypeAssertions, func(a, b TypeAssertion) int { return strings.Compare(a.Site, b.Site) })
	slices.SortFunc(snapshot.AmbientUses, func(a, b AmbientUse) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.GlobalRefs, func(a, b GlobalRef) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.Directives, func(a, b ModuleDirective) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.ParseErrors, func(a, b ParseError) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.Types, func(a, b TypeFact) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(snapshot.Declarations, func(a, b DeclarationFact) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(snapshot.Exports, func(a, b ExportFact) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(snapshot.ModuleExportsIncomplete, func(a, b ModuleExportsIncompleteFact) int {
		return strings.Compare(a.File+"\x00"+a.Reason, b.File+"\x00"+b.Reason)
	})
	sortCallbackBindings(snapshot)
}

func mergeOwned[T any](family string, existing []T, incoming []T, key func(T) string) ([]T, error) {
	if len(incoming) == 0 {
		return existing, nil
	}
	index := make(map[string]int, len(existing)+len(incoming))
	for i, item := range existing {
		index[key(item)] = i
	}
	for _, item := range incoming {
		id := key(item)
		if i, ok := index[id]; ok {
			if !reflect.DeepEqual(existing[i], item) {
				return nil, fmt.Errorf("inconsistent owner %s contribution for %s", family, id)
			}
			continue
		}
		index[id] = len(existing)
		existing = append(existing, item)
	}
	return existing, nil
}

func mergeExportSites(existing, incoming []ExportSiteFact) []ExportSiteFact {
	if len(incoming) == 0 {
		return existing
	}
	seen := make(map[string]struct{}, len(existing))
	for _, item := range existing {
		seen[item.ID] = struct{}{}
	}
	for _, item := range incoming {
		if _, ok := seen[item.ID]; ok {
			continue
		}
		existing = append(existing, item)
		seen[item.ID] = struct{}{}
	}
	return existing
}
