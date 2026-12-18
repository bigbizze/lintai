package lintaiapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/bigbizze/lintai/internal/tsgo/internal/ast"
	"github.com/bigbizze/lintai/internal/tsgo/internal/bundled"
	"github.com/bigbizze/lintai/internal/tsgo/internal/checker"
	"github.com/bigbizze/lintai/internal/tsgo/internal/compiler"
	"github.com/bigbizze/lintai/internal/tsgo/internal/module"
	"github.com/bigbizze/lintai/internal/tsgo/internal/tspath"
	"github.com/bigbizze/lintai/internal/tsgo/internal/vfs/osvfs"
)

type extractor struct {
	sites                       map[string]SourceSite
	siteConflict                string
	tracking                    map[string]TrackingSupport
	trackingKeyBuilds           int
	trackingConflict            string
	sourceFileDigests           map[*ast.SourceFile]string
	sourceFilePaths             map[*ast.SourceFile]*sourceFilePath
	callDeclarationObservations []callDeclarationObservation
	workspaceRoot               string
	realWorkspaceRoot           string
	unresolvedBases             map[*checker.Type]bool
	host                        compiler.CompilerHost
	program                     *compiler.Program
	resolver                    module.Resolver
	checker                     *checker.Checker
	filesByPath                 map[string]*ast.SourceFile
	functionNodes               map[*ast.Node]*functionDescriptor
	functionKeys                map[string]*functionDescriptor
	functionSyms                map[*ast.Symbol]*functionDescriptor
	instanceOwners              map[*ast.Node]*functionState
	functions                   []Function
	declarations                map[string]*DeclarationFact
	exports                     map[string]*ExportFact
	moduleExportObservations    []ModuleExportObservation
	exportSites                 []ExportSiteFact
	declarationSourceCandidates []DeclarationSourceFact
	declarationSources          []DeclarationSourceFact
	declarationSourceOutcomes   []DeclarationSourceOutcomeFact
	sourceEntryFacts            []SourceEntryFact
	sourceBindingFacts          []SourceBindingFact
	sourceEndpoints             map[string]*DeclarationFact
	sourceDeclarationNodes      map[string]*ast.Node
	sourceTracking              map[string]TrackingSupport
	sourceProgramEndpoints      []SourceEndpointFact
	imports                     []ImportEdge
	calls                       []CallEdge
	externalCalls               []ExternalCall
	unresolved                  []CallUnresolved
	opaque                      []ImportOpaque
	refs                        []FnRef
	functionEscapes             []FunctionEscape
	callArguments               []CallArgument
	callArgumentsIncomplete     []CallArgumentsIncomplete
	parameterReferences         []ParameterReference
	parameterUnsupported        []ParameterReferenceUnsupported
	parameterAssignments        []ParameterAssignment
	parameterCalls              []ParameterUse
	parameterEscapes            []ParameterUse
	argumentFunctions           []ArgumentFunction
	argumentParameters          []ArgumentParameter
	argumentNone                []ArgumentNone
	parameters                  *parameterIndex
	suspensionSites             []SuspensionSite
	accesses                    []Access
	typeRefs                    []TypeRef
	typeAssertions              []TypeAssertion
	typeAssertionKeys           map[string]struct{}
	ambientUses                 []AmbientUse
	globalRefs                  []GlobalRef
	ambient                     *ambientIndex
	ambientMembers              map[*ast.Symbol][]*AmbientMatcher
	ambientDone                 map[*ast.Node]struct{}
	globalSyms                  map[string]*ast.Symbol
	typeFacts                   map[string]*TypeFact
	typeIDs                     map[*checker.Type]string
	typeKeys                    map[typeKeyAt]typeKeyResult
	typeFactSeen                map[*checker.Type]struct{}
	typeStructureVisits         int
	typeShapes                  map[*checker.Type]*typeShape
	typeTruncated               map[*checker.Type]struct{}
	timing                      *extractTiming
	sourceEntries               []configuredSourceEntry
	declarationNodes            map[string]*ast.Node
	mapAttempted                map[string]struct{}
	declarationMaps             *declarationMapCache
	moduleExportIndex           map[*ast.SourceFile]map[string]*ast.Symbol
	semanticBindingCache        *semanticBindingCache
	demand                      DemandMask
	shared                      *SharedExtractionState
	programState                ProgramExtractionState
	originError                 error
}

