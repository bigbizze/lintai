package lintaiapi

import "github.com/bigbizze/lintai/observe"

const (
	ImportFormStatic       = "static"
	ImportFormReexport     = "reexport"
	ImportFormDynamic      = "dynamic"
	ImportFormRequire      = "require"
	ImportFormImportEquals = "import_equals"
	ImportFormImportType   = "import_type"
)

// Origin kinds of a declaration. The name of a declare module block can be
// "lib" or a workspace path, so the name alone does not tell origins apart.
const (
	OriginKindLib             = "lib"
	OriginKindPackage         = "package"
	OriginKindAmbientModule   = "ambient_module"
	OriginKindDeclarationFile = "declaration_file"
	OriginKindSourceFile      = "source_file"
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
	EntityID          string
	SemanticKey       string
	Name              string
	Kind              string
	FilePath          string
	ContainerName     string
	IsExported        bool
	IsAsync           bool
	Signature         *FunctionSignatureObservation
	SignatureOmitted  bool
	Owner             string
	UnsupportedReason string
	Range             SourceLocation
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
	Site  string
	Form  string
	Const bool
	// Target and Source are type IDs, or "" when the type is not known.
	Target string
	Source string
	// Operand is the site ID of the assertion that is the operand, or "".
	Operand string
}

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
	CompilerInputs      []observe.Record
	capture             *resolutionInputFS
	typeStructureVisits int
	trackingKeyBuilds   int
	trackingConflict    string
	trackingCache       map[string]TrackingSupport
}
