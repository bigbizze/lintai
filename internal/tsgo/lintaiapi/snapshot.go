package lintaiapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bigbizze/lintai/internal/tsgo/internal/ast"
	"github.com/bigbizze/lintai/internal/tsgo/internal/bundled"
	"github.com/bigbizze/lintai/internal/tsgo/internal/checker"
	"github.com/bigbizze/lintai/internal/tsgo/internal/compiler"
	"github.com/bigbizze/lintai/internal/tsgo/internal/core"
	"github.com/bigbizze/lintai/internal/tsgo/internal/module"
	"github.com/bigbizze/lintai/internal/tsgo/internal/scanner"
	"github.com/bigbizze/lintai/internal/tsgo/internal/tsoptions"
	"github.com/bigbizze/lintai/internal/tsgo/internal/tspath"
	"github.com/bigbizze/lintai/internal/tsgo/internal/vfs/osvfs"
)

const (
	ImportFormStatic       = "static"
	ImportFormReexport     = "reexport"
	ImportFormDynamic      = "dynamic"
	ImportFormRequire      = "require"
	ImportFormImportEquals = "import_equals"
	ImportFormImportType   = "import_type"
)

type BuildSnapshotRequest struct {
	WorkspaceRoot   string
	Files           []string
	ExactFiles      []string
	SourceLinks     string
	AmbientMatchers []AmbientMatcher
	// RequestedRelations is the producer's local predicate demand. Nil requests
	// the full snapshot used by the direct extraction API.
	RequestedRelations []string
	// TsconfigFiles limits the modules to the files that tsc compiles. A
	// file under a tsconfig.json is a module only when the program of that
	// tsconfig contains it, as a root file or as an imported file. When it
	// is false, every file in Files is a module, and a file that its
	// tsconfig does not contain is analyzed with a synthetic tsconfig.
	// Files with no tsconfig.json are always analyzed with the synthetic
	// tsconfig.
	TsconfigFiles    bool
	trackingCache    map[string]TrackingSupport
	trackingPrevious map[string]TrackingSupport
}

type SourceLocation struct {
	File        string
	StartLine   int
	StartColumn int
	EndLine     int
	EndColumn   int
}

type Module struct {
	EntityID    string
	SemanticKey string
	Path        string
	Range       SourceLocation
}

type Function struct {
	EntityID         string
	SemanticKey      string
	Name             string
	Kind             string
	FilePath         string
	ContainerName    string
	IsExported       bool
	IsAsync          bool
	Signature        *FunctionSignatureObservation
	SignatureOmitted bool
	Range            SourceLocation
}

type SuspensionSite struct {
	EntityID, SemanticKey, FilePath, Kind  string
	FunctionSemanticKey, UnsupportedReason string
	AtModule                               bool
	Range                                  SourceLocation
}

type Access struct {
	EntityID, SemanticKey, FilePath        string
	AccessPath                             string
	FunctionSemanticKey, UnsupportedReason string
	Range                                  SourceLocation
}

// FunctionEscape is direct evidence about a function-valued argument.
type FunctionEscape struct {
	Site, Target string
	Unknown      bool
}

// CallArgument is one argument of a call site at a known position.
type CallArgument struct {
	Call     string
	Position int
	Site     string
}

type CallArgumentsIncomplete struct{ Call, Reason string }

// ParameterReference is an argument identifier bound to a parameter.
type ParameterReference struct {
	Site     string
	Function string
	Position int
}

type ParameterReferenceUnsupported struct{ Site, Reason string }

type ParameterAssignment struct {
	Function string
	Position int
}

// FunctionOwner is the lexical owner of the creation of a collected function.
type FunctionOwner struct {
	Function, Owner, UnsupportedReason string
}

type FunctionSignatureObservation struct {
	ParameterTypes []string
	ParameterMarks []string
	ReturnType     string
	Complete       bool
}

type DeclarationFact struct {
	ID               string
	Name             string
	Kind             string
	OriginKind       string
	Origin           string
	Types            []DeclarationType
	TypeObservations [][]DeclarationType
	TypesComplete    bool
	Function         string
	Incomplete       []string // metadata uncertainty
	TypeSubjects     []string
	TypeIncomplete   []DeclarationTypeUncertainty
	Location         SourceLocation

	// Initializer is the collected function of a direct variable initializer.
	Initializer           string
	InitializerIncomplete string
}

// SourceEndpointFact is metadata in the separate correspondence domain.
type SourceEndpointFact struct {
	ID, Name, Kind, OriginKind, Origin string
	Incomplete                         []string
	Location                           SourceLocation
}

type DeclarationTypeUncertainty struct{ Space, Reason string }

type DeclarationType struct {
	Space string
	Type  string
}

type declarationTypeSubject struct{ Declaration, Space string }

type ExportFact struct {
	ID         string
	File       string
	Name       string
	Space      string
	Targets    []string
	Via        []string
	Reexports  []ExportReexportFact
	Incomplete []string
	Location   SourceLocation
	// A type-only export of a value uses type-space export identity but
	// requests the target's value-space type. Preserve that pairing until the
	// retained exports are known.
	typeSubjects []declarationTypeSubject
}

type ExportReexportFact struct {
	Site       string
	Module     string
	SourceName string
	Space      string
}

type ModuleExportObservation struct {
	File    string
	Reasons []string
}

type ModuleExportsIncompleteFact struct {
	File   string
	Reason string
}

type DeclarationSourceFact struct {
	CheckedDecl string
	SourceDecl  string
	Method      string
}

type DeclarationSourceOutcomeFact struct {
	CheckedDecl string
	Outcome     string
}

type SourceEntryFact struct {
	ID           string
	CheckedEntry string
	SourceEntry  string
	Tsconfig     string
	Applied      bool
	Incomplete   []string
}

type SourceBindingFact struct {
	ID                  string
	Entry               string
	CheckedFile         string
	Name                string
	Space               string
	SourceFile          string
	SourceFiles         []string
	CheckedDeclarations []string
	SourceDeclarations  []string
	CheckedComplete     bool
	CheckedObservations [][]string
	SourceComplete      bool
	SourceObservations  [][]string
	Incomplete          []string
}

type ExportSiteFact struct {
	ID       string
	Location SourceLocation
}

type ImportedSymbol struct {
	Name       string
	Kind       string
	IsTypeOnly bool
}

type AmbientImportOrigin struct {
	OriginKind string
	Origin     string
}

type ImportEdge struct {
	EntityID           string
	SemanticKey        string
	Specifier          string
	FromPath           string
	ToPath             string
	Form               string
	Internal           bool
	Unresolved         bool
	Package            string
	AmbientModule      string
	AmbientOrigins     []AmbientImportOrigin
	ImportedSymbols    []ImportedSymbol
	HasDefaultImport   bool
	HasNamespaceImport bool
	HasNamedImports    bool
	IsTypeOnly         bool
	// Retained is set on an import or re-export declaration that is not
	// type-only and whose bindings are all type-only, as in
	// import { type X } from "m" or export { type X } from "m", when
	// verbatimModuleSyntax is on. tsc then emits import {} from "m" or
	// export {} from "m", so the module still loads at runtime.
	Retained bool
	Range    SourceLocation
}

// CallEdge is a call from a collected function, or from module scope when
// FromModule is set, to a collected function. For a module-scope call,
// FromSemanticKey is the workspace-relative path of the module.
type CallEdge struct {
	EntityID        string
	SemanticKey     string
	FromSemanticKey string
	FromModule      bool
	ToSemanticKey   string
	FromName        string
	ToName          string
	FromPath        string
	ToPath          string
	Range           SourceLocation
}

// ExternalCall is a call whose resolved declaration is in a declaration file
// or outside the workspace: the default library, a package or a .d.ts file.
type ExternalCall struct {
	EntityID        string
	SemanticKey     string
	FromSemanticKey string
	FromModule      bool
	FromPath        string
	Module          string
	OriginKind      string
	Name            string
	Range           SourceLocation
}

// CallUnresolved is a call or new expression without a retained function
// target or an external declaration, for example a call through a callback
// parameter or to a function in a filtered-out file.
type CallUnresolved struct {
	EntityID        string
	SemanticKey     string
	FromSemanticKey string
	FromModule      bool
	FromPath        string
	Range           SourceLocation
}

// ImportOpaque is an import() or require() whose specifier is not a string
// literal. It has no ImportEdge.
type ImportOpaque struct {
	EntityID    string
	SemanticKey string
	FromPath    string
	Range       SourceLocation
}

// FnRef is a reference to a collected function as a value, outside the
// callee position of a call.
type FnRef struct {
	EntityID        string
	SemanticKey     string
	FromSemanticKey string
	FromModule      bool
	FromPath        string
	ToSemanticKey   string
	ToPath          string
	Range           SourceLocation
}

type ModuleDirective struct {
	EntityID    string
	SemanticKey string
	FilePath    string
	Text        string
	Range       SourceLocation
}

type ParseError struct {
	EntityID    string
	SemanticKey string
	FilePath    string
	Message     string
	Range       SourceLocation
}

type TypeRef struct {
	EntityID    string
	SemanticKey string
	Name        string
	FilePath    string
	TargetPath  string
	Range       SourceLocation
}

// TypeAssertion is one assertion expression in a primary file.
type TypeAssertion struct {
	EntityID    string
	SemanticKey string
	FilePath    string
	Form        string
	Const       bool
	// Target and Source are type IDs, or "" when the type is not known.
	Target     string
	Source     string
	Incomplete []TypeAssertionUncertainty
	// Operand is the site ID of the assertion that is the operand, or "".
	Operand string
	Range   SourceLocation
}

type TypeAssertionUncertainty struct{ Part, Reason string }

type Snapshot struct {
	// SourceDigests identifies the decoded compiler text from which locations were computed.
	SourceDigests map[string]string
	// Documents maps a name in SourceDigests or Modules to the resolved path
	// of the file its text was read from, when that path differs.
	Documents                 map[string]string
	Sites                     []SourceSite
	siteConflict              string
	Tracking                  map[string]TrackingSupport
	Modules                   []Module
	Functions                 []Function
	ImportEdges               []ImportEdge
	CallEdges                 []CallEdge
	ExternalCalls             []ExternalCall
	CallsUnresolved           []CallUnresolved
	CallDeclarations          []CallDeclarationFact
	DeclarationMembers        []DeclarationMemberFact
	CallDeclarationIncomplete []CallDeclarationIncompleteFact
	ImportsOpaque             []ImportOpaque
	FnRefs                    []FnRef
	SuspensionSites           []SuspensionSite
	Accesses                  []Access
	TypeRefs                  []TypeRef
	TypeAssertions            []TypeAssertion
	AmbientUses               []AmbientUse
	GlobalRefs                []GlobalRef
	FunctionEscapes           []FunctionEscape

	CallArguments                  []CallArgument
	CallArgumentsIncomplete        []CallArgumentsIncomplete
	ParameterReferences            []ParameterReference
	ParameterReferencesUnsupported []ParameterReferenceUnsupported
	ParameterAssignments           []ParameterAssignment
	FunctionOwners                 []FunctionOwner

	FunctionEnclosures []FunctionEnclosure
	ParameterCalls     []ParameterUse
	ParameterEscapes   []ParameterUse
	ArgumentFunctions  []ArgumentFunction
	ArgumentParameters []ArgumentParameter
	ArgumentNone       []ArgumentNone
	// Raw per-program evidence, compared before public facts are flattened.
	callDeclarationObservations []callDeclarationObservation
	Directives                  []ModuleDirective
	ParseErrors                 []ParseError
	// Types are the type entities that function signatures, exported
	// declaration types and type assertions refer to, sorted by ID.
	Types                       []TypeFact
	Declarations                []DeclarationFact
	Exports                     []ExportFact
	ModuleExportObservations    []ModuleExportObservation
	ModuleExportsIncomplete     []ModuleExportsIncompleteFact
	ExportSites                 []ExportSiteFact
	DeclarationSourceCandidates []DeclarationSourceFact
	DeclarationSources          []DeclarationSourceFact
	DeclarationSourceOutcomes   []DeclarationSourceOutcomeFact
	SourceEntries               []SourceEntryFact
	SourceBindings              []SourceBindingFact
	SourceEndpoints             []SourceEndpointFact
	SourceTracking              map[string]TrackingSupport
	// ConfigAdjustments are the compiler options that lintai changed because
	// TypeScript 7 rejects them, sorted by config path and option.
	ConfigAdjustments       []ConfigAdjustment
	SourceConfigAdjustments []ConfigAdjustment
	ContextPaths            []string
	CompilerFiles           []CompilerFile
	// CompilerInputs is detached evidence for compiler-input validation.
	CompilerInputs      []CompilerObservation
	capture             *resolutionInputFS
	typeStructureVisits int
	trackingKeyBuilds   int
	trackingConflict    string
	trackingCache       map[string]TrackingSupport
}

// validatedContribution is produced by buildSnapshotForGroup only after its
// collector has validated every observation origin. Aggregation accepts this
// type so an arbitrary Snapshot cannot cross the provenance boundary.
type validatedContribution struct {
	*Snapshot
}

type configGroup struct {
	ConfigPath   string
	Config       *tsoptions.ParsedCommandLine
	PrimaryFiles []string
}

type groupProgram struct {
	program  *compiler.Program
	resolver module.Resolver
}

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
	host                        compiler.CompilerHost
	program                     *compiler.Program
	resolver                    module.Resolver
	checker                     *checker.Checker
	primaryFiles                map[string]struct{}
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
	functionOwners              []FunctionOwner
	functionEnclosures          []FunctionEnclosure
	parameterCalls              []ParameterUse
	parameterEscapes            []ParameterUse
	argumentFunctions           []ArgumentFunction
	argumentCandidates          []ArgumentFunction
	argumentParameters          []ArgumentParameter
	argumentNone                []ArgumentNone
	parameterScans              map[*ast.Node]*parameterScan
	suspensionSites             []SuspensionSite
	accesses                    []Access
	typeRefs                    []TypeRef
	typeAssertions              []TypeAssertion
	typeAssertionKeys           map[string]struct{}
	ambientUses                 []AmbientUse
	globalRefs                  []GlobalRef
	ambient                     *ambientIndex
	ambientFile                 *ambientFileState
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
	operations                  semanticOperations
	plan                        *ordinaryPlan
	owner                       *ordinaryProgram
	originError                 error
}

// semanticOperations are private collection families, derived from relation
// demand; they are not user-facing configuration.
type semanticOperations struct {
	sourceDigests    map[string]string
	extraction       *snapshotExtraction
	functions        bool
	imports          bool
	calls            bool
	callDeclarations bool
	functionRefs     bool
	typeRefs         bool
	accesses         bool
	ambient          bool
	suspensions      bool
	exports          bool
	signatures       bool
	declarationTypes bool
	typeStructure    bool
	sourceRecovery   bool

	// arguments registers argument sites; parameterBindings resolves
	// argument identifiers and parameter assignments with the checker.
	arguments               bool
	parameterBindings       bool
	functionOwners          bool
	declarationInitializers bool

	assertions       bool
	assertionTypes   bool
	trackingCache    map[string]TrackingSupport
	trackingPrevious map[string]TrackingSupport
	moduleFiles      map[string]bool
	plan             *ordinaryPlan
	owner            *ordinaryProgram
	visits           *semanticOperationVisits

	// Callback binding families: enclosure rows, parameter calls and
	// transfers, absent and forwarded arguments, and function arguments.
	enclosures, parameterUses, argumentBindings, argumentFunctions bool
}