// SharedExtractionState holds per-snapshot state shared across ordinary and
// auxiliary extractors.
type SharedExtractionState struct {
	sourceDigests    map[string]string
	extraction       *snapshotExtraction
	trackingCache    map[string]TrackingSupport
	trackingPrevious map[string]TrackingSupport
}

func (s *SharedExtractionState) withFile(file string, extract func()) {
	if s == nil {
		extract()
		return
	}
	s.extraction.withFile(file, extract)
}

// ProgramExtractionState holds state owned by one ordinary program and is never
// passed to auxiliary extractors.
type ProgramExtractionState struct {
	plan   *ordinaryPlan
	owner  *ordinaryProgram
	visits *semanticOperationVisits
}

type fileWalkState struct {
	functionRefs     bool
	ambientFile      *ambientFileState
	pendingArguments map[*ast.Node]argumentSlot
}

// Optional, per-extraction instrumentation used to verify that expensive
// traversal entry points are actually skipped for a given demand.
type semanticOperationVisits struct {
	walkFacts, matchFnRef, semanticExports, callDeclarations, assertionTypes int
	parameterIndex, argumentBindings                                         int

	parameterBindings, declarationInitializers int
}

// snapshotExtraction belongs to one BuildSnapshot call, so concurrent
// extractions cannot overwrite each other's panic context.
type snapshotExtraction struct {
	file string
}

func (s *snapshotExtraction) withFile(file string, extract func()) {
	if s == nil {
		extract()
		return
	}
	previous := s.file
	s.file = file
	extract()
	// Leave the current file in place when extract panics, for the recovery
	// boundary to report. Restore it on a normal return, including nesting.
	s.file = previous
}

type observationOrigin struct {
	rootFile string
	context  *ordinaryProgram
}

func (e *extractor) validateOrigin(origin observationOrigin, family string, direct *ast.Node) bool {
	var expected *ordinaryProgram
	if e.programState.plan != nil {
		expected = e.programState.plan.owners[origin.rootFile]
	}
	valid := origin.context != nil && expected == origin.context && e.programState.owner == origin.context && origin.context.prepared.program == e.program
	if valid && direct != nil {
		file := ast.GetSourceFileOfNode(direct)
		if valid = file != nil; valid {
			name, root := file.FileName(), tspath.RootedFilePathFromAbsolute(origin.rootFile)
			valid = name == root || e.program.PathKeyForFileName(name) == e.program.PathKeyForFileName(root)
		}
	}
	if !valid && e.originError == nil {
		e.originError = fmt.Errorf("invalid %s origin: root %s, actual context %p, expected context %p", family, origin.rootFile, origin.context, expected)
	}
	return valid
}

// extractTiming records where extraction spends its time. BuildSnapshot
// prints it to stderr when LINTAI_EXTRACT_TIMING=1.
type extractTiming struct {
	programs          int
	auxiliaryPrograms int
	config            time.Duration
	program           time.Duration
	auxiliaryProgram  time.Duration
	walk              time.Duration
	// types is the part of walk that builds type facts.
	types time.Duration
}

// ErrExtractionPanic identifies an unexpected panic during snapshot extraction.
var ErrExtractionPanic = errors.New("TypeScript extraction panic")

// BuildSnapshot performs one compiler extraction and returns detached evidence
// for the inputs it observed. The producer validates that evidence before reuse.
func BuildSnapshot(ctx context.Context, req BuildSnapshotRequest) (*Snapshot, error) {
	snapshot, err := runSnapshotAttempt(func(extraction *snapshotExtraction) (*Snapshot, error) {
		return buildSnapshotAttempt(ctx, req, extraction, nil)
	})
	if err != nil {
		return nil, err
	}
	if snapshot.capture.captureErr != nil {
		return nil, snapshot.capture.captureErr
	}
	for file, digest := range snapshot.SourceDigests {
		if digest == "" {
			return nil, fmt.Errorf("conflicting TypeScript source identities for %q", file)
		}
	}
	root, err := normalizeAbsPath(req.WorkspaceRoot)
	if err != nil {
		return nil, err
	}
	names := slices.Collect(maps.Keys(snapshot.SourceDigests))
	for _, module := range snapshot.Modules {
		names = append(names, module.Path)
	}
	if snapshot.Documents, err = snapshot.capture.documents(root, names); err != nil {
		return nil, err
	}
	snapshot.CompilerInputs = snapshot.capture.observations()
	snapshot.capture = nil
	return snapshot, nil
}

func runSnapshotAttempt(attempt func(*snapshotExtraction) (*Snapshot, error)) (snapshot *Snapshot, err error) {
	extraction := &snapshotExtraction{}
	defer func() {
		if value := recover(); value != nil {
			snapshot = nil
			if extraction.file != "" {
				err = fmt.Errorf("%w in %q: %v", ErrExtractionPanic, extraction.file, value)
			} else {
				err = fmt.Errorf("%w: %v", ErrExtractionPanic, value)
			}
		}
	}()
	return attempt(extraction)
}

func buildSnapshotAttempt(ctx context.Context, req BuildSnapshotRequest, extraction *snapshotExtraction, visits *semanticOperationVisits) (*Snapshot, error) {
	started := time.Now()
	timing := &extractTiming{}
	workspaceRoot, err := normalizeAbsPath(req.WorkspaceRoot)
	if err != nil {
		return nil, err
	}
	files, err := normalizeFiles(req.Files)
	if err != nil {
		return nil, err
	}
	trackedFS := trackResolutionInputs(osvfs.FS())
	host := compiler.NewCompilerHost(
		bundled.WrapFS(trackedFS),
		bundled.LibPath(),
		nil,
		nil,
		nil,
	)
	if len(files) == 0 {
		if req.SourceLinks == "" {
			return &Snapshot{capture: trackedFS}, nil
		}
	}
	sourceEntries, err := readSourceLinks(workspaceRoot, req.SourceLinks, host.FS())
	if err != nil {
		return nil, err
	}
	configs := newConfigCache(host)
	auxiliary := newAuxiliarySourcePrograms(ctx, host, workspaceRoot, configs, timing)
	defer auxiliary.close()
	entryResolutions := newSourceEntryResolutions()
	configStarted := time.Now()
	exactFiles, err := normalizeFiles(req.ExactFiles)
	if err != nil {
		return nil, err
	}
	membership := req.RequestedRelations == nil || slices.Contains(req.RequestedRelations, "module_config")
	plan, err := planOrdinary(ctx, host, workspaceRoot, files, exactFiles, req.TsconfigFiles, membership, configs, timing)
	if err != nil {
		return nil, err
	}
	timing.config = time.Since(configStarted)
	merged := &Snapshot{CompilerFiles: plan.compilerFiles(workspaceRoot, host)}
	for _, owner := range plan.programs {
		if owner.group.ConfigPath == "" {
			merged.ContextPaths = append(merged.ContextPaths, "synthetic")
		} else {
			merged.ContextPaths = append(merged.ContextPaths, owner.group.ConfigPath)
		}
	}
	slices.Sort(merged.ContextPaths)
	merged.ContextPaths = slices.Compact(merged.ContextPaths)
	for _, entry := range sourceEntries {
		host.FS().FileExists(tspath.RootedFilePathFromAbsolute(entry.CheckedPath))
		host.FS().FileExists(tspath.RootedFilePathFromAbsolute(entry.SourcePath))
	}
	demand := demandForRelations(req.RequestedRelations)
	merged.SourceDigests = make(map[string]string)
	merged.trackingCache = req.trackingCache
	shared := &SharedExtractionState{
		sourceDigests:    merged.SourceDigests,
		extraction:       extraction,
		trackingCache:    req.trackingCache,
		trackingPrevious: req.trackingPrevious,
	}
	for _, owner := range plan.programs {
		programState := ProgramExtractionState{
			plan:   plan,
			owner:  owner,
			visits: visits,
		}
		partial, err := buildSnapshotForGroup(ctx, host, workspaceRoot, files, owner.group, owner.prepared, req.AmbientMatchers, sourceEntries, configs, auxiliary, entryResolutions, timing, demand, shared, programState)
		if err != nil {
			return nil, err
		}
		if err := mergeSnapshot(merged, partial); err != nil {
			return nil, err
		}
	}
	if err := finalizeSnapshot(merged, workspaceRoot, host, plan, demand, sourceEntries, configs, auxiliary, entryResolutions, trackedFS); err != nil {
		return nil, err
	}
	if os.Getenv("LINTAI_EXTRACT_TIMING") == "1" {
		fmt.Fprintf(os.Stderr, "lintai: extract files=%d programs=%d auxiliary_programs=%d config_ms=%d program_ms=%d auxiliary_program_ms=%d walk_ms=%d types_ms=%d type_entities=%d declarations=%d exports=%d total_ms=%d\n",
			len(files), timing.programs, timing.auxiliaryPrograms, timing.config.Milliseconds(), timing.program.Milliseconds(), timing.auxiliaryProgram.Milliseconds(), timing.walk.Milliseconds(), timing.types.Milliseconds(), len(merged.Types), len(merged.Declarations), len(merged.Exports), time.Since(started).Milliseconds())
	}
	return merged, nil
}