// Optional, per-extraction instrumentation used to verify that expensive
// traversal entry points are actually skipped for a given demand.
type semanticOperationVisits struct {
	walkFacts, matchFnRef, semanticExports, callDeclarations, assertionTypes int
	parameterScans, argumentBindings                                         int

	parameterBindings, functionOwners, declarationInitializers int
}

// snapshotExtraction belongs to one BuildSnapshot call, so concurrent
// extractions cannot overwrite each other's panic context.
type snapshotExtraction struct {
	visits *semanticOperationVisits
	file   string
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
	if e.plan != nil {
		expected = e.plan.owners[origin.rootFile]
	}
	valid := origin.context != nil && expected == origin.context && e.owner == origin.context && origin.context.prepared.program == e.program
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

type functionMeta struct {
	localName    string
	kind         string
	nameNode     *ast.Node
	namingSource *ast.Node
	lookupNodes  []*ast.Node
	exported     bool
}

type functionState struct {
	record         *functionDescriptor
	reason         string
	decoratorOwner *functionState
}

type functionDescriptor struct {
	SemanticKey string
	Name        string
	FilePath    string
	// node is the function-like implementation, not a lookup alias.
	node *ast.Node
}

// callSource is the caller of a call: a collected function, or module scope.
type callSource struct {
	key    string
	name   string
	path   string
	module bool
	reason string
	owner  *functionState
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
		return buildSnapshotAttempt(ctx, req, extraction)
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

func buildSnapshotAttempt(ctx context.Context, req BuildSnapshotRequest, extraction *snapshotExtraction) (*Snapshot, error) {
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
	operations := operationsForRelations(req.RequestedRelations)
	operations.extraction = extraction
	operations.visits = extraction.visits
	merged.SourceDigests = make(map[string]string)
	operations.sourceDigests = merged.SourceDigests
	operations.trackingCache = req.trackingCache
	operations.trackingPrevious = req.trackingPrevious
	merged.trackingCache = req.trackingCache
	operations.moduleFiles = make(map[string]bool)
	for _, file := range plan.files {
		if file.owner != nil {
			operations.moduleFiles[file.path] = true
		}
	}
	for _, owner := range plan.programs {
		operations.plan, operations.owner = plan, owner
		partial, _, err := buildSnapshotForGroup(ctx, host, workspaceRoot, files, owner.group, owner.prepared, req.AmbientMatchers, sourceEntries, configs, auxiliary, entryResolutions, timing, operations)
		if err != nil {
			return nil, err
		}
		if err := mergeSnapshot(merged, partial); err != nil {
			return nil, err
		}
	}
	if operations.sourceRecovery {
		for _, entry := range sourceEntries {
			merged.SourceEntries = append(merged.SourceEntries, SourceEntryFact{ID: entry.ID, CheckedEntry: entry.CheckedEntry, SourceEntry: entry.SourceEntry, Tsconfig: entry.SourceConfig})
		}
	}
	if merged.siteConflict != "" {
		return nil, fmt.Errorf("inconsistent TypeScript site ownership for %s", merged.siteConflict)
	}
	if merged.trackingConflict != "" {
		return nil, fmt.Errorf("inconsistent TypeScript tracking support for %s", merged.trackingConflict)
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
		return nil, err
	}
	if req.TsconfigFiles {
		keepModuleFiles(merged)
	}
	if operations.callDeclarations {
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
	if os.Getenv("LINTAI_EXTRACT_TIMING") == "1" {
		fmt.Fprintf(os.Stderr, "lintai: extract files=%d programs=%d auxiliary_programs=%d config_ms=%d program_ms=%d auxiliary_program_ms=%d walk_ms=%d types_ms=%d type_entities=%d declarations=%d exports=%d total_ms=%d\n",
			len(files), timing.programs, timing.auxiliaryPrograms, timing.config.Milliseconds(), timing.program.Milliseconds(), timing.auxiliaryProgram.Milliseconds(), timing.walk.Milliseconds(), timing.types.Milliseconds(), len(merged.Types), len(merged.Declarations), len(merged.Exports), time.Since(started).Milliseconds())
	}
	return merged, nil
}

// keepModuleFiles removes functions in files that are not modules. A group
// can collect functions from an imported file that its own group leaves out.
// Calls to those functions stay unresolved; imports to the file also stay.
func keepModuleFiles(snap *Snapshot) {
	modules := make(map[string]struct{}, len(snap.Modules))
	for _, item := range snap.Modules {
		modules[item.Path] = struct{}{}
	}
	isModule := func(path string) bool {
		_, ok := modules[path]
		return ok
	}
	snap.Functions = slices.DeleteFunc(snap.Functions, func(item Function) bool { return !isModule(item.FilePath) })
	functions := make(map[string]struct{}, len(snap.Functions))
	for _, item := range snap.Functions {
		functions[item.SemanticKey] = struct{}{}
	}
	hasFunction := func(key string) bool {
		_, ok := functions[key]
		return ok
	}
	keepSource := func(path, key string, module bool) bool {
		return isModule(path) && (module || key == "" || hasFunction(key))
	}
	snap.CallEdges = slices.DeleteFunc(snap.CallEdges, func(item CallEdge) bool {
		if !keepSource(item.FromPath, item.FromSemanticKey, item.FromModule) {
			return true
		}
		if isModule(item.ToPath) && hasFunction(item.ToSemanticKey) {
			return false
		}
		snap.CallsUnresolved = append(snap.CallsUnresolved, CallUnresolved{
			EntityID: item.EntityID, SemanticKey: item.SemanticKey,
			FromSemanticKey: item.FromSemanticKey, FromModule: item.FromModule,
			FromPath: item.FromPath, Range: item.Range,
		})
		return true
	})
	snap.ExternalCalls = slices.DeleteFunc(snap.ExternalCalls, func(item ExternalCall) bool {
		return !keepSource(item.FromPath, item.FromSemanticKey, item.FromModule)
	})
	snap.CallsUnresolved = slices.DeleteFunc(snap.CallsUnresolved, func(item CallUnresolved) bool {
		return !keepSource(item.FromPath, item.FromSemanticKey, item.FromModule)
	})
	snap.FnRefs = slices.DeleteFunc(snap.FnRefs, func(item FnRef) bool {
		return !keepSource(item.FromPath, item.FromSemanticKey, item.FromModule) || !isModule(item.ToPath) || !hasFunction(item.ToSemanticKey)
	})
	for index := range snap.FunctionEscapes {
		if snap.FunctionEscapes[index].Target != "" && !hasFunction(snap.FunctionEscapes[index].Target) {
			snap.FunctionEscapes[index].Target = ""
			snap.FunctionEscapes[index].Unknown = true
		}
	}
	for index := range snap.Declarations {
		if !hasFunction(snap.Declarations[index].Function) {
			snap.Declarations[index].Function = ""
		}
		// The initializer population stays closed when its link is removed.
		if item := &snap.Declarations[index]; item.Initializer != "" && !hasFunction(item.Initializer) {
			item.Initializer, item.InitializerIncomplete = "", "unsupported"
		}
	}
	callSites := make(map[string]bool)
	for _, item := range snap.CallEdges {
		callSites[item.SemanticKey] = true
	}
	for _, item := range snap.ExternalCalls {
		callSites[item.SemanticKey] = true
	}
	for _, item := range snap.CallsUnresolved {
		callSites[item.SemanticKey] = true
	}
	snap.CallArguments = slices.DeleteFunc(snap.CallArguments, func(item CallArgument) bool { return !callSites[item.Call] })
	snap.CallArgumentsIncomplete = slices.DeleteFunc(snap.CallArgumentsIncomplete, func(item CallArgumentsIncomplete) bool { return !callSites[item.Call] })
	arguments := make(map[string]bool, len(snap.CallArguments))
	for _, item := range snap.CallArguments {
		arguments[item.Site] = true
	}
	snap.ParameterReferences = slices.DeleteFunc(snap.ParameterReferences, func(item ParameterReference) bool {
		return !arguments[item.Site] || !hasFunction(item.Function)
	})
	snap.ParameterReferencesUnsupported = slices.DeleteFunc(snap.ParameterReferencesUnsupported, func(item ParameterReferenceUnsupported) bool { return !arguments[item.Site] })
	snap.ParameterAssignments = slices.DeleteFunc(snap.ParameterAssignments, func(item ParameterAssignment) bool { return !hasFunction(item.Function) })
	snap.FunctionOwners = slices.DeleteFunc(snap.FunctionOwners, func(item FunctionOwner) bool { return !hasFunction(item.Function) })
	keepCallbackBindings(snap, hasFunction)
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

func prepareGroupProgram(host compiler.CompilerHost, workspaceRoot string, group configGroup, timing *extractTiming) (groupProgram, error) {
	programStarted := time.Now()
	timing.programs++
	config := group.Config
	if config == nil {
		synthetic, err := syntheticConfig(host, workspaceRoot, group.PrimaryFiles)
		if err != nil {
			return groupProgram{}, err
		}
		config = synthetic
	}
	var resolver module.Resolver
	program := compiler.NewProgram(compiler.ProgramOptions{
		ProgramConfig: compiler.ProgramConfig{Config: config, UseSourceOfProjectReference: true},
		ProgramHosts:  compiler.ProgramHosts{Host: host},
		ProgramFactories: compiler.ProgramFactories{
			CreateModuleResolver: func(options module.ResolverOptions) module.Resolver {
				resolver = module.NewResolver(options)
				return resolver
			},
		},
	})
	if diags := program.GetConfigFileParsingDiagnostics(); len(diags) > 0 {
		return groupProgram{}, fmt.Errorf("tsgo config diagnostics: %s", joinDiagnostics(diags))
	}
	program.BindSourceFiles()
	timing.program += time.Since(programStarted)
	return groupProgram{program: program, resolver: resolver}, nil
}

func buildSnapshotForGroup(ctx context.Context, host compiler.CompilerHost, workspaceRoot string, requestedFiles []string, group configGroup, prepared groupProgram, ambientMatchers []AmbientMatcher, sourceEntries []configuredSourceEntry, configs *configCache, auxiliary *auxiliarySourcePrograms, resolutions *sourceEntryResolutions, timing *extractTiming, demand ...semanticOperations) (*validatedContribution, []string, error) {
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
		primaryFiles:   make(map[string]struct{}, len(group.PrimaryFiles)),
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
		operations:     operationsForRelations(nil),
	}
	if len(demand) != 0 {
		ex.operations = demand[0]
	}
	if ex.operations.ambient {
		ex.ambient = newAmbientIndex(ambientMatchers)
	}
	ex.plan, ex.owner = ex.operations.plan, ex.operations.owner
	for _, file := range requestedFiles {
		if sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(file)); sourceFile != nil {
			ex.filesByPath[file] = sourceFile
		}
	}
	for _, file := range group.PrimaryFiles {
		ex.primaryFiles[file] = struct{}{}
	}

	modules := make([]Module, 0, len(group.PrimaryFiles))
	directives := make([]ModuleDirective, 0)
	parseErrors := make([]ParseError, 0)
	missingPrimary := make([]string, 0)
	for _, file := range group.PrimaryFiles {
		sourceFile := ex.filesByPath[file]
		if sourceFile == nil {
			missingPrimary = append(missingPrimary, file)
			continue
		}
		var canceled error
		ex.operations.extraction.withFile(file, func() {
			if canceled = ctx.Err(); canceled != nil {
				return
			}
			if !ex.validateOrigin(observationOrigin{rootFile: file, context: ex.owner}, "module", sourceFile.AsNode()) {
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
			return nil, nil, canceled
		}
	}

	if ex.operations.functions {
		for _, file := range requestedFiles {
			sourceFile := ex.filesByPath[file]
			if sourceFile == nil {
				continue
			}
			if ex.operations.moduleFiles[file] {
				ex.operations.extraction.withFile(file, func() {
					ex.indexFunctions(sourceFile.AsNode())
				})
			}
		}
	}
	if ex.operations.functions || ex.operations.signatures {
		for _, file := range group.PrimaryFiles {
			if sourceFile := ex.filesByPath[file]; sourceFile != nil {
				ex.operations.extraction.withFile(file, func() {
					ex.walkFunctions(sourceFile.AsNode(), nil, observationOrigin{rootFile: file, context: ex.owner})
				})
			}
		}
	}
	if ex.operations.needsWalkFacts() {
		functionRefs := ex.operations.functionRefs
		for _, file := range group.PrimaryFiles {
			sourceFile := ex.filesByPath[file]
			if sourceFile == nil {
				continue
			}
			ex.operations.extraction.withFile(file, func() {
				// Declaration files contain no runtime function values.
				ex.operations.functionRefs = functionRefs && !sourceFile.IsDeclarationFile
				if ex.operations.ambient {
					ex.beginAmbientFile(sourceFile)
				}
				refs := len(ex.refs)
				ex.walkFacts(sourceFile.AsNode(), nil, observationOrigin{rootFile: file, context: ex.owner})
				if ex.operations.argumentFunctions {
					ex.keepArgumentFunctions(ex.refs[refs:])
				}
			})
		}
		ex.operations.functionRefs = functionRefs
		ex.ambientFile = nil
	}
	if ex.operations.exports {
		for _, file := range group.PrimaryFiles {
			if sourceFile := ex.filesByPath[file]; sourceFile != nil {
				ex.operations.extraction.withFile(file, func() {
					ex.collectSemanticExports(sourceFile, observationOrigin{rootFile: file, context: ex.owner})
				})
			}
		}
	}
	if ex.originError != nil {
		return nil, nil, ex.originError
	}
	if len(sourceEntries) > 0 && ex.operations.sourceRecovery {
		if err := ex.applyConfiguredSourceEntries(sourceEntries, auxiliary, resolutions); err != nil {
			return nil, nil, err
		}
	}
	if ex.operations.sourceRecovery {
		ex.recoverRetainedDeclarationMaps()
	}

	partial := &Snapshot{
		Sites:                       slices.Collect(maps.Values(ex.sites)),
		siteConflict:                ex.siteConflict,
		Tracking:                    ex.tracking,
		trackingKeyBuilds:           ex.trackingKeyBuilds,
		trackingConflict:            ex.trackingConflict,
		typeStructureVisits:         ex.typeStructureVisits,
		callDeclarationObservations: ex.callDeclarationObservations,
		Modules:                     modules,
		Functions:                   ex.functions,
		ImportEdges:                 ex.imports,
		CallEdges:                   ex.calls,
		ExternalCalls:               ex.externalCalls,
		CallsUnresolved:             ex.unresolved,
		ImportsOpaque:               ex.opaque,
		FnRefs:                      ex.refs,
		FunctionEscapes:             ex.functionEscapes,

		CallArguments:                  ex.callArguments,
		CallArgumentsIncomplete:        ex.callArgumentsIncomplete,
		ParameterReferences:            ex.parameterReferences,
		ParameterReferencesUnsupported: ex.parameterUnsupported,
		ParameterAssignments:           ex.parameterAssignments,
		FunctionOwners:                 ex.functionOwners,

		FunctionEnclosures:          ex.functionEnclosures,
		ParameterCalls:              ex.parameterCalls,
		ParameterEscapes:            ex.parameterEscapes,
		ArgumentFunctions:           ex.argumentFunctions,
		ArgumentParameters:          ex.argumentParameters,
		ArgumentNone:                ex.argumentNone,
		SuspensionSites:             ex.suspensionSites,
		Accesses:                    ex.accesses,
		TypeRefs:                    ex.typeRefs,
		TypeAssertions:              ex.typeAssertions,
		AmbientUses:                 ex.ambientUses,
		GlobalRefs:                  ex.globalRefs,
		Directives:                  directives,
		ParseErrors:                 parseErrors,
		Types:                       ex.sortedTypeFacts(),
		Exports:                     ex.sortedExports(),
		ModuleExportObservations:    ex.moduleExportObservations,
		ExportSites:                 ex.exportSites,
		DeclarationSourceCandidates: ex.declarationSourceCandidates,
		DeclarationSources:          ex.declarationSources,
		DeclarationSourceOutcomes:   ex.declarationSourceOutcomes,
		SourceEntries:               ex.sourceEntryFacts,
		SourceBindings:              ex.sourceBindingFacts,
		Declarations:                ex.sortedDeclarations(),
		SourceEndpoints:             append(ex.sortedSourceEndpoints(), ex.sourceProgramEndpoints...),
		SourceTracking:              ex.sourceTracking,
	}
	sortSnapshot(partial)
	return &validatedContribution{Snapshot: partial}, missingPrimary, nil
}

// parsedConfig is a parsed tsconfig file, the set of its root files and the
// paths of its project references that exist.
type parsedConfig struct {
	// original is the tsconfig as the project wrote it. command is the
	// command line to build the program with: the original, or an adjusted
	// copy when TypeScript 7 rejects options of the original. command is nil
	// until program is called for the config.
	original    *tsoptions.ParsedCommandLine
	command     *tsoptions.ParsedCommandLine
	adjustments []ConfigAdjustment
	rootFiles   map[string]struct{}
	references  []string
}

type configCache struct {
	host    compiler.CompilerHost
	configs map[string]*parsedConfig
	errors  map[string]error
}

func newConfigCache(host compiler.CompilerHost) *configCache {
	return &configCache{host: host, configs: make(map[string]*parsedConfig), errors: make(map[string]error)}
}

func (c *configCache) pathKey(path string) string {
	return c.host.FS().CaseSensitivity().PathKey(tspath.RootedPath(path)).AsString()
}

func (c *configCache) load(configPath string) (*parsedConfig, error) {
	if parsed, ok := c.configs[configPath]; ok {
		return parsed, nil
	}
	if err, ok := c.errors[configPath]; ok {
		return nil, err
	}
	command, diags := tsoptions.GetParsedCommandLineOfConfigFile(tspath.RootedFilePathFromAbsolute(configPath), &core.CompilerOptions{}, nil, c.host.FS(), nil)
	if command != nil {
		diags = append(diags, command.GetConfigFileParsingDiagnostics()...)
		// References can affect later owner selection even if this config has
		// diagnostics, so probe them before rejecting the parse.
		for _, reference := range command.ResolvedProjectReferencePaths() {
			c.host.FS().FileExists(reference)
		}
	}
	if len(diags) > 0 {
		err := fmt.Errorf("tsconfig diagnostics: %s", joinDiagnostics(diags))
		c.errors[configPath] = err
		return nil, err
	}
	rootFiles := make(map[string]struct{}, len(command.FileNames()))
	for _, fileName := range command.FileNames() {
		rootFiles[c.pathKey(normalizeSlash(fileName.AsString()))] = struct{}{}
	}
	references := make([]string, 0, len(command.ProjectReferences()))
	for _, reference := range command.ResolvedProjectReferencePaths() {
		referencePath := normalizeSlash(reference.AsString())
		if c.host.FS().FileExists(reference) {
			references = append(references, referencePath)
		}
	}
	parsed := &parsedConfig{original: command, rootFiles: rootFiles, references: references}
	c.configs[configPath] = parsed
	return parsed, nil
}

// program returns the config that the program of a group uses: the loaded
// config, adjusted when TypeScript 7 rejects some of its options. Only
// program configs are adjusted, so a referenced config that cannot be
// adjusted does not stop the groups of other configs.
func (c *configCache) program(configPath string) (*tsoptions.ParsedCommandLine, error) {
	parsed, err := c.load(configPath)
	if err != nil {
		return nil, err
	}
	if parsed.command != nil {
		return parsed.command, nil
	}
	adjusted, adjustments, err := adjustForTypeScript7(c.host, configPath, parsed.original)
	if err != nil {
		return nil, err
	}
	parsed.command = adjusted
	parsed.adjustments = adjustments
	return adjusted, nil
}

// adjustmentsFor returns option changes only for programs used in the domain.
func (c *configCache) adjustmentsFor(selected map[string]bool) []ConfigAdjustment {
	paths := slices.Sorted(maps.Keys(selected))
	var result []ConfigAdjustment
	for _, configPath := range paths {
		if parsed := c.configs[configPath]; parsed != nil {
			result = append(result, parsed.adjustments...)
		}
	}
	return result
}

// owningConfig returns the config that lists file as a root file: the
// nearest config, or else the first config in its project references, in
// depth-first order. A solution-style tsconfig.json, with "files": [] and
// references, lists no files itself. When no config lists the file, it
// returns the nearest config. A reference to a config that does not exist
// is skipped.
func (c *configCache) owningConfig(nearestPath string, file string) (string, error) {
	visited := make(map[string]struct{})
	var search func(configPath string) (string, error)
	search = func(configPath string) (string, error) {
		if _, seen := visited[configPath]; seen {
			return "", nil
		}
		visited[configPath] = struct{}{}
		parsed, err := c.load(configPath)
		if err != nil {
			return "", err
		}
		if _, ok := parsed.rootFiles[c.pathKey(file)]; ok {
			return configPath, nil
		}
		for _, reference := range parsed.references {
			owner, err := search(reference)
			if err != nil || owner != "" {
				return owner, err
			}
		}
		return "", nil
	}
	owner, err := search(nearestPath)
	if err != nil || owner != "" {
		return owner, err
	}
	return nearestPath, nil
}

func syntheticConfig(host compiler.CompilerHost, workspaceRoot string, files []string) (*tsoptions.ParsedCommandLine, error) {
	syntheticPath := filepath.Join(workspaceRoot, "tsconfig.lintai.synthetic.json")
	relativeFiles := make([]any, 0, len(files))
	for _, file := range files {
		relative, err := filepath.Rel(workspaceRoot, filepath.FromSlash(file))
		if err != nil {
			return nil, err
		}
		relativeFiles = append(relativeFiles, filepath.ToSlash(relative))
	}
	jsonConfig := map[string]any{
		"files": relativeFiles,
		"compilerOptions": map[string]any{
			"allowJs":          true,
			"checkJs":          false,
			"noEmit":           true,
			"jsx":              "preserve",
			"target":           "es2022",
			"module":           "preserve",
			"moduleResolution": "bundler",
		},
	}
	parsed := tsoptions.ParseJsonConfigFileContent(
		jsonConfig,
		host.FS(),
		tspath.RootedDirectoryPathFromAbsolute(workspaceRoot),
		nil,
		tspath.RootedFilePathFromAbsolute(syntheticPath),
		nil,
		nil,
	)
	if diags := parsed.GetConfigFileParsingDiagnostics(); len(diags) > 0 {
		return nil, fmt.Errorf("synthetic tsconfig diagnostics: %s", joinDiagnostics(diags))
	}
	return parsed, nil
}

func discoverConfigGroups(workspaceRoot string, files, exactFiles []string, configs *configCache) ([]configGroup, error) {
	grouped := make(map[string][]string)
	exact := make(map[string]struct{}, len(exactFiles))
	for _, file := range exactFiles {
		exact[normalizeSlash(file)] = struct{}{}
	}
	for _, file := range files {
		configPath, err := configs.findNearestConfigPath(workspaceRoot, file)
		if err != nil {
			return nil, err
		}
		if configPath != "" {
			configPath, err = configs.owningConfig(configPath, file)
			if err != nil {
				return nil, err
			}
		}
		grouped[configPath] = append(grouped[configPath], file)
	}
	keys := make([]string, 0, len(grouped))
	for key := range grouped {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	groups := make([]configGroup, 0, len(keys))
	for _, key := range keys {
		primaryFiles := grouped[key]
		slices.Sort(primaryFiles)
		group := configGroup{ConfigPath: key, PrimaryFiles: primaryFiles}
		if key != "" {
			command, err := configs.program(key)
			if err != nil {
				return nil, err
			}
			rootFiles := slices.Clone(command.FileNames())
			knownRoots := make(map[string]struct{}, len(rootFiles))
			for _, file := range rootFiles {
				knownRoots[normalizeSlash(file.AsString())] = struct{}{}
			}
			for _, file := range primaryFiles {
				if _, isExact := exact[file]; !isExact {
					continue
				}
				if _, exists := knownRoots[file]; exists {
					continue
				}
				rootFiles = append(rootFiles, tspath.RootedFilePathFromAbsolute(file))
			}
			command = command.WithFileNames(rootFiles)
			group.Config = command
		}
		groups = append(groups, group)
	}
	return groups, nil
}

func (c *configCache) findNearestConfigPath(workspaceRoot string, file string) (string, error) {
	rootPath := filepath.Clean(filepath.FromSlash(workspaceRoot))
	current := filepath.Dir(filepath.FromSlash(file))
	for {
		candidate := normalizeSlash(filepath.Join(current, "tsconfig.json"))
		_, statErr := os.Stat(candidate)
		exists := c.host.FS().FileExists(tspath.RootedFilePathFromAbsolute(candidate))
		if statErr == nil && exists {
			return candidate, nil
		} else if statErr != nil && !os.IsNotExist(statErr) {
			return "", statErr
		}
		// Creation of a checked candidate can change the selected config.
		if current == rootPath {
			return "", nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", nil
		}
		relative, err := filepath.Rel(rootPath, parent)
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(relative, "..") {
			return "", nil
		}
		current = parent
	}
}

func mergeSnapshot(into *Snapshot, contribution *validatedContribution) error {
	partial := contribution.Snapshot
	if partial.siteConflict != "" {
		into.siteConflict = partial.siteConflict
	}
	if partial.trackingConflict != "" {
		into.trackingConflict = partial.trackingConflict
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
	into.callDeclarationObservations = append(into.callDeclarationObservations, partial.callDeclarationObservations...)
	into.Modules = mergeByEntityID(into.Modules, partial.Modules, func(item Module) string { return item.EntityID })
	var err error
	into.Functions, err = mergeFunctionSlices(into.Functions, partial.Functions)
	if err != nil {
		return err
	}
	into.ImportEdges = append(into.ImportEdges, partial.ImportEdges...)
	into.CallEdges = mergeByEntityID(into.CallEdges, partial.CallEdges, func(item CallEdge) string { return item.EntityID + "\x00" + item.ToSemanticKey })
	into.ExternalCalls = mergeByEntityID(into.ExternalCalls, partial.ExternalCalls, func(item ExternalCall) string {
		return item.EntityID + "\x00" + item.OriginKind + "\x00" + item.Module + "\x00" + item.Name
	})
	into.CallsUnresolved = mergeByEntityID(into.CallsUnresolved, partial.CallsUnresolved, func(item CallUnresolved) string { return item.EntityID })
	into.ImportsOpaque = mergeByEntityID(into.ImportsOpaque, partial.ImportsOpaque, func(item ImportOpaque) string { return item.EntityID })
	into.FnRefs = mergeByEntityID(into.FnRefs, partial.FnRefs, func(item FnRef) string { return item.EntityID + "\x00" + item.ToSemanticKey })
	into.FunctionEscapes = mergeByEntityID(into.FunctionEscapes, partial.FunctionEscapes, func(item FunctionEscape) string {
		return fmt.Sprintf("%s\x00%s\x00%t", item.Site, item.Target, item.Unknown)
	})
	into.CallArguments = append(into.CallArguments, partial.CallArguments...)
	into.CallArgumentsIncomplete = append(into.CallArgumentsIncomplete, partial.CallArgumentsIncomplete...)
	into.ParameterReferences = append(into.ParameterReferences, partial.ParameterReferences...)
	into.ParameterReferencesUnsupported = append(into.ParameterReferencesUnsupported, partial.ParameterReferencesUnsupported...)
	into.ParameterAssignments = mergeByEntityID(into.ParameterAssignments, partial.ParameterAssignments, func(item ParameterAssignment) string {
		return item.Function + "\x00" + strconv.Itoa(item.Position)
	})
	into.FunctionOwners = append(into.FunctionOwners, partial.FunctionOwners...)
	mergeCallbackBindings(into, partial)
	into.SuspensionSites = mergeByEntityID(into.SuspensionSites, partial.SuspensionSites, func(item SuspensionSite) string { return item.EntityID })
	into.Accesses = mergeByEntityID(into.Accesses, partial.Accesses, func(item Access) string { return item.EntityID })
	into.TypeRefs = mergeByEntityID(into.TypeRefs, partial.TypeRefs, func(item TypeRef) string { return item.EntityID })
	into.TypeAssertions = mergeByEntityID(into.TypeAssertions, partial.TypeAssertions, func(item TypeAssertion) string { return item.EntityID })
	into.AmbientUses = mergeByEntityID(into.AmbientUses, partial.AmbientUses, func(item AmbientUse) string {
		return item.EntityID + "\x00" + item.Source + "\x00" + item.Capability + "\x00" + item.Key
	})
	into.GlobalRefs = mergeByEntityID(into.GlobalRefs, partial.GlobalRefs, func(item GlobalRef) string { return item.EntityID })
	into.Directives = mergeByEntityID(into.Directives, partial.Directives, func(item ModuleDirective) string { return item.EntityID })
	into.ParseErrors = mergeByEntityID(into.ParseErrors, partial.ParseErrors, func(item ParseError) string { return item.EntityID })
	into.Types = mergeTypes(into.Types, partial.Types)
	into.Declarations = append(into.Declarations, partial.Declarations...)
	into.Exports = append(into.Exports, partial.Exports...)
	into.ModuleExportObservations = append(into.ModuleExportObservations, partial.ModuleExportObservations...)
	into.ExportSites = mergeByEntityID(into.ExportSites, partial.ExportSites, func(item ExportSiteFact) string { return item.ID })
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
	return nil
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
	slices.SortFunc(snapshot.FunctionOwners, func(a, b FunctionOwner) int { return strings.Compare(a.Function, b.Function) })
	slices.SortFunc(snapshot.SuspensionSites, func(a, b SuspensionSite) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.Accesses, func(a, b Access) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.TypeRefs, func(a, b TypeRef) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
	slices.SortFunc(snapshot.TypeAssertions, func(a, b TypeAssertion) int { return strings.Compare(a.SemanticKey, b.SemanticKey) })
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

func sortedAmbientOrigins(origins []AmbientImportOrigin) []AmbientImportOrigin {
	slices.SortFunc(origins, func(a, b AmbientImportOrigin) int {
		if cmp := strings.Compare(a.OriginKind, b.OriginKind); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Origin, b.Origin)
	})
	return slices.Compact(origins)
}

func mergeFunctionSlices(existing []Function, incoming []Function) ([]Function, error) {
	index := make(map[string]int, len(existing))
	for i, item := range existing {
		index[item.EntityID] = i
	}
	for _, item := range incoming {
		if i, ok := index[item.EntityID]; ok {
			if !reflect.DeepEqual(existing[i], item) {
				return nil, fmt.Errorf("inconsistent owner function contribution for %s", item.EntityID)
			}
			continue
		}
		index[item.EntityID] = len(existing)
		existing = append(existing, item)
	}
	return existing, nil
}

func mergeByEntityID[T any](existing []T, incoming []T, entityID func(T) string) []T {
	seen := make(map[string]struct{}, len(existing))
	for _, item := range existing {
		seen[entityID(item)] = struct{}{}
	}
	for _, item := range incoming {
		id := entityID(item)
		if _, ok := seen[id]; ok {
			continue
		}
		existing = append(existing, item)
		seen[id] = struct{}{}
	}
	return existing
}

// walkFunctions tracks execution-context owners only for enclosure rows.
func (e *extractor) walkFunctions(node *ast.Node, currentFunction *functionState, origin observationOrigin) {
	if node == nil {
		return
	}
	if !e.validateOrigin(origin, "function traversal", node) {
		return
	}
	var functionOwner *functionState
	if ast.IsFunctionLike(node) {
		e.collectFunction(node, currentFunction, origin)
		if e.operations.enclosures {
			functionOwner = &functionState{record: e.functionNodes[node], decoratorOwner: currentFunction}
		}
	}
	node.ForEachChild(func(child *ast.Node) bool {
		owner := currentFunction
		if e.operations.enclosures {
			owner = e.childFunctionOwner(node, child, currentFunction, functionOwner)
		}
		e.walkFunctions(child, owner, origin)
		return false
	})
}

func (e *extractor) indexFunctions(node *ast.Node) {
	if node == nil {
		return
	}
	if ast.IsFunctionLike(node) && node.Body() != nil {
		file := ast.GetSourceFileOfNode(node)
		if file != nil && e.operations.moduleFiles[normalizeSlash(file.FileName().AsString())] {
			meta, _, _, _, displayName := functionSyntax(node, file)
			descriptor := &functionDescriptor{SemanticKey: e.sourceNodeID("fn", "function-v1", node), Name: displayName, FilePath: e.relativePath(file.FileName().AsString()), node: node}
			for _, lookupNode := range meta.lookupNodes {
				if lookupNode == nil {
					continue
				}
				e.functionNodes[lookupNode] = descriptor
				if key := nodeKey(lookupNode); key != "" {
					e.functionKeys[key] = descriptor
				}
				if symbol := lookupNode.Symbol(); symbol != nil {
					e.functionSyms[symbol] = descriptor
				}
			}
		}
	}
	node.ForEachChild(func(child *ast.Node) bool {
		e.indexFunctions(child)
		return false
	})
}

func (e *extractor) walkFacts(node *ast.Node, currentFunction *functionState, origin observationOrigin) {
	if e.operations.visits != nil {
		e.operations.visits.walkFacts++
	}
	if node == nil {
		return
	}
	if !e.validateOrigin(origin, "source-site traversal", node) {
		return
	}
	if e.operations.suspensions {
		if node.Kind == ast.KindAwaitExpression {
			e.collectSuspension(node, "await", currentFunction, origin)
		} else if node.Kind == ast.KindForOfStatement && node.AsForInOrOfStatement().AwaitModifier != nil {
			e.collectSuspension(node, "for_await", currentFunction, origin)
		} else if node.Kind == ast.KindVariableDeclarationList && ast.IsVarAwaitUsing(node) {
			e.collectSuspension(node, "await_using", currentFunction, origin)
		}
	}
	if e.operations.accesses && ast.IsPropertyAccessExpression(node) {
		e.collectAccess(node, currentFunction, origin)
	}
	if e.operations.imports {
		switch {
		case ast.IsImportDeclaration(node):
			e.collectImport(node, node.ModuleSpecifier(), ImportFormStatic, node.ImportClause() != nil && node.ImportClause().IsTypeOnly(), currentFunction, origin)
		case ast.IsExportDeclaration(node) && node.ModuleSpecifier() != nil:
			e.collectImport(node, node.ModuleSpecifier(), ImportFormReexport, node.IsTypeOnly(), currentFunction, origin)
		case ast.IsExternalModuleImportEqualsDeclaration(node):
			e.collectImport(node, node.AsImportEqualsDeclaration().ModuleReference.Expression(), ImportFormImportEquals, node.IsTypeOnly(), currentFunction, origin)
		case ast.IsLiteralImportTypeNode(node):
			e.collectImport(node, node.AsImportTypeNode().Argument.AsLiteralTypeNode().Literal, ImportFormImportType, true, currentFunction, origin)
		case ast.IsImportCall(node):
			if arguments := node.Arguments(); len(arguments) > 0 {
				if ast.IsStringLiteralLike(arguments[0]) {
					e.collectImport(node, arguments[0], ImportFormDynamic, false, currentFunction, origin)
				} else {
					e.collectOpaqueImport(node, currentFunction, origin)
				}
			}
		case ast.IsRequireCall(node, true):
			e.collectImport(node, node.Arguments()[0], ImportFormRequire, false, currentFunction, origin)
		case ast.IsRequireCall(node, false):
			e.collectOpaqueImport(node, currentFunction, origin)
		}
	}
	switch {
	case e.operations.typeRefs && ast.IsTypeReferenceNode(node):
		e.collectTypeRef(node.AsTypeReferenceNode().TypeName, node.AsTypeReferenceNode().TypeName.AsNode(), currentFunction, origin)
	case e.operations.typeRefs && ast.IsExpressionWithTypeArguments(node):
		expression := node.AsExpressionWithTypeArguments().Expression
		e.collectTypeRef(expression.AsNode(), expression.AsNode(), currentFunction, origin)
	case e.operations.calls && (ast.IsCallExpression(node) || ast.IsNewExpression(node) || ast.IsTaggedTemplateExpression(node)) && !ast.IsImportCall(node) && !ast.IsRequireCall(node, false):
		e.collectCall(e.callSourceFor(node, currentFunction), node, origin)
	}
	if e.operations.assertions && isTypeAssertionNode(node) {
		e.collectTypeAssertion(node, currentFunction, origin)
	}
	if e.ambientFile != nil {
		switch node.Kind {
		case ast.KindIdentifier:
			e.matchAmbient(node, currentFunction, origin)
			e.matchGlobalRef(node, currentFunction, origin)
		case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression, ast.KindBindingElement, ast.KindShorthandPropertyAssignment, ast.KindPropertyAssignment:
			e.matchAmbientMember(node, currentFunction, origin)
		}
	}
	if e.operations.functionRefs && ast.IsIdentifier(node) {
		e.matchFnRef(node, currentFunction, origin)
	}
	if e.operations.parameterBindings && ast.IsIdentifier(node) {
		e.collectParameterAssignment(node)
	}

	var functionOwner *functionState
	if ast.IsFunctionLike(node) {
		record := e.functionNodes[node]
		if e.operations.functionOwners && record != nil && node.Body() != nil {
			e.collectFunctionOwner(record, e.callSourceFor(node, currentFunction))
		}
		functionOwner = &functionState{record: record, decoratorOwner: currentFunction}
		if record == nil || node.Body() == nil {
			functionOwner.reason = "unsupported_context"
		} else if e.operations.functionRefs && createsFunctionValue(node) {
			e.recordFnRef(e.callSourceFor(node, currentFunction), record, node)
		}
	}
	node.ForEachChild(func(child *ast.Node) bool {
		e.walkFacts(child, e.childFunctionOwner(node, child, currentFunction, functionOwner), origin)
		return false
	})
}

// childFunctionOwner returns the execution-context owner of child of node.
// functionOwner is the owner that node creates when node is function-like.
func (e *extractor) childFunctionOwner(node, child *ast.Node, currentFunction, functionOwner *functionState) *functionState {
	switch {
	case functionOwner != nil && (child == node.Body() || ast.IsParameterDeclaration(child)):
		return functionOwner
	case ast.IsParameterDeclaration(node) && ast.IsDecorator(child) && currentFunction != nil:
		return currentFunction.decoratorOwner
	case ast.IsPropertyDeclaration(node) && !ast.IsStatic(node) && child == node.Initializer():
		return e.instanceInitializerOwner(node)
	}
	return currentFunction
}

func (e *extractor) instanceInitializerOwner(node *ast.Node) *functionState {
	if node.Parent == nil || !ast.IsClassLike(node.Parent) {
		return &functionState{reason: "unsupported_context"}
	}
	class := node.Parent
	if owner, ok := e.instanceOwners[class]; ok {
		return owner
	}
	owner := e.classConstructorOwner(class)
	e.instanceOwners[class] = owner
	return owner
}

func (e *extractor) classConstructorOwner(class *ast.Node) *functionState {
	var constructor *ast.Node
	for _, member := range class.Members() {
		if ast.IsConstructorDeclaration(member) && ast.NodeIsPresent(member.Body()) {
			if constructor != nil {
				return &functionState{reason: "unsupported_context"}
			}
			constructor = member
		}
	}
	if constructor == nil {
		return &functionState{reason: "instance_construction"}
	}
	if record := e.functionNodes[constructor]; record != nil {
		return &functionState{record: record}
	}
	return &functionState{reason: "unsupported_context"}
}

func (e *extractor) collectSuspension(node *ast.Node, kind string, owner *functionState, origin observationOrigin) {
	if !e.validateOrigin(origin, "collectSuspension", node) {
		return
	}
	file := ast.GetSourceFileOfNode(node)
	if file == nil {
		return
	}
	path := e.relativePath(normalizeSlash(file.FileName().AsString()))
	source := e.callSourceFor(node, owner)
	key := e.registerSite(node, source)
	site := SuspensionSite{EntityID: key, SemanticKey: key, FilePath: path, Kind: kind, AtModule: source.module, UnsupportedReason: source.reason, Range: e.nodeLocation(file, node)}
	if !source.module && source.reason == "" {
		site.FunctionSemanticKey = source.key
	}
	e.suspensionSites = append(e.suspensionSites, site)
}

func (e *extractor) collectAccess(node *ast.Node, owner *functionState, origin observationOrigin) {
	if !e.validateOrigin(origin, "collectAccess", node) {
		return
	}
	access := node.AsPropertyAccessExpression()
	meta := access.Expression
	if meta == nil || !ast.IsMetaProperty(meta) || meta.AsMetaProperty().KeywordToken != ast.KindImportKeyword || !ast.NodeIsPresent(meta.Name()) || meta.Name().Text() != "meta" ||
		access.QuestionDotToken != nil || !ast.NodeIsPresent(access.Name()) || !ast.IsIdentifier(access.Name()) {
		return
	}
	file := ast.GetSourceFileOfNode(node)
	if file == nil {
		return
	}
	source := e.callSourceFor(node, owner)
	path := "import.meta." + access.Name().Text()
	key := e.registerSite(node, source)
	entry := Access{EntityID: key, SemanticKey: key, FilePath: source.path, AccessPath: path, UnsupportedReason: source.reason, Range: e.nodeLocation(file, node)}
	if !source.module && source.reason == "" {
		entry.FunctionSemanticKey = source.key
	}
	e.accesses = append(e.accesses, entry)
}

func functionSyntax(node *ast.Node, file *ast.SourceFile) (meta, binding *functionMeta, omitted bool, containerName, displayName string) {
	meta = functionMetaForNode(node)
	positional := meta == nil || meta.localName == "" || meta.nameNode == nil
	if positional {
		kind := "function"
		switch {
		case ast.IsArrowFunction(node):
			kind = "arrow_function"
		case ast.IsFunctionExpression(node):
			kind = "function_expression"
		case ast.IsMethodDeclaration(node):
			kind = "method"
		case ast.IsConstructorDeclaration(node):
			kind = "constructor"
		case ast.IsGetAccessorDeclaration(node):
			kind = "get_accessor"
		case ast.IsSetAccessorDeclaration(node):
			kind = "set_accessor"
		}
		meta = &functionMeta{localName: fmt.Sprintf("<anonymous@%d>", scanner.GetTokenPosOfNode(node, file, false)), kind: kind, nameNode: node, namingSource: node, lookupNodes: []*ast.Node{node}}
	}
	// Keep existing positional identities for wrapped bindings, but use the
	// binding to decide whether the function is an ownership-only callback.
	if ast.IsFunctionExpressionOrArrowFunction(node) {
		expression := node
		for expression.Parent != nil && ast.IsOuterExpression(expression.Parent, ast.OEKAll) && expression.Parent.Expression() == expression {
			expression = expression.Parent
		}
		if expression != node {
			binding = expressionFunctionBinding(node, expression, meta.kind)
			if binding != nil {
				meta.lookupNodes = append(meta.lookupNodes, binding.lookupNodes[1:]...)
			}
		}
	}
	omitted = positional && binding == nil

	if !positional {
		containerName = containerNameForNode(node, meta.namingSource)
	}
	displayName = meta.localName
	if containerName != "" {
		displayName = containerName + "." + meta.localName
	}
	return meta, binding, omitted, containerName, displayName
}

func (e *extractor) collectFunction(node *ast.Node, currentFunction *functionState, origin observationOrigin) *functionDescriptor {
	if !e.validateOrigin(origin, "function", node) {
		return nil
	}
	if node.Body() == nil {
		return nil
	}
	file := ast.GetSourceFileOfNode(node)
	if file == nil {
		return nil
	}
	if _, ok := e.primaryFiles[normalizeSlash(file.FileName().AsString())]; !ok {
		return nil
	}
	stored := e.functionNodes[node]
	if stored == nil {
		return nil
	}
	meta, binding, omitted, containerName, displayName := functionSyntax(node, file)
	nameRange := e.nodeLocation(file, meta.nameNode)
	var returnType string
	var parameterTypes []string
	var observation *FunctionSignatureObservation
	if !omitted && e.operations.signatures {
		returnType, parameterTypes = e.functionTypes(node, origin)
		value := e.functionSignatureObservation(node, parameterTypes, returnType)
		observation = &value
	}
	semanticKey := stored.SemanticKey
	record := Function{
		EntityID:         semanticKey,
		SemanticKey:      semanticKey,
		Name:             displayName,
		Kind:             meta.kind,
		FilePath:         nameRange.File,
		ContainerName:    containerName,
		IsExported:       meta.exported || e.isExportedFunction(node, meta) || binding != nil && (binding.exported || e.isExportedFunction(node, binding)),
		IsAsync:          ast.HasSyntacticModifier(node, ast.ModifierFlagsAsync),
		Signature:        observation,
		SignatureOmitted: omitted,
		Range:            e.nodeLocation(file, node),
	}
	e.trackNull(semanticKey, "function", node)
	e.trackNamed(semanticKey, "function", node)
	e.functions = append(e.functions, record)
	if e.operations.enclosures && stored.node == node && currentFunction != nil && currentFunction.record != nil {
		e.functionEnclosures = append(e.functionEnclosures, FunctionEnclosure{Outer: currentFunction.record.SemanticKey, Inner: semanticKey})
	}
	return stored
}

func (e *extractor) collectImport(node *ast.Node, moduleSpecifier *ast.Node, form string, typeOnly bool, owner *functionState, origin observationOrigin) {
	if !e.validateOrigin(origin, "collectImport", node) {
		return
	}
	file := ast.GetSourceFileOfNode(node)
	if file == nil {
		return
	}
	fileName := normalizeSlash(file.FileName().AsString())
	if _, ok := e.primaryFiles[fileName]; !ok {
		return
	}
	if moduleSpecifier == nil || !ast.IsStringLiteralLike(moduleSpecifier) {
		return
	}
	specifier := moduleSpecifier.Text()
	fromPath := e.relativePath(fileName)
	toPath := specifier
	internal := false
	unresolved := false
	packageName := ""
	var ambientModule string
	var ambientOrigins []AmbientImportOrigin
	if resolved := e.resolveModuleSpecifier(file, moduleSpecifier); resolved.IsResolved() {
		cs := e.host.FS().CaseSensitivity()
		resolvedPath := normalizeSlash(resolved.ResolvedFileName.AsString())
		var info fileInfo
		if sf := e.program.GetSourceFile(resolved.ResolvedFileName); sf != nil {
			info = e.fileInfo(sf)
		} else {
			info = e.classifyPath(resolvedPath, tspath.IsDeclarationFileName(resolvedPath), false)
		}
		if info.class == fileWorkspaceSource || info.class == fileWorkspaceDeclaration {
			internal = true
			toPath = info.physical
		}
		packageName = packageNameForResolvedImport(
			resolved,
			e.trimWorkspaceRoot(resolvedPath),
			e.trimWorkspaceRoot(resolved.OriginalPath.AsString()),
			specifier,
			internal,
			cs,
		)
		if packageName == "" && info.class == filePackage {
			packageName = info.packageName
			if strings.HasPrefix(specifier, "@types/") {
				if pkg, ok := packageNameFromNodeModulesPath(e.trimWorkspaceRoot(e.realPath(resolvedPath)), true, cs); ok {
					packageName = pkg
				}
			}
		}
	} else {
		// The checker derives import attributes from the actual specifier. Its
		// location lookup does not recognize every require() expression.
		symbol := e.checker.GetSymbolAtLocation(moduleSpecifier)
		if symbol == nil && form == ImportFormRequire {
			symbol = e.checker.ResolveExternalModuleName(moduleSpecifier, nil)
		}
		if symbol != nil {
			ambientModule, ambientOrigins = e.ambientImport(symbol)
		} else {
			unresolved = true
		}
	}
	location := e.nodeLocation(file, node)
	semanticKey := e.registerSite(node, e.callSourceFor(node, owner))
	e.trackImport(semanticKey, node, form, specifier)
	importedSymbols, hasDefaultImport, hasNamespaceImport, hasNamedImports := extractImportedSymbols(node, typeOnly)
	e.imports = append(e.imports, ImportEdge{
		EntityID:           semanticKey,
		SemanticKey:        semanticKey,
		Specifier:          specifier,
		FromPath:           fromPath,
		ToPath:             toPath,
		Form:               form,
		Internal:           internal,
		Unresolved:         unresolved,
		Package:            packageName,
		AmbientModule:      ambientModule,
		AmbientOrigins:     ambientOrigins,
		ImportedSymbols:    importedSymbols,
		HasDefaultImport:   hasDefaultImport,
		HasNamespaceImport: hasNamespaceImport,
		HasNamedImports:    hasNamedImports,
		IsTypeOnly:         typeOnly,
		Retained:           e.isRetainedTypeImport(node, typeOnly, importedSymbols),
		Range:              location,
	})
}

// ambientImport uses the declared name, including wildcard patterns, instead
// of the symbol name, which can be a quoted path to a non-ambient file.
func (e *extractor) ambientImport(symbol *ast.Symbol) (string, []AmbientImportOrigin) {
	decl := ast.GetNonAugmentationDeclaration(symbol)
	if decl == nil || !ast.IsModuleDeclaration(decl) || decl.Name() == nil || !ast.IsStringLiteral(decl.Name()) {
		return "", nil
	}
	moduleName := decl.Name().Text()
	if moduleName == "" {
		return "", nil
	}
	var origins []AmbientImportOrigin
	for _, decl := range symbol.Declarations() {
		if decl == nil {
			continue
		}
		kind, origin := e.declarationOrigin(decl)
		if kind != "" && origin != "" && kind != OriginKindAmbientModule {
			origins = append(origins, AmbientImportOrigin{OriginKind: kind, Origin: origin})
		}
	}
	return moduleName, sortedAmbientOrigins(origins)
}

// isRetainedTypeImport reports an import or re-export declaration that tsc
// keeps in the output although every binding is type-only. With
// verbatimModuleSyntax, import { type X } from "m" becomes import {} from "m",
// and export { type X } from "m" becomes export {} from "m". A default or
// namespace binding is a value binding, so it does not need the flag.
func (e *extractor) isRetainedTypeImport(node *ast.Node, typeOnly bool, symbols []ImportedSymbol) bool {
	if typeOnly || !(ast.IsImportDeclaration(node) || ast.IsExportDeclaration(node)) || len(symbols) == 0 || !e.program.Options().VerbatimModuleSyntax.IsTrue() {
		return false
	}
	for _, symbol := range symbols {
		if !symbol.IsTypeOnly {
			return false
		}
	}
	return true
}

// resolveModuleSpecifier returns the program's resolution of a specifier. The
// program does not resolve some specifiers, for example require() calls in
// TypeScript files, so it falls back to the program's resolver.
func (e *extractor) resolveModuleSpecifier(file *ast.SourceFile, moduleSpecifier *ast.Node) *module.ResolvedModule {
	if resolved := e.program.GetResolvedModuleFromModuleSpecifier(file, moduleSpecifier); resolved.IsResolved() {
		return resolved
	}
	mode := e.program.GetModeForUsageLocation(file, moduleSpecifier)
	resolved, _, _ := e.resolver.ResolveModuleName(moduleSpecifier.Text(), file.FileName(), mode, nil)
	return resolved
}

// packageNameFromSpecifier returns the package part of a bare specifier:
// "next" for "next/server" and "@scope/pkg" for "@scope/pkg/sub".
func packageNameFromSpecifier(specifier string) string {
	if specifier == "" || tspath.IsExternalModuleNameRelative(specifier) {
		return ""
	}
	parts := strings.Split(specifier, "/")
	if strings.HasPrefix(specifier, "@") && len(parts) > 1 {
		return parts[0] + "/" + parts[1]
	}
	return parts[0]
}

func normalizeTypesPackageName(packageName string, keepTypesPrefix bool) string {
	if keepTypesPrefix {
		return packageName
	}
	typed, ok := strings.CutPrefix(packageName, "@types/")
	if !ok {
		return packageName
	}
	if scope, name, scoped := strings.Cut(typed, "__"); scoped {
		return "@" + scope + "/" + name
	}
	return typed
}

func hasNodeModulesSegment(path string, cs tspath.CaseSensitivity) bool {
	key := cs.PathKey(tspath.RootedPath(path)).AsString()
	return strings.Contains(key+"/", "/node_modules/")
}

func afterLastNodeModules(fileName string, cs tspath.CaseSensitivity) (string, bool) {
	const marker = "/node_modules/"
	if cs.IsCaseSensitive() {
		index := strings.LastIndex(fileName, marker)
		if index < 0 {
			return "", false
		}
		return fileName[index+len(marker):], true
	}
	key := cs.PathKey(tspath.RootedPath(fileName)).AsString()
	index := strings.LastIndex(key, marker)
	if index < 0 {
		return "", false
	}
	runes := utf8.RuneCountInString(key[:index+len(marker)])
	offset := 0
	for range runes {
		_, size := utf8.DecodeRuneInString(fileName[offset:])
		offset += size
	}
	return fileName[offset:], true
}

// packageNameFromNodeModulesPath extracts the npm package name from the last
// "/node_modules/" segment of fileName, normalizing @types/scope__name -> @scope/name
// and @types/name -> name unless keepTypesPrefix is true.
func packageNameFromNodeModulesPath(fileName string, keepTypesPrefix bool, cs tspath.CaseSensitivity) (string, bool) {
	after, ok := afterLastNodeModules(fileName, cs)
	if !ok {
		return "", false
	}
	packageName := packageNameFromSpecifier(after)
	if packageName == "" || strings.HasSuffix(packageName, "/") || strings.HasPrefix(packageName, "@") && !strings.Contains(packageName, "/") {
		return "", false
	}
	return normalizeTypesPackageName(packageName, keepTypesPrefix), true
}

func packageNameForResolvedImport(resolved *module.ResolvedModule, resolvedPath, originalPath, specifier string, internal bool, cs tspath.CaseSensitivity) string {
	keepTypesPrefix := strings.HasPrefix(specifier, "@types/")
	if pkg, ok := packageNameFromNodeModulesPath(resolvedPath, keepTypesPrefix, cs); ok {
		return pkg
	}
	if pkg, ok := packageNameFromNodeModulesPath(originalPath, keepTypesPrefix, cs); ok {
		return pkg
	}
	if (internal || resolved.IsExternalLibraryImport) && resolved.PackageId.Name != "" {
		return normalizeTypesPackageName(resolved.PackageId.Name, keepTypesPrefix)
	}
	if resolved.IsExternalLibraryImport {
		return packageNameFromSpecifier(specifier)
	}
	return ""
}

func (e *extractor) callSourceFor(node *ast.Node, currentFunction *functionState) callSource {
	if currentFunction != nil {
		if currentFunction.record == nil {
			path := e.relativePath(normalizeSlash(ast.GetSourceFileOfNode(node).FileName().AsString()))
			reason := currentFunction.reason
			if reason == "" {
				reason = "unsupported_context"
			}
			return callSource{path: path, reason: reason}
		}
		record := currentFunction.record
		return callSource{key: record.SemanticKey, name: record.Name, path: record.FilePath, owner: currentFunction}
	}
	relative := e.relativePath(normalizeSlash(ast.GetSourceFileOfNode(node).FileName().AsString()))
	return callSource{key: relative, name: relative, path: relative, module: true}
}

func (source callSource) siteKey() string {
	if source.reason != "" {
		return source.path + "::unsupported"
	}
	return source.key
}

// collectOpaqueImport records an import() or require() whose specifier is
// not a string literal.
func (e *extractor) collectOpaqueImport(node *ast.Node, owner *functionState, origin observationOrigin) {
	if !e.validateOrigin(origin, "collectOpaqueImport", node) {
		return
	}
	file := ast.GetSourceFileOfNode(node)
	if file == nil {
		return
	}
	fileName := normalizeSlash(file.FileName().AsString())
	if _, ok := e.primaryFiles[fileName]; !ok {
		return
	}
	fromPath := e.relativePath(fileName)
	semanticKey := e.registerSite(node, e.callSourceFor(node, owner))
	e.opaque = append(e.opaque, ImportOpaque{
		EntityID:    semanticKey,
		SemanticKey: semanticKey,
		FromPath:    fromPath,
		Range:       e.nodeLocation(file, node),
	})
}

// collectCall records one fact for a call or new expression: a call edge to
// a collected function, an external call, or an unresolved call.
func (e *extractor) collectCall(source callSource, node *ast.Node, origin observationOrigin) {
	if !e.validateOrigin(origin, "call", node) {
		return
	}
	site := e.recordRuntimeCall(source, node)
	if e.operations.arguments && site != "" {
		e.collectCallArguments(source, site, node)
	}
	if e.operations.callDeclarations && site != "" {
		e.collectCallDeclaration(node, site, origin)
	}
}

func (e *extractor) recordRuntimeCall(source callSource, node *ast.Node) string {
	file := ast.GetSourceFileOfNode(node)
	if file == nil {
		return ""
	}
	if _, ok := e.primaryFiles[normalizeSlash(file.FileName().AsString())]; !ok {
		return ""
	}
	semanticKey := e.registerSite(node, source)
	target, declaration := e.resolveCallTarget(node)
	location := e.nodeLocation(file, node)
	if target != nil && e.operations.moduleFiles != nil && !e.operations.moduleFiles[normalizeSlash(filepath.Join(e.workspaceRoot, filepath.FromSlash(target.FilePath)))] {
		return e.recordUnresolvedCall(source, node)
	}
	workspaceClass := e.constructedWorkspaceClass(node)
	if workspaceClass != nil && hasInstanceInitializer(workspaceClass) {
		return e.recordUnresolvedCall(source, node)
	}
	if target == nil {
		callee := e.calleeSymbol(node)
		if accessorSymbol(callee) {
			return e.recordUnresolvedCall(source, node)
		}
		declarationExternal := declaration != nil && e.isExternalDeclaration(declaration)
		if workspaceClass != nil && declarationExternal {
			callee = e.externalBaseClass(workspaceClass)
		}
		calleeExternal := callee != nil && e.isExternalSymbol(callee)
		if calleeExternal && (declarationExternal || declaration == nil) {
			if external, ok := e.externalCallFor(source, callee, declaration, location, semanticKey); ok {
				if e.invokesFunctionValue(node, external) {
					return e.recordUnresolvedCall(source, node)
				}
				e.externalCalls = append(e.externalCalls, external)
				e.collectEscapingCallbacks(source, file, node)
				return external.SemanticKey
			}
		}
		return e.recordUnresolvedCall(source, node)
	}
	e.calls = append(e.calls, CallEdge{
		EntityID:        semanticKey,
		SemanticKey:     semanticKey,
		FromSemanticKey: source.key,
		FromModule:      source.module,
		ToSemanticKey:   target.SemanticKey,
		FromName:        source.name,
		ToName:          target.Name,
		FromPath:        source.path,
		ToPath:          target.FilePath,
		Range:           location,
	})
	if e.operations.argumentBindings || e.operations.argumentFunctions {
		e.recordArgumentBindings(source, node, semanticKey, target)
	}
	return semanticKey
}

// invokesFunctionValue reports f.call(...) or f.apply(...) where f is not a
// collected function. The default library declares call and apply, but the
// function that runs is f, and lintai does not know it. When f is a
// collected function, the reference to f is an fn_ref.
func (e *extractor) invokesFunctionValue(node *ast.Node, external ExternalCall) bool {
	if external.Module != "lib" {
		return false
	}
	switch external.Name {
	case "CallableFunction.call", "CallableFunction.apply", "NewableFunction.call", "NewableFunction.apply", "Function.call", "Function.apply":
	default:
		return false
	}
	callee := ast.SkipParentheses(calleeOf(node))
	if !ast.IsPropertyAccessExpression(callee) {
		return true
	}
	receiver := ast.SkipParentheses(callee.Expression())
	if !ast.IsIdentifier(receiver) && !ast.IsPropertyAccessExpression(receiver) {
		return true
	}
	return e.certainBindingTarget(e.checker.GetSymbolAtLocation(receiver)) == nil
}

// collectEscapingCallbacks records only positive direct transfer evidence.
func (e *extractor) collectEscapingCallbacks(source callSource, file *ast.SourceFile, node *ast.Node) {
	if ast.IsTaggedTemplateExpression(node) {
		return
	}
	for _, argument := range node.Arguments() {
		value := ast.SkipOuterExpressions(argument, ast.OEKAll)
		if value == nil || ast.IsSpreadElement(value) {
			continue
		}
		inline := ast.IsFunctionExpressionOrArrowFunction(value)
		if !inline {
			t := e.checker.GetTypeAtLocation(value)
			if t == nil || t.Flags()&checker.TypeFlagsAnyOrUnknown != 0 {
				continue
			}
			t = e.checker.GetNonNullableType(t)
			if t == nil || t.Flags()&checker.TypeFlagsAnyOrUnknown != 0 || len(e.checker.GetSignaturesOfType(t, checker.SignatureKindCall)) == 0 {
				continue
			}
		}
		var target *functionDescriptor
		if inline {
			target = e.functionNodes[value]
		} else if ast.IsIdentifier(value) || ast.IsPropertyAccessExpression(value) {
			target = e.certainBindingTarget(e.checker.GetSymbolAtLocation(value))
		}
		site := e.registerSite(argument, source)
		evidence := FunctionEscape{Site: site, Unknown: target == nil}
		if target != nil {
			evidence.Target = target.SemanticKey
		}
		e.functionEscapes = append(e.functionEscapes, evidence)
		if evidence.Unknown && e.operations.parameterUses {
			e.recordParameterEscape(source, value, site)
		}
	}
}

// isPlainValue reports a literal, which is never a function.
func isPlainValue(node *ast.Node) bool {
	return isLiteralValue(node) || ast.IsObjectLiteralExpression(node) || ast.IsArrayLiteralExpression(node)
}

// isLiteralValue reports a literal that runs no code.
func isLiteralValue(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword:
		return true
	}
	return ast.IsLiteralExpression(node)
}

// createsFunctionValue reports inline function values and object-literal
// methods. A declaration by itself does not create a reference, and a
// directly invoked expression is represented by its call instead.
func createsFunctionValue(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil {
		return false
	}
	switch {
	case ast.IsMethodDeclaration(node), ast.IsGetAccessorDeclaration(node), ast.IsSetAccessorDeclaration(node):
		return ast.IsObjectLiteralExpression(parent)
	case ast.IsFunctionExpressionOrArrowFunction(node):
		return !isCallee(node)
	}
	return false
}

// recordFnRef records a reference from source to a collected function.
func (e *extractor) recordFnRef(source callSource, target *functionDescriptor, node *ast.Node) {
	semanticKey := e.registerSite(node, source)
	location := e.nodeLocation(ast.GetSourceFileOfNode(node), node)
	e.refs = append(e.refs, FnRef{
		EntityID:        semanticKey,
		SemanticKey:     semanticKey,
		FromSemanticKey: source.key,
		FromModule:      source.module,
		FromPath:        source.path,
		ToSemanticKey:   target.SemanticKey,
		ToPath:          target.FilePath,
		Range:           location,
	})
}

// recordUnresolvedCall records a call whose target is not known: a call
// through a callback, a function-typed value or an any-typed value.
func (e *extractor) recordUnresolvedCall(source callSource, node *ast.Node) string {
	semanticKey := e.registerSite(node, source)
	file := ast.GetSourceFileOfNode(node)
	e.unresolved = append(e.unresolved, CallUnresolved{
		EntityID: semanticKey, SemanticKey: semanticKey, FromSemanticKey: source.key,
		FromModule: source.module, FromPath: source.path, Range: e.nodeLocation(file, node),
	})
	if e.operations.parameterUses {
		e.recordParameterCall(source, node, semanticKey)
	}
	e.collectEscapingCallbacks(source, file, node)
	return semanticKey
}

// calleeSymbol returns the symbol of the value that a call calls: the
// symbol of an identifier or a property access, after alias resolution, or
// the base class of a super() call. It returns nil for other callees, for
// example an element access or the result of another call.
func (e *extractor) calleeSymbol(node *ast.Node) *ast.Symbol {
	callee := ast.SkipOuterExpressions(calleeOf(node), ast.OEKAll)
	var symbol *ast.Symbol
	switch {
	case callee.Kind == ast.KindSuperKeyword:
		if t := e.checker.GetTypeAtLocation(callee); t != nil {
			symbol = t.Symbol()
		}
	case ast.IsIdentifier(callee), ast.IsPropertyAccessExpression(callee):
		symbol = e.checker.GetSymbolAtLocation(callee)
	}
	if symbol != nil && symbol.Flags()&ast.SymbolFlagsAlias != 0 {
		symbol = e.checker.SkipAlias(symbol)
	}
	return symbol
}

// isExternalDeclaration reports a declaration outside the workspace source
// files: in the default library, in a package or in a declaration file.
func (e *extractor) isExternalDeclaration(declaration *ast.Node) bool {
	file := ast.GetSourceFileOfNode(declaration)
	if file == nil {
		return false
	}
	return e.fileInfo(file).class != fileWorkspaceSource
}

// isExternalSymbol reports a symbol whose declarations are all external.
func (e *extractor) isExternalSymbol(symbol *ast.Symbol) bool {
	declarations := symbol.Declarations()
	if len(declarations) == 0 {
		return false
	}
	for _, declaration := range declarations {
		if !e.isExternalDeclaration(declaration) {
			return false
		}
	}
	return true
}

// constructedWorkspaceClass returns the class declaration for a new
// expression or super() call of a workspace class that has no constructor
// of its own. The checker resolves such a call to the constructor of a
// base class, or to no declaration when no class in the chain has one.
func (e *extractor) constructedWorkspaceClass(node *ast.Node) *ast.Node {
	if !ast.IsNewExpression(node) && ast.SkipParentheses(calleeOf(node)).Kind != ast.KindSuperKeyword {
		return nil
	}
	symbol := e.calleeSymbol(node)
	if symbol == nil || symbol.Flags()&ast.SymbolFlagsClass == 0 {
		return nil
	}
	var class *ast.Node
	for _, declaration := range symbol.Declarations() {
		if ast.GetSourceFileOfNode(declaration) == nil || e.isExternalDeclaration(declaration) {
			return nil
		}
		if ast.IsClassLike(declaration) {
			class = declaration
		}
	}
	if class == nil || ast.GetFirstConstructorWithBody(class) != nil {
		return nil
	}
	return class
}

// externalBaseClass returns the first class outside the workspace in the
// base class chain of a workspace class, or nil.
func (e *extractor) externalBaseClass(class *ast.Node) *ast.Symbol {
	for range 32 {
		heritage := ast.GetClassExtendsHeritageElement(class)
		if heritage == nil {
			return nil
		}
		symbol := e.checker.GetSymbolAtLocation(heritage.Expression())
		if symbol != nil && symbol.Flags()&ast.SymbolFlagsAlias != 0 {
			symbol = e.checker.SkipAlias(symbol)
		}
		if symbol == nil {
			return nil
		}
		if e.isExternalSymbol(symbol) {
			return symbol
		}
		class = nil
		for _, declaration := range symbol.Declarations() {
			if ast.IsClassLike(declaration) {
				class = declaration
			}
		}
		if class == nil {
			return nil
		}
	}
	return nil
}

// hasInstanceInitializer reports a class with an instance property whose
// initializer can run code. The initializer runs on construction, but a
// class without a constructor has no function to attribute it to, so the
// construction is a call that lintai cannot follow. A function or a literal
// initializer runs no code.
func hasInstanceInitializer(class *ast.Node) bool {
	for _, member := range class.Members() {
		if !ast.IsPropertyDeclaration(member) || ast.IsStatic(member) || member.Initializer() == nil {
			continue
		}
		value := ast.SkipOuterExpressions(member.Initializer(), ast.OEKAll)
		if ast.IsFunctionExpressionOrArrowFunction(value) || isLiteralValue(value) {
			continue
		}
		return true
	}
	return false
}

// matchFnRef records a reference to a collected function as a value: an
// identifier or a property name that resolves to the function, outside the
// callee of a call or new expression, a declaration name, an import or
// export, an assignment target and a type position.
func (e *extractor) matchFnRef(node *ast.Node, currentFunction *functionState, origin observationOrigin) {
	if e.operations.visits != nil {
		e.operations.visits.matchFnRef++
	}
	if !e.validateOrigin(origin, "matchFnRef", node) {
		return
	}
	parent := node.Parent
	if parent == nil {
		return
	}
	var symbol *ast.Symbol
	reference := node
	switch {
	case ast.IsShorthandPropertyAssignment(parent) && parent.Name() == node:
		symbol = e.checker.GetShorthandAssignmentValueSymbol(parent)
	case ast.IsPropertyAccessExpression(parent) && parent.Name() == node:
		reference = parent
		symbol = e.checker.GetSymbolAtLocation(node)
	case ast.IsJsxTagName(node):
		symbol = e.checker.GetSymbolAtLocation(node)
	default:
		if !ast.IsExpressionNode(node) || ast.IsDeclarationName(node) {
			return
		}
		symbol = e.checker.GetSymbolAtLocation(node)
	}
	if symbol == nil || ast.IsPartOfTypeQuery(node) || ast.IsPartOfTypeNode(node) || isCallee(reference) || ast.IsAssignmentTarget(reference) {
		return
	}
	for ancestor := parent; ancestor != nil; ancestor = ancestor.Parent {
		switch ancestor.Kind {
		case ast.KindImportDeclaration, ast.KindExportDeclaration, ast.KindImportEqualsDeclaration:
			return
		}
		if ast.IsStatement(ancestor) || ast.IsFunctionLike(ancestor) {
			break
		}
	}
	target := e.lookupFunction(symbol)
	if target == nil {
		return
	}
	e.recordFnRef(e.callSourceFor(reference, currentFunction), target, reference)
}

// isCallee reports the callee of a call, new or tagged template expression,
// through transparent wrappers.
func isCallee(node *ast.Node) bool {
	for node.Parent != nil && ast.IsOuterExpression(node.Parent, ast.OEKAll) && node.Parent.Expression() == node {
		node = node.Parent
	}
	parent := node.Parent
	return parent != nil && (ast.IsCallExpression(parent) || ast.IsNewExpression(parent) || ast.IsTaggedTemplateExpression(parent)) && calleeOf(parent) == node
}

// calleeOf returns the callee of a call, new or tagged template expression.
func calleeOf(node *ast.Node) *ast.Node {
	if ast.IsTaggedTemplateExpression(node) {
		return node.AsTaggedTemplateExpression().Tag
	}
	return node.Expression()
}

func calleeNameNode(node *ast.Node) *ast.Node {
	callee := ast.SkipParentheses(calleeOf(node))
	if ast.IsPropertyAccessExpression(callee) {
		return callee.Name().AsNode()
	}
	return callee
}

// resolveCallTarget uses the value being called, not the signature alone, to
// identify a workspace function. A signature can describe a mutable binding
// or just one branch of a conditional expression.
func (e *extractor) resolveCallTarget(node *ast.Node) (*functionDescriptor, *ast.Node) {
	expression := ast.SkipOuterExpressions(calleeOf(node), ast.OEKAll)
	if expression != nil && ast.IsFunctionExpressionOrArrowFunction(expression) {
		if target := e.lookupFunction(expression); target != nil {
			return target, nil
		}
	}
	// Other expression forms, including conditionals, do not identify one
	// runtime value even when the checker selects a particular signature.
	if expression == nil || !(ast.IsIdentifier(expression) || ast.IsPropertyAccessExpression(expression) || expression.Kind == ast.KindSuperKeyword) {
		return nil, nil
	}
	symbol := e.calleeSymbol(node)
	if symbol != nil && !e.isExternalSymbol(symbol) && mutableFunctionBinding(symbol) {
		return nil, nil
	}
	if target := e.certainBindingTarget(symbol); target != nil {
		return target, nil
	}
	var declaration *ast.Node
	if signature := e.checker.GetResolvedSignature(node); signature != nil {
		declaration = signature.Declaration()
		// The signature of a class value identifies its constructor, including
		// an inherited constructor. Other function-valued signatures do not.
		if symbol != nil && symbol.Flags()&ast.SymbolFlagsClass != 0 && declaration != nil && ast.IsConstructorDeclaration(declaration) {
			if target := e.lookupFunction(declaration); target != nil {
				return target, nil
			}
		}
	}
	return nil, declaration
}

// A variable initializer or writable property does not fix the function
// value at a later use. Aliases are resolved before making this decision.
func mutableFunctionBinding(symbol *ast.Symbol) bool {
	for _, declaration := range symbol.Declarations() {
		if ast.IsVariableDeclaration(declaration) && !ast.IsVarConst(declaration) || ast.IsPropertyDeclaration(declaration) || ast.IsPropertyAssignment(declaration) {
			return true
		}
	}
	return false
}

func accessorSymbol(symbol *ast.Symbol) bool {
	return symbol != nil && (symbol.Flags()&ast.SymbolFlagsAccessor != 0 || slices.ContainsFunc(symbol.Declarations(), func(declaration *ast.Node) bool {
		return ast.IsGetAccessorDeclaration(declaration) || ast.IsSetAccessorDeclaration(declaration)
	}))
}

func (e *extractor) certainBindingTarget(symbol *ast.Symbol) *functionDescriptor {
	if symbol == nil {
		return nil
	}
	if symbol.Flags()&ast.SymbolFlagsAlias != 0 {
		symbol = e.checker.SkipAlias(symbol)
	}
	if symbol == nil || accessorSymbol(symbol) || mutableFunctionBinding(symbol) {
		return nil
	}
	return e.lookupFunction(symbol)
}

// externalCallFor returns the external call for a call of callee, a symbol
// that is declared in the default library, in a package or in a declaration
// file. decl is the declaration of the resolved signature, or else of the
// callee.
func (e *extractor) externalCallFor(source callSource, callee *ast.Symbol, decl *ast.Node, location SourceLocation, semanticKey string) (ExternalCall, bool) {
	if decl == nil {
		decl = callee.Declarations()[0]
	}
	originKind, moduleName := e.externalModule(decl)
	name := qualifiedSymbolName(decl.Symbol())
	if name == "" && callee != nil {
		name = qualifiedSymbolName(callee)
	}
	if moduleName == "" || name == "" {
		return ExternalCall{}, false
	}
	return ExternalCall{
		EntityID:        semanticKey,
		SemanticKey:     semanticKey,
		FromSemanticKey: source.key,
		FromModule:      source.module,
		FromPath:        source.path,
		Module:          moduleName,
		OriginKind:      originKind,
		Name:            name,
		Range:           location,
	}, true
}

// externalModuleName names the module that declares an external
// declaration: the name of an enclosing declare module "x" block, "lib" for
// the default library, the package name for node_modules, or the
// workspace-relative path of a declaration file. It returns "" for
// declarations in workspace source files.
func (e *extractor) externalModuleName(decl *ast.Node) string {
	_, name := e.externalModule(decl)
	return name
}

// Origin kinds of a declaration. The name of a declare module block can be
// "lib" or a workspace path, so the name alone does not tell origins apart.
const (
	OriginKindLib             = "lib"
	OriginKindPackage         = "package"
	OriginKindAmbientModule   = "ambient_module"
	OriginKindDeclarationFile = "declaration_file"
	OriginKindSourceFile      = "source_file"
)

// externalModule returns the origin kind and the externalModuleName of a
// declaration, or "" and "" for a declaration in a workspace source file.
func (e *extractor) externalModule(decl *ast.Node) (string, string) {
	for parent := decl.Parent; parent != nil; parent = parent.Parent {
		if ast.IsModuleDeclaration(parent) && ast.IsStringLiteral(parent.Name()) {
			return OriginKindAmbientModule, parent.Name().Text()
		}
	}
	file := ast.GetSourceFileOfNode(decl)
	if file == nil {
		return "", ""
	}
	info := e.fileInfo(file)
	switch info.class {
	case fileLib:
		return OriginKindLib, "lib"
	case filePackage:
		if info.packageName != "" {
			return OriginKindPackage, info.packageName
		}
		return OriginKindDeclarationFile, info.physical
	case fileWorkspaceSource:
		return "", ""
	default:
		return OriginKindDeclarationFile, info.physical
	}
}

// qualifiedSymbolName returns the name of a symbol with the names of its
// containing classes, interfaces and namespaces, for example "JSON.parse"
// or "Set.add". It returns "" for a symbol with an internal name, such as a
// call signature.
func qualifiedSymbolName(symbol *ast.Symbol) string {
	if symbol == nil || isInternalSymbolName(symbol.Name()) {
		return ""
	}
	parts := []string{symbol.Name()}
	for parent := symbol.Parent(); parent != nil; parent = parent.Parent() {
		name := parent.Name()
		if name == "" || strings.HasPrefix(name, "\"") || isInternalSymbolName(name) {
			break
		}
		parts = append([]string{name}, parts...)
	}
	return strings.Join(parts, ".")
}

func isInternalSymbolName(name string) bool {
	return strings.HasPrefix(name, ast.InternalSymbolNamePrefix)
}

// moduleDirectives returns the directive prologue of a file, for example
// "use client".
func (e *extractor) moduleDirectives(file *ast.SourceFile, relative string) []ModuleDirective {
	result := make([]ModuleDirective, 0)
	for _, statement := range file.Statements.Nodes {
		if !ast.IsPrologueDirective(statement) {
			break
		}
		expression := statement.Expression()
		text := expression.Text()
		semanticKey := e.registerSite(expression, callSource{path: relative, key: relative, module: true})
		result = append(result, ModuleDirective{
			EntityID:    semanticKey,
			SemanticKey: semanticKey,
			FilePath:    relative,
			Text:        text,
			Range:       e.nodeLocation(file, expression),
		})
	}
	return result
}

// moduleParseError returns the first syntax error of a file.
func (e *extractor) moduleParseError(file *ast.SourceFile, relative string) (ParseError, bool) {
	diagnostics := file.Diagnostics()
	if len(diagnostics) == 0 {
		return ParseError{}, false
	}
	first := diagnostics[0]
	for _, diagnostic := range diagnostics[1:] {
		if diagnostic.Pos() < first.Pos() || diagnostic.Pos() == first.Pos() && (diagnostic.End()-diagnostic.Pos() < first.End()-first.Pos() || diagnostic.End()-diagnostic.Pos() == first.End()-first.Pos() && diagnostic.Code() < first.Code()) {
			first = diagnostic
		}
	}
	semanticKey := e.sourceRangeID("site", "site-v1", file, "parse_error", first.Pos(), first.End())
	if e.sites == nil {
		e.sites = make(map[string]SourceSite)
	}
	e.sites[semanticKey] = SourceSite{ID: semanticKey, File: relative, Owner: moduleID(relative), Range: e.location(file, first.Pos(), first.End())}
	if e.tracking == nil {
		e.tracking = make(map[string]TrackingSupport)
	}
	start, end := max(0, first.Pos()), min(len(file.Text()), first.End())
	if start > len(file.Text()) {
		start = len(file.Text())
	}
	if end <= start {
		end = min(len(file.Text()), start+120)
	}
	preview := strings.TrimSpace(file.Text()[start:end])
	if line, _, found := strings.Cut(preview, "\n"); found {
		preview = line
	}
	if len(preview) > 120 {
		preview = preview[:120]
	}
	description := "parse error"
	if preview != "" {
		description += fmt.Sprintf(": %q", preview)
	}
	e.tracking[semanticKey] = TrackingSupport{Description: description}
	return ParseError{
		EntityID:    semanticKey,
		SemanticKey: semanticKey,
		FilePath:    relative,
		Message:     first.String(),
		Range:       e.location(file, first.Pos(), first.End()),
	}, true
}

func (e *extractor) lookupFunction(value any) *functionDescriptor {
	switch typed := value.(type) {
	case *ast.Node:
		if typed == nil {
			return nil
		}
		if record := e.functionNodes[typed]; record != nil {
			return record
		}
		if record := e.functionKeys[nodeKey(typed)]; record != nil {
			return record
		}
		if symbol := typed.Symbol(); symbol != nil {
			return e.functionSyms[symbol]
		}
	case *ast.Symbol:
		if typed == nil {
			return nil
		}
		// Try the symbol as-is and then its fully-resolved alias.
		candidates := []*ast.Symbol{typed}
		if typed.Flags()&ast.SymbolFlagsAlias != 0 {
			if resolved := e.checker.SkipAlias(typed); resolved != nil && resolved != typed {
				candidates = append(candidates, resolved)
			}
		}
		for _, symbol := range candidates {
			if record := e.functionSyms[symbol]; record != nil {
				return record
			}
			if symbol.ValueDeclaration() != nil {
				if record := e.functionNodes[symbol.ValueDeclaration()]; record != nil {
					return record
				}
				if record := e.functionKeys[nodeKey(symbol.ValueDeclaration())]; record != nil {
					return record
				}
			}
			for _, decl := range symbol.Declarations() {
				if record := e.functionNodes[decl]; record != nil {
					return record
				}
				if record := e.functionKeys[nodeKey(decl)]; record != nil {
					return record
				}
			}
		}
	}
	return nil
}

func (e *extractor) collectTypeRef(nameNode *ast.Node, rangeNode *ast.Node, owner *functionState, origin observationOrigin) {
	if !e.validateOrigin(origin, "collectTypeRef", rangeNode) {
		return
	}
	if nameNode == nil || rangeNode == nil {
		return
	}
	file := ast.GetSourceFileOfNode(nameNode)
	if file == nil {
		return
	}
	fileName := normalizeSlash(file.FileName().AsString())
	if _, ok := e.primaryFiles[fileName]; !ok {
		return
	}
	name := qualifiedName(nameNode)
	if name == "" {
		return
	}
	location := e.nodeLocation(file, rangeNode)
	semanticKey := e.registerSite(rangeNode, e.callSourceFor(rangeNode, owner))
	e.typeRefs = append(e.typeRefs, TypeRef{
		EntityID:    semanticKey,
		SemanticKey: semanticKey,
		Name:        name,
		FilePath:    location.File,
		TargetPath:  e.resolveTypeTargetPath(nameNode),
		Range:       location,
	})
}

func (e *extractor) isExportedFunction(node *ast.Node, meta *functionMeta) bool {
	if ast.GetCombinedModifierFlags(meta.namingSource)&ast.ModifierFlagsExport != 0 {
		return true
	}
	for _, lookupNode := range meta.lookupNodes {
		if lookupNode == nil {
			continue
		}
		if symbol := lookupNode.Symbol(); e.isExportedSymbol(symbol) {
			return true
		}
	}
	return e.isExportedSymbol(node.Symbol())
}

func (e *extractor) isExportedSymbol(symbol *ast.Symbol) bool {
	if symbol == nil {
		return false
	}
	if symbol.ExportSymbol() != nil {
		return true
	}
	exportSymbol := e.checker.GetExportSymbolOfSymbol(symbol)
	return exportSymbol != nil && exportSymbol != symbol
}

// functionTypes records the type facts of the return type and the
// parameter types of a function and returns their type IDs.
func (e *extractor) functionTypes(node *ast.Node, origin observationOrigin) (string, []string) {
	started := time.Now()
	defer func() { e.timing.types += time.Since(started) }()
	returnType := ""
	if signature := e.checker.GetSignatureFromDeclaration(node); signature != nil {
		returnType = e.emitFunctionType(e.checker.GetReturnTypeOfSignature(signature), origin)
	}
	parameters := node.Parameters()
	parameterTypes := make([]string, 0, len(parameters))
	for _, parameter := range parameters {
		if parameter != nil && ast.IsThisParameter(parameter.AsNode()) {
			continue
		}
		if parameter == nil {
			parameterTypes = append(parameterTypes, "")
			continue
		}
		parameterTypes = append(parameterTypes, e.emitFunctionType(e.checker.GetTypeAtLocation(parameter.AsNode()), origin))
	}
	return returnType, parameterTypes
}

func (e *extractor) renderTypeText(t *checker.Type, enclosing *ast.Node) string {
	if t == nil {
		return ""
	}
	return e.checker.TypeToStringEx(
		t,
		enclosing,
		checker.TypeFormatFlagsNoTruncation|checker.TypeFormatFlagsUseAliasDefinedOutsideCurrentScope,
		nil,
	)
}

// extractImportedSymbols returns the bindings that an import declaration,
// a re-export or an import-equals declaration introduces. For a re-export,
// the names are the names that the target module exports.
func extractImportedSymbols(node *ast.Node, isTypeOnly bool) ([]ImportedSymbol, bool, bool, bool) {
	switch {
	case ast.IsExportDeclaration(node):
		return extractReexportedSymbols(node, isTypeOnly)
	case ast.IsImportEqualsDeclaration(node):
		return []ImportedSymbol{{Name: node.Name().Text(), Kind: "namespace", IsTypeOnly: isTypeOnly}}, false, true, false
	case !ast.IsImportDeclaration(node):
		return nil, false, false, false
	}
	decl := node.AsImportDeclaration()
	if decl.ImportClause == nil {
		return nil, false, false, false
	}
	clause := decl.ImportClause.AsImportClause()
	if clause == nil {
		return nil, false, false, false
	}

	symbols := make([]ImportedSymbol, 0, 4)
	hasDefaultImport := false
	hasNamespaceImport := false
	hasNamedImports := false

	if name := clause.Name(); name != nil {
		hasDefaultImport = true
		symbols = append(symbols, ImportedSymbol{
			Name:       name.Text(),
			Kind:       "default",
			IsTypeOnly: isTypeOnly,
		})
	}
	if clause.NamedBindings == nil {
		return symbols, hasDefaultImport, hasNamespaceImport, hasNamedImports
	}

	switch clause.NamedBindings.Kind {
	case ast.KindNamespaceImport:
		hasNamespaceImport = true
		if name := clause.NamedBindings.Name(); name != nil {
			symbols = append(symbols, ImportedSymbol{
				Name:       name.Text(),
				Kind:       "namespace",
				IsTypeOnly: clause.NamedBindings.IsTypeOnly(),
			})
		}
	case ast.KindNamedImports:
		hasNamedImports = true
		for _, specifier := range clause.NamedBindings.Elements() {
			if specifier == nil || specifier.Name() == nil {
				continue
			}
			symbols = append(symbols, ImportedSymbol{
				Name:       specifier.Name().Text(),
				Kind:       "named",
				IsTypeOnly: specifier.IsTypeOnly() || isTypeOnly,
			})
		}
	}
	return symbols, hasDefaultImport, hasNamespaceImport, hasNamedImports
}

func extractReexportedSymbols(node *ast.Node, isTypeOnly bool) ([]ImportedSymbol, bool, bool, bool) {
	clause := node.AsExportDeclaration().ExportClause
	if clause == nil {
		return nil, false, false, false
	}
	if clause.Kind == ast.KindNamespaceExport {
		return []ImportedSymbol{{Name: clause.Name().Text(), Kind: "namespace", IsTypeOnly: isTypeOnly}}, false, true, false
	}
	symbols := make([]ImportedSymbol, 0, 4)
	for _, specifier := range clause.Elements() {
		if specifier == nil || specifier.Name() == nil {
			continue
		}
		nameNode := specifier.Name()
		if property := specifier.PropertyName(); property != nil {
			nameNode = property
		}
		symbols = append(symbols, ImportedSymbol{
			Name:       nameNode.Text(),
			Kind:       "named",
			IsTypeOnly: specifier.IsTypeOnly() || isTypeOnly,
		})
	}
	return symbols, false, false, len(symbols) > 0
}

func (e *extractor) resolveTypeTargetPath(nameNode *ast.Node) string {
	seen := map[*ast.Symbol]struct{}{}
	queue := make([]*ast.Symbol, 0, 4)
	enqueue := func(symbol *ast.Symbol) {
		if symbol == nil {
			return
		}
		if _, ok := seen[symbol]; ok {
			return
		}
		seen[symbol] = struct{}{}
		queue = append(queue, symbol)
	}

	e.enqueueTypeReferenceSymbols(nameNode, enqueue)
	if typ := e.checker.GetTypeAtLocation(nameNode); typ != nil {
		enqueue(typ.Symbol())
	}

	for len(queue) > 0 {
		symbol := queue[0]
		queue = queue[1:]

		if symbol.Flags()&ast.SymbolFlagsAlias != 0 {
			if aliased := e.checker.GetAliasedSymbol(symbol); aliased != nil && aliased != symbol {
				if path := e.symbolTargetPath(aliased); path != "" {
					return path
				}
				enqueue(aliased)
			}
			if immediate := e.checker.GetImmediateAliasedSymbol(symbol); immediate != nil && immediate != symbol {
				if path := e.symbolTargetPath(immediate); path != "" {
					return path
				}
				enqueue(immediate)
			}
		}
		exportSymbol := e.checker.GetExportSymbolOfSymbol(symbol)
		if exportSymbol != nil && exportSymbol != symbol {
			enqueue(exportSymbol)
		}
		if declaredType := e.checker.GetDeclaredTypeOfSymbol(symbol); declaredType != nil {
			enqueue(declaredType.Symbol())
		}
		if path := e.symbolTargetPath(symbol); path != "" {
			return path
		}
	}

	return ""
}

func (e *extractor) enqueueTypeReferenceSymbols(nameNode *ast.Node, enqueue func(*ast.Symbol)) {
	if nameNode == nil {
		return
	}

	enqueue(e.checker.GetSymbolAtLocation(nameNode))

	switch {
	case ast.IsIdentifier(nameNode), ast.IsPrivateIdentifier(nameNode):
		enqueue(e.checker.GetResolvedSymbol(nameNode))
	case ast.IsQualifiedName(nameNode):
		right := nameNode.AsQualifiedName().Right.AsNode()
		enqueue(e.checker.GetSymbolAtLocation(right))
		enqueue(e.checker.GetResolvedSymbol(right))
	case ast.IsPropertyAccessExpression(nameNode):
		right := nameNode.AsPropertyAccessExpression().Name().AsNode()
		enqueue(e.checker.GetSymbolAtLocation(right))
		enqueue(e.checker.GetResolvedSymbol(right))
	}
}

func (e *extractor) symbolTargetPath(symbol *ast.Symbol) string {
	if symbol == nil || symbol.Flags()&ast.SymbolFlagsAlias != 0 {
		return ""
	}
	if path := e.nodeTargetPath(symbol.ValueDeclaration()); path != "" {
		return path
	}
	for _, decl := range symbol.Declarations() {
		if path := e.nodeTargetPath(decl); path != "" {
			return path
		}
	}
	return ""
}

func (e *extractor) nodeTargetPath(node *ast.Node) string {
	if node == nil {
		return ""
	}
	info := e.fileInfo(ast.GetSourceFileOfNode(node))
	if info.class == fileWorkspaceSource || info.class == fileWorkspaceDeclaration {
		return info.physical
	}
	return ""
}

func (e *extractor) moduleRange(file *ast.SourceFile) SourceLocation {
	return e.location(file, 0, len(file.Text()))
}

// nodeLocation returns the range of a node from its first token, without
// the leading trivia.
func (e *extractor) nodeLocation(file *ast.SourceFile, node *ast.Node) SourceLocation {
	return e.location(file, scanner.GetTokenPosOfNode(node, file, false), node.End())
}

func (e *extractor) location(file *ast.SourceFile, start int, end int) SourceLocation {
	relative := e.locationFile(file)
	e.sourceDigest(file)
	if start < 0 || end < 0 {
		return SourceLocation{
			File:        relative,
			StartLine:   1,
			StartColumn: 1,
			EndLine:     1,
			EndColumn:   1,
		}
	}
	if end < start {
		end = start
	}
	lineStarts := file.ECMALineMap()
	startLine, startOffset := core.PositionToLineAndByteOffset(start, lineStarts)
	endLine, endOffset := core.PositionToLineAndByteOffset(end, lineStarts)
	return SourceLocation{
		File:        relative,
		StartLine:   startLine + 1,
		StartColumn: utf16Column(file.Text(), lineStarts, startLine, startOffset),
		EndLine:     endLine + 1,
		EndColumn:   utf16Column(file.Text(), lineStarts, endLine, endOffset),
	}
}

type fileClass uint8

const (
	fileWorkspaceSource      fileClass = iota + 1 // inside the real root, not .d.ts, no node_modules below the root
	fileWorkspaceDeclaration                      // .d.ts inside the real root, no node_modules below the root
	filePackage                                   // node_modules segment (below the root when inside it)
	fileLib                                       // default library
	fileOutside                                   // outside the root, not under node_modules
)

type fileInfo struct {
	class       fileClass
	physical    string // workspace-relative real path (../... when outside the root, or normalized absolute when no relative path exists)
	packageName string // for filePackage: from the raw path, root-relative when inside the root
}

// sourceFilePath holds the path forms and cached ownership classification of a
// source file.
type sourceFilePath struct {
	relative       string
	quotedIdentity string
	info           fileInfo
}

func (e *extractor) sourceFilePath(file *ast.SourceFile) *sourceFilePath {
	entry, ok := e.sourceFilePaths[file]
	if !ok {
		name := file.FileName().AsString()
		entry = &sourceFilePath{quotedIdentity: jsonQuote(e.canonicalFileIdentity(name))}
		if _, primary := e.primaryFiles[normalizeSlash(name)]; primary {
			entry.relative = e.relativePath(name)
		}
		if e.sourceFilePaths == nil {
			e.sourceFilePaths = make(map[*ast.SourceFile]*sourceFilePath)
		}
		e.sourceFilePaths[file] = entry
	}
	return entry
}

func (e *extractor) locationFile(file *ast.SourceFile) string {
	entry := e.sourceFilePath(file)
	if entry.relative != "" {
		return entry.relative
	}
	entry.relative = e.fileInfo(file).physical
	return entry.relative
}

func (e *extractor) fileInfo(file *ast.SourceFile) fileInfo {
	if file == nil {
		return fileInfo{}
	}
	entry := e.sourceFilePath(file)
	if entry.info.class == 0 {
		entry.info = e.classifyPath(file.FileName().AsString(), file.IsDeclarationFile, e.program.IsSourceFileDefaultLibrary(file.PathKey()))
	}
	return entry.info
}

func (e *extractor) classifyPath(rawPath string, isDeclaration bool, isDefaultLib bool) fileInfo {
	rawPath = normalizeSlash(rawPath)
	if isDefaultLib {
		return fileInfo{class: fileLib, physical: e.relativePath(rawPath)}
	}
	cs := e.host.FS().CaseSensitivity()
	realRoot := e.realRoot()
	realPath := e.realPath(rawPath)
	realRest, inside := trimRoot(realRoot, realPath, cs)
	if !inside {
		realRest = realPath
	}
	physical := tspath.GetRelativePathFromDirectory(realRoot, realPath, cs)
	if physical == "" {
		physical = "."
	}
	if hasNodeModulesSegment(realRest, cs) {
		pkg, ok := packageNameFromNodeModulesPath(e.trimWorkspaceRoot(rawPath), false, cs)
		if !ok {
			pkg, _ = packageNameFromNodeModulesPath(realRest, false, cs)
		}
		return fileInfo{class: filePackage, physical: physical, packageName: pkg}
	}
	if !inside {
		return fileInfo{class: fileOutside, physical: physical}
	}
	if isDeclaration {
		return fileInfo{class: fileWorkspaceDeclaration, physical: physical}
	}
	return fileInfo{class: fileWorkspaceSource, physical: physical}
}

func (e *extractor) realRoot() string {
	if e.realWorkspaceRoot == "" {
		e.realWorkspaceRoot = e.realPath(e.workspaceRoot)
	}
	return e.realWorkspaceRoot
}

func (e *extractor) realPath(path string) string {
	return normalizeSlash(e.host.FS().Realpath(tspath.RootedPathFromAbsolute(path)).AsString())
}

func (e *extractor) trimWorkspaceRoot(path string) string {
	cs := e.host.FS().CaseSensitivity()
	if rest, ok := trimRoot(e.workspaceRoot, path, cs); ok {
		return rest
	}
	if rest, ok := trimRoot(e.realRoot(), path, cs); ok {
		return rest
	}
	return normalizeSlash(path)
}

func trimRoot(root, path string, cs tspath.CaseSensitivity) (string, bool) {
	if root == "" || path == "" {
		return "", false
	}
	root = strings.TrimSuffix(normalizeSlash(root), "/")
	path = normalizeSlash(path)
	rootKey := normalizeSlash(cs.PathKey(tspath.RootedPath(root)).AsString())
	pathKey := normalizeSlash(cs.PathKey(tspath.RootedPath(path)).AsString())
	if !isWithinRoot(rootKey, pathKey) {
		return "", false
	}
	if rest, ok := cs.TrimPrefix(path, root); ok {
		return rest, true
	}
	return strings.TrimPrefix(pathKey, rootKey), true
}

func (e *extractor) relativePath(fileName string) string {
	relative, err := filepath.Rel(filepath.FromSlash(e.workspaceRoot), filepath.FromSlash(fileName))
	if err != nil {
		return normalizeSlash(fileName)
	}
	return filepath.ToSlash(relative)
}

func functionMetaForNode(node *ast.Node) *functionMeta {
	switch {
	case ast.IsFunctionDeclaration(node):
		name := node.Name()
		if name == nil {
			if !ast.HasSyntacticModifier(node, ast.ModifierFlagsDefault) {
				return nil
			}
			return &functionMeta{
				localName:    "default",
				kind:         "function",
				nameNode:     node,
				lookupNodes:  []*ast.Node{node},
				namingSource: node,
				exported:     true,
			}
		}
		nameNode := name.AsNode()
		return &functionMeta{
			localName:    name.Text(),
			kind:         "function",
			nameNode:     nameNode,
			lookupNodes:  []*ast.Node{node, nameNode},
			namingSource: node,
		}
	case ast.IsConstructorDeclaration(node):
		return &functionMeta{
			localName:    "constructor",
			kind:         "constructor",
			nameNode:     node,
			lookupNodes:  []*ast.Node{node},
			namingSource: node,
		}
	case ast.IsMethodDeclaration(node):
		name := node.Name()
		if name == nil {
			return nil
		}
		nameNode := name.AsNode()
		return &functionMeta{
			localName:    propertyNameText(nameNode),
			kind:         "method",
			nameNode:     nameNode,
			lookupNodes:  []*ast.Node{node, nameNode},
			namingSource: node,
		}
	case ast.IsGetAccessorDeclaration(node), ast.IsSetAccessorDeclaration(node):
		name := node.Name()
		if name == nil {
			return nil
		}
		kind := "get_accessor"
		if ast.IsSetAccessorDeclaration(node) {
			kind = "set_accessor"
		}
		nameNode := name.AsNode()
		return &functionMeta{
			localName:    propertyNameText(nameNode),
			kind:         kind,
			nameNode:     nameNode,
			lookupNodes:  []*ast.Node{node},
			namingSource: node,
		}
	case ast.IsFunctionExpression(node):
		return expressionFunctionMeta(node, "function_expression")
	case ast.IsArrowFunction(node):
		return expressionFunctionMeta(node, "arrow_function")
	default:
		return nil
	}
}

func expressionFunctionMeta(node *ast.Node, kind string) *functionMeta {
	if binding := expressionFunctionBinding(node, node, kind); binding != nil {
		return binding
	}
	name := node.Name()
	if name == nil {
		return nil
	}
	nameNode := name.AsNode()
	return &functionMeta{
		localName:    name.Text(),
		kind:         kind,
		nameNode:     nameNode,
		namingSource: node,
		lookupNodes:  []*ast.Node{node, nameNode},
	}
}

func expressionFunctionBinding(node, expression *ast.Node, kind string) *functionMeta {
	parent := expression.Parent
	if parent == nil {
		return nil
	}
	if ast.IsVariableDeclaration(parent) && parent.Initializer() == expression && parent.Name() != nil && ast.IsIdentifier(parent.Name()) {
		nameNode := parent.Name().AsNode()
		return &functionMeta{
			localName:    parent.Name().Text(),
			kind:         kind,
			nameNode:     nameNode,
			namingSource: parent,
			lookupNodes:  []*ast.Node{node, parent, nameNode},
		}
	}
	if ast.IsPropertyAssignment(parent) && parent.Initializer() == expression && parent.Name() != nil {
		nameNode := parent.Name().AsNode()
		return &functionMeta{
			localName:    propertyNameText(nameNode),
			kind:         kind,
			nameNode:     nameNode,
			namingSource: parent,
			lookupNodes:  []*ast.Node{node, parent, nameNode},
		}
	}
	if ast.IsPropertyDeclaration(parent) && parent.Initializer() == expression && parent.Name() != nil {
		nameNode := parent.Name().AsNode()
		return &functionMeta{
			localName:    propertyNameText(nameNode),
			kind:         kind,
			nameNode:     nameNode,
			namingSource: parent,
			lookupNodes:  []*ast.Node{node, parent, nameNode},
		}
	}
	if ast.IsExportAssignment(parent) && parent.AsExportAssignment().Expression == expression && !parent.AsExportAssignment().IsExportEquals && (node.Name() == nil || expression != node) {
		return &functionMeta{
			localName:    "default",
			kind:         kind,
			nameNode:     node,
			namingSource: parent,
			lookupNodes:  []*ast.Node{node, parent},
			exported:     true,
		}
	}
	return nil
}

func containerNameForNode(node *ast.Node, namingSource *ast.Node) string {
	parts := make([]string, 0, 4)
	for child, parent := node, node.Parent; parent != nil; child, parent = parent, parent.Parent {
		if parent == namingSource {
			continue
		}
		switch {
		case ast.IsClassDeclaration(parent):
			if parent.Name() != nil {
				parts = append([]string{parent.Name().Text()}, parts...)
			}
		case ast.IsFunctionDeclaration(parent):
			if parent.Name() != nil {
				parts = append([]string{parent.Name().Text()}, parts...)
			}
		case ast.IsMethodDeclaration(parent):
			if parent.Name() != nil {
				parts = append([]string{propertyNameText(parent.Name().AsNode())}, parts...)
			}
		case ast.IsConstructorDeclaration(parent):
			parts = append([]string{"constructor"}, parts...)
		case ast.IsVariableDeclaration(parent):
			if parent.Name() != nil && ast.IsIdentifier(parent.Name()) && parent.Initializer() == child && (ast.IsObjectLiteralExpression(child) || child.Kind == ast.KindClassExpression) {
				parts = append([]string{parent.Name().Text()}, parts...)
			}
		case ast.IsPropertyAssignment(parent):
			if parent.Name() != nil && parent.Initializer() == child && (ast.IsObjectLiteralExpression(child) || child.Kind == ast.KindClassExpression) {
				parts = append([]string{propertyNameText(parent.Name().AsNode())}, parts...)
			}
		}
	}
	return strings.Join(parts, ".")
}

// propertyNameText returns the text of a property name. A computed name that
// is not a literal, such as [Symbol.iterator], gives its source text in
// brackets.
func propertyNameText(name *ast.Node) string {
	if text, ok := ast.TryGetTextOfPropertyName(name); ok {
		return text
	}
	return "[" + scanner.GetTextOfNode(name.Expression()) + "]"
}

func qualifiedName(node *ast.Node) string {
	switch {
	case node == nil:
		return ""
	case ast.IsIdentifier(node), ast.IsPrivateIdentifier(node):
		return node.Text()
	case ast.IsQualifiedName(node), ast.IsPropertyAccessExpression(node):
		return ast.EntityNameToString(node, nil)
	default:
		return ""
	}
}

func normalizeFiles(files []string) ([]string, error) {
	result := make([]string, 0, len(files))
	for _, file := range files {
		normalized, err := normalizeAbsPath(file)
		if err != nil {
			return nil, err
		}
		result = append(result, normalized)
	}
	slices.Sort(result)
	return slices.Compact(result), nil
}

func normalizeAbsPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return normalizeSlash(filepath.Clean(absolute)), nil
}

func normalizeSlash(path string) string {
	return filepath.ToSlash(path)
}

func isWithinRoot(root string, path string) bool {
	root = strings.TrimSuffix(root, "/")
	path = normalizeSlash(path)
	return path == root || strings.HasPrefix(path, root+"/")
}

func utf16Column(text string, lineStarts []core.TextPos, line int, byteOffset int) int {
	if line < 0 || line >= len(lineStarts) {
		return 1
	}
	start := int(lineStarts[line])
	end := start + byteOffset
	if start < 0 {
		start = 0
	}
	if end < start {
		end = start
	}
	if end > len(text) {
		end = len(text)
	}
	return int(core.UTF16Len(text[start:end])) + 1
}

func joinDiagnostics(diags []*ast.Diagnostic) string {
	parts := make([]string, 0, len(diags))
	for _, diag := range diags {
		if diag == nil {
			continue
		}
		parts = append(parts, diag.String())
	}
	return strings.Join(parts, "; ")
}

func nodeKey(node *ast.Node) string {
	if node == nil {
		return ""
	}
	file := ast.GetSourceFileOfNode(node)
	if file == nil {
		return ""
	}
	return fmt.Sprintf("%s:%d:%d:%d", normalizeSlash(file.FileName().AsString()), node.Kind, node.Pos(), node.End())
}