func buildSnapshotForGroup(ctx context.Context, host compiler.CompilerHost, workspaceRoot string, requestedFiles []string, group configGroup, prepared groupProgram, ambientMatchers []AmbientMatcher, sourceEntries []configuredSourceEntry, configs *configCache, auxiliary *auxiliarySourcePrograms, resolutions *sourceEntryResolutions, timing *extractTiming, demand DemandMask, shared *SharedExtractionState, programState ProgramExtractionState) (*validatedContribution, error) {
	program, resolver := prepared.program, prepared.resolver
	checkerStarted := time.Now()
	typeChecker, done := program.GetTypeChecker(ctx)
	defer done()
	timing.program += time.Since(checkerStarted)
	walkStarted := time.Now()
	defer func() { timing.walk += time.Since(walkStarted) }()

	ex := &extractor{
		workspaceRoot:  workspaceRoot,
		host:           host,
		program:        program,
		resolver:       resolver,
		checker:        typeChecker,
		filesByPath:    make(map[string]*ast.SourceFile, len(requestedFiles)),
		functionNodes:  make(map[*ast.Node]*functionDescriptor),
		functionKeys:   make(map[string]*functionDescriptor),
		functionSyms:   make(map[*ast.Symbol]*functionDescriptor),
		declarations:   make(map[string]*DeclarationFact),
		exports:        make(map[string]*ExportFact),
		ambientDone:    make(map[*ast.Node]struct{}),
		globalSyms:     make(map[string]*ast.Symbol),
		typeFacts:      make(map[string]*TypeFact),
		typeIDs:        make(map[*checker.Type]string),
		typeKeys:       make(map[typeKeyAt]typeKeyResult),
		typeFactSeen:   make(map[*checker.Type]struct{}),
		typeShapes:     make(map[*checker.Type]*typeShape),
		typeTruncated:  make(map[*checker.Type]struct{}),
		timing:         timing,
		sourceEntries:  sourceEntries,
		instanceOwners: make(map[*ast.Node]*functionState),
		demand:         demand,
		shared:         shared,
		programState:   programState,
	}
	if ex.demand.has(DemandAmbient) {
		ex.ambient = newAmbientIndex(ambientMatchers)
	}
	for _, file := range requestedFiles {
		if sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(file)); sourceFile != nil {
			ex.filesByPath[file] = sourceFile
		}
	}

	modules := make([]Module, 0, len(group.PrimaryFiles))
	directives := make([]ModuleDirective, 0)
	parseErrors := make([]ParseError, 0)
	for _, file := range group.PrimaryFiles {
		sourceFile := ex.filesByPath[file]
		if sourceFile == nil {
			continue
		}
		var canceled error
		ex.shared.withFile(file, func() {
			if canceled = ctx.Err(); canceled != nil {
				return
			}
			if !ex.validateOrigin(observationOrigin{rootFile: file, context: ex.programState.owner}, "module", sourceFile.AsNode()) {
				return
			}
			relative := ex.relativePath(file)
			ex.trackModule(moduleID(relative), relative)
			modules = append(modules, Module{
				EntityID:    moduleID(relative),
				SemanticKey: moduleID(relative),
				Path:        relative,
				Range:       ex.moduleRange(sourceFile),
			})
			directives = append(directives, ex.moduleDirectives(sourceFile, relative)...)
			if parseError, ok := ex.moduleParseError(sourceFile, relative); ok {
				parseErrors = append(parseErrors, parseError)
			}
		})
		if canceled != nil {
			return nil, canceled
		}
	}

	if ex.demand.has(DemandFunctions) {
		for _, file := range requestedFiles {
			sourceFile := ex.filesByPath[file]
			if sourceFile == nil {
				continue
			}
			if ex.programState.plan != nil && ex.programState.plan.owners[file] != nil {
				ex.shared.withFile(file, func() {
					ex.indexFunctions(sourceFile.AsNode())
				})
			}
		}
	}
	if ex.demand.has(DemandFunctions) || ex.demand.has(DemandSignatures) {
		if ex.demand.needsParameterIndex() {
			ex.parameters = newParameterIndex()
		}
		for _, file := range group.PrimaryFiles {
			if sourceFile := ex.filesByPath[file]; sourceFile != nil {
				ex.shared.withFile(file, func() {
					if ex.parameters != nil && ex.programState.visits != nil {
						ex.programState.visits.parameterIndex++
					}
					ex.walkFunctions(sourceFile.AsNode(), nil, observationOrigin{rootFile: file, context: ex.programState.owner})
				})
			}
		}
		if ex.demand.has(DemandParameterBindings) {
			ex.emitParameterAssignments()
		}
	}
	if ex.demand.needsWalkFacts() {
		for _, file := range group.PrimaryFiles {
			sourceFile := ex.filesByPath[file]
			if sourceFile == nil {
				continue
			}
			ex.shared.withFile(file, func() {
				// Declaration files contain no runtime function values.
				fileState := &fileWalkState{
					functionRefs: ex.demand.has(DemandFunctionRefs) && !sourceFile.IsDeclarationFile,
				}
				if ex.demand.has(DemandAmbient) {
					fileState.ambientFile = ex.newAmbientFileState(sourceFile)
				}
				ex.walkFacts(sourceFile.AsNode(), nil, observationOrigin{rootFile: file, context: ex.programState.owner}, fileState)
			})
		}
	}
	if ex.demand.has(DemandExports) {
		for _, file := range group.PrimaryFiles {
			if sourceFile := ex.filesByPath[file]; sourceFile != nil {
				ex.shared.withFile(file, func() {
					ex.collectSemanticExports(sourceFile, observationOrigin{rootFile: file, context: ex.programState.owner})
				})
			}
		}
	}
	if ex.originError != nil {
		return nil, ex.originError
	}
	if len(sourceEntries) > 0 && ex.demand.has(DemandSourceRecovery) {
		if err := ex.applyConfiguredSourceEntries(sourceEntries, auxiliary, resolutions); err != nil {
			return nil, err
		}
	}
	if ex.demand.has(DemandSourceRecovery) {
		ex.recoverRetainedDeclarationMaps()
	}

	partial := ex.partialSnapshot(modules, directives, parseErrors)
	sortSnapshot(partial)
	return &validatedContribution{Snapshot: partial}, nil
}
