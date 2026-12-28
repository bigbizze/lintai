package lintaiapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/bigbizze/lintai/internal/tsgo/internal/ast"
	"github.com/bigbizze/lintai/internal/tsgo/internal/checker"
	"github.com/bigbizze/lintai/internal/tsgo/internal/jsnum"
)

const (
	TypeKindAny           = "any"
	TypeKindUnknown       = "unknown"
	TypeKindNever         = "never"
	TypeKindVoid          = "void"
	TypeKindUndefined     = "undefined"
	TypeKindNull          = "null"
	TypeKindString        = "string"
	TypeKindNumber        = "number"
	TypeKindBigInt        = "bigint"
	TypeKindBoolean       = "boolean"
	TypeKindSymbol        = "symbol"
	TypeKindObjectKeyword = "object_keyword"
	TypeKindLiteral       = "literal"
	TypeKindTypeParam     = "type_param"
	TypeKindUnion         = "union"
	TypeKindIntersection  = "intersection"
	TypeKindTuple         = "tuple"
	TypeKindFunction      = "function"
	TypeKindObject        = "object"
	TypeKindOther         = "other"
)

// Reasons of type_incomplete.
const (
	IncompleteTruncated       = "truncated"
	IncompleteUnsupported     = "unsupported"
	IncompleteSignatures      = "signatures"
	IncompleteConstraint      = "constraint"
	IncompleteConflict        = "conflict"
	IncompleteMembersOmitted  = "members_omitted"
	IncompleteMethodsOmitted  = "methods_omitted"
	IncompleteExternalMembers = "external_members"
	IncompleteUnresolved      = "unresolved"
)

// Marks of a tuple element or a signature parameter.
const (
	MarkOptional = "optional"
	MarkRest     = "rest"
)

// Visibilities of non-public class properties.
const (
	VisibilityPrivate   = "private"
	VisibilityProtected = "protected"
)

const (
	LiteralString  = "string"
	LiteralNumber  = "number"
	LiteralBigInt  = "bigint"
	LiteralBoolean = "boolean"
)

// maxTypeKeyDepth is the height of the highest canonical key that has
// structure facts. A higher type is /other.
const maxTypeKeyDepth = 16

// TypeLiteral is the value of a literal type. Text is the value of a string
// literal and the decimal digits of a bigint literal.
type TypeLiteral struct {
	Kind   string
	Text   string
	Number float64
	Bool   bool
}

type TypeProp struct {
	Name       string
	Type       string
	Optional   bool
	Readonly   bool
	Visibility string
}

// TypeIndex links a represented index signature to its key and value types.
type TypeIndex struct {
	Key, Value string
}

// TypeFact is one type entity. Its ID is derived from the canonical key of
// the type, so the same type has the same ID in every config group and in
// every run. The fields that refer to other types hold their IDs.
type TypeFact struct {
	ID         string
	Kind       string
	Named      bool
	OriginKind string
	Origin     string
	Name       string
	// Args are the type arguments of a named type or the elements of a
	// tuple. ArgMarks, when not nil, has a mark for each tuple element:
	// MarkOptional, MarkRest or "".
	Args       []string
	ArgMarks   []string
	Readonly   bool
	Members    []string
	Literal    *TypeLiteral
	ParamName  string
	Props      []TypeProp
	Indexes    []TypeIndex
	SigParams  []string
	SigMarks   []string
	SigReturns string
	// Incomplete holds the sorted type_incomplete reasons.
	Incomplete []string
	Display    string
	Location   *SourceLocation
	// Description is captured source context for a locatable type anchor.
	Description string
}

// typeShape is the classification of one checker type.
type typeShape struct {
	kind           string
	named          bool
	originKind     string
	origin         string
	name           string
	nameDecl       *ast.Node
	declarationIDs []string
	args           []*checker.Type
	argMarks       []string
	readonly       bool
	members        []*checker.Type
	literal        *TypeLiteral
	litKey         string
	// paramName is descriptive. Declaration IDs carry identity.
	paramName  string
	props      []shapeProp
	sigParams  []*checker.Type
	sigMarks   []string
	sigReturn  *checker.Type
	callSigs   []*checker.Signature
	ctorSigs   []*checker.Signature
	indexInfos []*checker.IndexInfo
	// otherKey is the key of an /other type.
	otherKey string
	// otherParts are types inside an /other type, such as the object and
	// index of an indexed access type. Their keys are part of the key of
	// the /other type, so Db[K] from two files gets two IDs. They have no
	// facts.
	otherParts []*checker.Type
	// incomplete holds the type_incomplete reasons of the shape.
	incomplete []string
}

type shapeProp struct {
	name       string
	t          *checker.Type
	optional   bool
	readonly   bool
	visibility string
}

// emitFunctionType records the facts of a parameter or return type and of
// every type that those facts refer to, and returns the type ID.
func (e *extractor) emitFunctionType(root *checker.Type) string {
	if root == nil {
		return ""
	}
	if !e.demand.has(DemandTypeStructure) {
		return e.typeID(root)
	}
	activeIDs := make(map[string]struct{})
	var visit func(t *checker.Type)
	visit = func(t *checker.Type) {
		// A checker type is one observation, even when several roots reach it.
		if _, ok := e.typeFactSeen[t]; ok {
			return
		}
		e.typeStructureVisits++
		id := e.typeID(t)
		display := e.typeDisplay(t, nil)
		existing := e.typeFacts[id]
		if existing == nil {
			e.typeFacts[id] = e.newTypeFact(t, id, display)
		} else {
			// Another checker type has this ID. Its facts must agree.
			*existing = mergeTypeFact(*existing, *e.newTypeFact(t, id, display))
		}
		if e.isTruncated(t) {
			e.typeFactSeen[t] = struct{}{}
			return
		}
		// Break instantiation cycles whose steps mint fresh checker types with the
		// same ID, while still descending into non-ancestor same-ID types so their
		// nested differences merge regardless of visit order.
		if _, ok := activeIDs[id]; ok {
			return
		}
		e.typeFactSeen[t] = struct{}{}
		activeIDs[id] = struct{}{}
		for _, child := range e.typeShapeOf(t).children() {
			visit(child)
		}
		delete(activeIDs, id)
	}
	visit(root)
	return e.typeID(root)
}

// maxTypeDisplayLength is the approximate length at which the checker
// stops printing the display text of a type. The text of a type that
// nests the same subtype several times grows exponentially with depth.
const maxTypeDisplayLength = 2000

// typeDisplay returns the type_display text of a type, truncated with "..." by
// the checker when it is longer than maxTypeDisplayLength.
func (e *extractor) typeDisplay(t *checker.Type, enclosing *ast.Node) string {
	return e.checker.TypeToStringEx(
		t,
		enclosing,
		checker.TypeFormatFlagsUseAliasDefinedOutsideCurrentScope,
		&checker.VerbosityContext{Level: -1, MaxTruncationLength: maxTypeDisplayLength},
	)
}

func (s *typeShape) children() []*checker.Type {
	result := make([]*checker.Type, 0, len(s.args)+len(s.members)+len(s.props)+2*len(s.indexInfos)+len(s.sigParams)+1)
	result = append(result, s.args...)
	result = append(result, s.members...)
	for _, prop := range s.props {
		result = append(result, prop.t)
	}
	for _, info := range s.indexInfos {
		result = append(result, info.KeyType(), info.ValueType())
	}
	if s.kind == TypeKindFunction {
		result = append(result, s.sigParams...)
		result = append(result, s.sigReturn)
	}
	return result
}

func (e *extractor) newTypeFact(t *checker.Type, id string, display string) *TypeFact {
	shape := e.typeShapeOf(t)
	if slices.Contains(shape.incomplete, IncompleteUnresolved) {
		display = "unresolved"
	}
	fact := &TypeFact{
		ID:      id,
		Named:   shape.named,
		Origin:  shape.origin,
		Name:    shape.name,
		Display: display,
	}
	if shape.named {
		fact.OriginKind = shape.originKind
	}
	fact.Location = e.typeLocation(t)
	if fact.Location != nil && shape.nameDecl != nil {
		fact.Description = trackingDescription("type", shape.name, trackingScope(shape.nameDecl), trackingPreview(shape.nameDecl))
	}
	if e.isTruncated(t) {
		fact.Kind = TypeKindOther
		fact.Incomplete = []string{IncompleteTruncated}
		for _, reason := range []string{IncompleteMembersOmitted, IncompleteExternalMembers} {
			if slices.Contains(shape.incomplete, reason) {
				fact.Incomplete = append(fact.Incomplete, reason)
			}
		}
		slices.Sort(fact.Incomplete)
		return fact
	}
	fact.Kind = shape.kind
	fact.Literal = shape.literal
	fact.ParamName = shape.paramName
	fact.Readonly = shape.readonly
	fact.Incomplete = slices.Clone(shape.incomplete)
	slices.Sort(fact.Incomplete)
	fact.Incomplete = slices.Compact(fact.Incomplete)
	for _, arg := range shape.args {
		fact.Args = append(fact.Args, e.typeID(arg))
	}
	fact.ArgMarks = factMarks(shape.argMarks)
	for _, member := range shape.members {
		fact.Members = append(fact.Members, e.typeID(member))
	}
	slices.Sort(fact.Members)
	fact.Members = slices.Compact(fact.Members)
	for _, prop := range shape.props {
		fact.Props = append(fact.Props, TypeProp{Name: prop.name, Type: e.typeID(prop.t), Optional: prop.optional, Readonly: prop.readonly, Visibility: prop.visibility})
	}
	for _, info := range shape.indexInfos {
		fact.Indexes = append(fact.Indexes, TypeIndex{Key: e.typeID(info.KeyType()), Value: e.typeID(info.ValueType())})
	}
	slices.SortFunc(fact.Indexes, func(a, b TypeIndex) int {
		if a.Key != b.Key {
			return strings.Compare(a.Key, b.Key)
		}
		return strings.Compare(a.Value, b.Value)
	})
	fact.Indexes = slices.Compact(fact.Indexes)
	if shape.kind == TypeKindFunction {
		for _, param := range shape.sigParams {
			fact.SigParams = append(fact.SigParams, e.typeID(param))
		}
		fact.SigMarks = factMarks(shape.sigMarks)
		fact.SigReturns = e.typeID(shape.sigReturn)
	}
	return fact
}

// factMarks converts the key marks of tuple elements or signature
// parameters to TypeFact marks. It returns nil when no item is marked.
func factMarks(marks []string) []string {
	if !slices.ContainsFunc(marks, func(mark string) bool { return mark != "" }) {
		return nil
	}
	result := make([]string, len(marks))
	for index, mark := range marks {
		switch mark {
		case "?":
			result[index] = MarkOptional
		case "...":
			result[index] = MarkRest
		}
	}
	return result
}

func hasKey[K comparable, V any](m map[K]V, key K) bool {
	_, ok := m[key]
	return ok
}

// typeLocation returns the location of the declaration name of a named
// type declared in a workspace source file. A generated declaration keeps
// its own identity and location; optional source associations do not change
// this field.
func (e *extractor) typeLocation(t *checker.Type) *SourceLocation {
	shape := e.typeShapeOf(t)
	if !shape.named || shape.nameDecl == nil {
		return nil
	}
	file := ast.GetSourceFileOfNode(shape.nameDecl)
	info := e.fileInfo(file)
	if shape.originKind != OriginKindSourceFile || info.class != fileWorkspaceSource || info.physical != shape.origin {
		return nil
	}
	nameNode := ast.GetNameOfDeclaration(shape.nameDecl)
	if nameNode == nil {
		nameNode = shape.nameDecl
	}
	location := e.nodeLocation(file, nameNode)
	return &location
}

// typeID returns "type:" and the hex xxh3-128 hash of the canonical key of
// a type. The key of a truncated type also has its display text, so two
// types that differ only below the depth limit get two IDs when their
// display texts differ.
func (e *extractor) typeID(t *checker.Type) string {
	if id, ok := e.typeIDs[t]; ok {
		return id
	}
	result := e.typeKey(t, nil)
	key := result.key
	if result.height > maxTypeKeyDepth {
		e.typeTruncated[t] = struct{}{}
		key = jsonList(jsonQuote("truncated"), jsonQuote(key), jsonQuote(e.typeDisplay(t, nil)))
	}
	id := "type:" + hashKey(key)
	e.typeIDs[t] = id
	return id
}

func hashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// isTruncated reports whether the canonical key of a type is more than
// maxTypeKeyDepth levels high. Such a type is /other and has no structure
// facts. This bounds the facts of a type that makes a new type at each
// level, such as type Deep<T> = { next: Deep<T[]> }.
func (e *extractor) isTruncated(t *checker.Type) bool {
	e.typeID(t)
	_, ok := e.typeTruncated[t]
	return ok
}

// typeKeyAt is a type at a depth in the key of another type.
type typeKeyAt struct {
	t     *checker.Type
	depth int
}

// typeKeyResult is a canonical key. height is the number of nested levels
// that the key describes. free is true when the key has no ^n. reach is
// nil when the key has no trunc, and otherwise holds the types that the
// walk visited.
type typeKeyResult struct {
	key    string
	height int
	free   bool
	reach  map[*checker.Type]struct{}
}

// typeKey returns the canonical key of a type. Each node of a key is a JSON
// array, so names, origins and property names cannot run into the
// delimiters. A key contains the hash of the key of each child, not the
// child key itself, so a key has a bounded length and each type is keyed
// once. stack holds the types whose keys are being built. A type that is
// already on the stack is written as ^n, where n is its distance from the
// top of the stack. A position deeper than maxTypeKeyDepth is written as
// trunc.
//
// The key is a function of the type and the stack only, so it does not
// depend on the order in which types are keyed. A key without ^n is cached
// for its depth. If the key has no trunc, no type that it describes can be
// on the stack: the walk would reach the type itself and write ^n. A key
// with trunc stopped where it did only because the types that it visited
// were not on the stack, so it is reused only if none of them is.
func (e *extractor) typeKey(t *checker.Type, stack []*checker.Type) typeKeyResult {
	for index := len(stack) - 1; index >= 0; index-- {
		if stack[index] == t {
			return typeKeyResult{key: "^" + strconv.Itoa(len(stack)-index)}
		}
	}
	at := typeKeyAt{t: t, depth: len(stack)}
	if cached, ok := e.typeKeys[at]; ok && !slices.ContainsFunc(stack, func(item *checker.Type) bool { return hasKey(cached.reach, item) }) {
		return cached
	}
	if len(stack) > maxTypeKeyDepth {
		// The parent of this position is already too high for structure
		// facts, so the rest of the key does not change any fact.
		return typeKeyResult{key: "trunc", free: true, reach: map[*checker.Type]struct{}{t: {}}}
	}
	shape := e.typeShapeOf(t)
	stack = append(stack, t)
	result := typeKeyResult{free: true, height: 1}
	key := func(item *checker.Type) string {
		child := e.typeKey(item, stack)
		result.free = result.free && child.free
		result.height = max(result.height, child.height+1)
		if child.reach != nil {
			if result.reach == nil {
				result.reach = map[*checker.Type]struct{}{t: {}}
			}
			maps.Copy(result.reach, child.reach)
		}
		if strings.HasPrefix(child.key, "^") || strings.HasPrefix(child.key, "/") {
			return jsonQuote(child.key)
		}
		return jsonQuote("#" + hashKey(child.key))
	}
	keys := func(types []*checker.Type) []string {
		result := make([]string, len(types))
		for index, item := range types {
			result[index] = key(item)
		}
		return result
	}
	marked := func(types []*checker.Type, marks []string) string {
		parts := keys(types)
		for index := range parts {
			mark := ""
			if index < len(marks) {
				mark = marks[index]
			}
			parts[index] = jsonList(jsonQuote(mark), parts[index])
		}
		return jsonList(parts...)
	}
	signature := func(sig *checker.Signature) string {
		params, marks, ret := e.signatureParts(sig)
		return jsonList(marked(params, marks), key(ret))
	}
	q := jsonQuote
	switch {
	case shape.named:
		result.key = jsonList(q("named-v2"), jsonList(stringItems(shape.declarationIDs)...), jsonList(keys(shape.args)...))
	case shape.kind == TypeKindLiteral:
		result.key = shape.litKey
	case shape.kind == TypeKindTypeParam:
		result.key = jsonList(q("tparam-v2"), jsonList(stringItems(shape.declarationIDs)...))
	case shape.kind == TypeKindUnion || shape.kind == TypeKindIntersection:
		parts := keys(shape.members)
		slices.Sort(parts)
		parts = slices.Compact(parts)
		prefix := "union"
		if shape.kind == TypeKindIntersection {
			prefix = "inter"
		}
		result.key = jsonList(q(prefix), jsonList(parts...))
	case shape.kind == TypeKindTuple:
		readonly := ""
		if shape.readonly {
			readonly = "readonly"
		}
		result.key = jsonList(q("tuple"), q(readonly), marked(shape.args, shape.argMarks))
	case shape.kind == TypeKindFunction:
		result.key = jsonList(q("fn"), marked(shape.sigParams, shape.sigMarks), key(shape.sigReturn))
	case shape.kind == TypeKindObject:
		props := make([]string, 0, len(shape.props))
		for _, prop := range shape.props {
			flags := ""
			if prop.optional {
				flags += "?"
			}
			if prop.readonly {
				flags += "r"
			}
			props = append(props, jsonList(q(prop.name), q(flags), key(prop.t)))
		}
		calls := make([]string, 0, len(shape.callSigs))
		for _, sig := range shape.callSigs {
			calls = append(calls, signature(sig))
		}
		ctors := make([]string, 0, len(shape.ctorSigs))
		for _, sig := range shape.ctorSigs {
			ctors = append(ctors, signature(sig))
		}
		indexes := make([]string, 0, len(shape.indexInfos))
		for _, info := range shape.indexInfos {
			readonly := ""
			if info.IsReadonly() {
				readonly = "readonly"
			}
			indexes = append(indexes, jsonList(key(info.KeyType()), key(info.ValueType()), q(readonly)))
		}
		result.key = jsonList(q("obj"), jsonList(props...), jsonList(calls...), jsonList(ctors...), jsonList(indexes...))
	case shape.kind == TypeKindOther:
		result.key = jsonList(shape.otherKey, jsonList(keys(shape.otherParts)...))
	default:
		result.key = "/" + shape.kind
	}
	if result.free {
		e.typeKeys[at] = result
	}
	return result
}

func jsonList(items ...string) string {
	return "[" + strings.Join(items, ",") + "]"
}

func (e *extractor) typeShapeOf(t *checker.Type) *typeShape {
	if shape, ok := e.typeShapes[t]; ok {
		return shape
	}
	shape := e.classifyType(t)
	e.typeShapes[t] = shape
	return shape
}

var keywordTypeKinds = []struct {
	flag checker.TypeFlags
	kind string
}{
	{checker.TypeFlagsAny, TypeKindAny},
	{checker.TypeFlagsUnknown, TypeKindUnknown},
	{checker.TypeFlagsNever, TypeKindNever},
	{checker.TypeFlagsVoid, TypeKindVoid},
	{checker.TypeFlagsUndefined, TypeKindUndefined},
	{checker.TypeFlagsNull, TypeKindNull},
	{checker.TypeFlagsString, TypeKindString},
	{checker.TypeFlagsNumber, TypeKindNumber},
	{checker.TypeFlagsBigInt, TypeKindBigInt},
	{checker.TypeFlagsESSymbol, TypeKindSymbol},
	{checker.TypeFlagsNonPrimitive, TypeKindObjectKeyword},
}

// classifyType applies the classification of the structural type facts
// spec, section 4.2. The first matching case wins.
func (e *extractor) classifyType(t *checker.Type) *typeShape {
	if unresolvedType(t) {
		return &typeShape{kind: TypeKindOther, otherKey: jsonQuote("unresolved"), incomplete: []string{IncompleteUnresolved}}
	}
	flags := t.Flags()
	for _, item := range keywordTypeKinds {
		if flags&item.flag != 0 {
			return &typeShape{kind: item.kind}
		}
	}
	if flags&checker.TypeFlagsBoolean != 0 {
		return &typeShape{kind: TypeKindBoolean}
	}
	if flags&checker.TypeFlagsLiteral != 0 && flags&checker.TypeFlagsEnumLiteral == 0 {
		if shape := literalShape(t); shape != nil {
			return shape
		}
		return e.otherShape(t)
	}
	shape := &typeShape{}
	if alias := t.Alias(); alias != nil {
		aliasSymbol := alias.Symbol()
		if aliasSymbol != nil {
			aliasSymbol = e.checker.SkipAlias(aliasSymbol)
		}
		if e.nameShape(shape, aliasSymbol) {
			shape.args = alias.TypeArguments()
		}
	}
	e.structureShape(shape, t)
	return shape
}

// unresolvedType matches the checker's error and unresolved intrinsic types
// and its isErrorType alias rule.
func unresolvedType(t *checker.Type) bool {
	if t.Flags()&checker.TypeFlagsAny == 0 {
		return false
	}
	if t.Alias() != nil {
		return true
	}
	name := t.AsIntrinsicType().IntrinsicName()
	return name == "error" || name == "unresolved"
}

func literalShape(t *checker.Type) *typeShape {
	switch value := t.AsLiteralType().Value().(type) {
	case string:
		return &typeShape{kind: TypeKindLiteral, literal: &TypeLiteral{Kind: LiteralString, Text: value}, litKey: literalKey("s", value)}
	case jsnum.Number:
		number := float64(value)
		if math.IsNaN(number) || math.IsInf(number, 0) {
			return nil
		}
		return &typeShape{kind: TypeKindLiteral, literal: &TypeLiteral{Kind: LiteralNumber, Number: number}, litKey: literalKey("n", value.String())}
	case jsnum.PseudoBigInt:
		digits := value.String()
		return &typeShape{kind: TypeKindLiteral, literal: &TypeLiteral{Kind: LiteralBigInt, Text: digits}, litKey: literalKey("big", digits)}
	case bool:
		return &typeShape{kind: TypeKindLiteral, literal: &TypeLiteral{Kind: LiteralBoolean, Bool: value}, litKey: literalKey("b", strconv.FormatBool(value))}
	}
	return nil
}

func literalKey(kind string, value string) string {
	return jsonList(jsonQuote("lit"), jsonQuote(kind), jsonQuote(value))
}

// jsonQuote returns the JSON string encoding of value without HTML escaping.
// Printable ASCII without quotes or backslashes encodes as itself.
func jsonQuote(value string) string {
	for i := 0; i < len(value); i++ {
		if c := value[i]; c < 0x20 || c > 0x7e || c == '"' || c == '\\' {
			return jsonEncodeString(value)
		}
	}
	return `"` + value + `"`
}

func jsonEncodeString(value string) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
	return strings.TrimSuffix(buffer.String(), "\n")
}

// structureShape sets the kind and the structure of a type that is not a
// keyword, boolean or literal type. A shape that a type alias names keeps
// the alias name and type arguments.
func (e *extractor) structureShape(shape *typeShape, t *checker.Type) {
	flags := t.Flags()
	objectFlags := t.ObjectFlags()
	symbol := t.Symbol()
	switch {
	case flags&checker.TypeFlagsTypeParameter != 0:
		shape.kind = TypeKindTypeParam
		e.typeParamShape(shape, t)
	case flags&(checker.TypeFlagsEnumLiteral|checker.TypeFlagsEnum) != 0 && symbol != nil && symbol.Flags()&(ast.SymbolFlagsEnum|ast.SymbolFlagsEnumMember) != 0:
		shape.kind = TypeKindObject
		if !shape.named && !e.nameShape(shape, symbol) {
			e.setOther(shape, t)
			return
		}
		shape.incomplete = append(shape.incomplete, IncompleteMembersOmitted)
	case flags&checker.TypeFlagsUnion != 0:
		shape.kind = TypeKindUnion
		shape.members = e.unionMembers(t.Types())
	case flags&checker.TypeFlagsIntersection != 0:
		shape.kind = TypeKindIntersection
		shape.members = t.Types()
	case flags&checker.TypeFlagsObject != 0 && checker.IsTupleType(t):
		shape.kind = TypeKindTuple
		// A generic tuple alias keeps its type arguments in args, as
		// other named types do. A tuple alias without type parameters
		// gets its elements.
		if shape.named && len(shape.args) > 0 {
			return
		}
		shape.readonly = t.TargetTupleType().IsReadonly()
		elementFlags := t.TargetTupleType().ElementFlags()
		elements := slices.Clone(e.checker.GetTypeArguments(t))
		if len(elements) > len(elementFlags) {
			elements = elements[:len(elementFlags)]
		}
		marks := make([]string, len(elements))
		for index := range elements {
			switch {
			case elementFlags[index]&checker.ElementFlagsOptional != 0:
				marks[index] = "?"
				elements[index] = e.checker.RemoveMissingOrUndefinedType(elements[index])
			case elementFlags[index]&checker.ElementFlagsVariable != 0:
				marks[index] = "..."
			}
		}
		shape.args = elements
		shape.argMarks = marks
	case flags&checker.TypeFlagsObject != 0 && isClassOrInterface(t):
		shape.kind = TypeKindObject
		target := t
		if objectFlags&checker.ObjectFlagsReference != 0 && t.Target() != nil {
			target = t.Target()
		}
		if !shape.named {
			if !e.nameShape(shape, target.Symbol()) {
				e.setOther(shape, t)
				return
			}
			if objectFlags&checker.ObjectFlagsReference != 0 {
				args := e.checker.GetTypeArguments(t)
				if declared := len(target.AsInterfaceType().TypeParameters()); len(args) > declared {
					args = args[:declared]
				}
				shape.args = args
			}
		}
		e.classOrInterfaceShape(shape, t, target)
	case flags&checker.TypeFlagsObject != 0 && objectFlags&checker.ObjectFlagsMapped != 0 && objectFlags&checker.ObjectFlagsReverseMapped == 0:
		e.mappedShape(shape, t)
	case flags&checker.TypeFlagsObject != 0 && objectFlags&checker.ObjectFlagsAnonymous != 0 && objectFlags&(checker.ObjectFlagsMapped|checker.ObjectFlagsReverseMapped) == 0:
		e.anonymousObjectShape(shape, t)
	default:
		e.setOther(shape, t)
	}
}

// typeParamShape keys a type parameter by the position of its declaration.
// The name of the declaration that declares it is not unique: the generic
// methods of two object literals in one file have the same name.
func (e *extractor) typeParamShape(shape *typeShape, t *checker.Type) {
	symbol := t.Symbol()
	var declarations []*ast.Node
	if symbol != nil {
		declarations = symbol.Declarations()
	}
	if len(declarations) == 0 {
		shape.incomplete = []string{IncompleteUnsupported}
		if symbol != nil {
			shape.paramName = symbol.Name()
		}
		return
	}
	shape.declarationIDs = e.declarationIDs(declarations)
	shape.originKind, shape.origin = e.declarationOrigin(declarations[0])
	if t.AsTypeParameter().IsThisType() {
		shape.paramName = "this"
		return
	}
	shape.paramName = symbol.Name()
	if e.checker.GetConstraintOfTypeParameter(t) != nil {
		shape.incomplete = []string{IncompleteConstraint}
	}
}

// Only enumerate a finite key domain. In particular, an empty property
// list from a deferred mapping is not evidence of an empty object.
func (e *extractor) mappedShape(shape *typeShape, t *checker.Type) {
	const maxMappedKeys = 128
	for _, arg := range shape.args {
		if arg.Flags()&checker.TypeFlagsInstantiableNonPrimitive != 0 {
			e.setOther(shape, t)
			return
		}
	}
	if sym := t.Symbol(); sym != nil {
		for _, d := range sym.Declarations() {
			if c := e.fileInfo(ast.GetSourceFileOfNode(d)).class; c != fileWorkspaceSource && c != fileLib {
				e.setOther(shape, t)
				return
			}
		}
	}
	mapped := t.AsMappedType()
	mapped.ResolveComponents(e.checker, t)
	// A resolved key union alone can hide keys lost to an unresolved base.
	modifiers := e.checker.GetModifiersTypeFromMappedType(t)
	if modifiers == nil || modifiers.Flags()&(checker.TypeFlagsObject|checker.TypeFlagsIntersection) == 0 || e.hasUnresolvedBase(modifiers) {
		e.setOther(shape, t)
		return
	}
	constraint := mapped.ConstraintType()
	if constraint == nil || mapped.NameType() != nil || e.hasUnresolvedBase(t) {
		e.setOther(shape, t)
		return
	}
	keys := []*checker.Type{constraint}
	if constraint.Flags()&checker.TypeFlagsUnion != 0 {
		keys = constraint.Types()
	}
	if len(keys) > maxMappedKeys {
		e.setOther(shape, t)
		shape.incomplete = []string{IncompleteTruncated}
		return
	}
	for _, k := range keys {
		if k.Flags()&checker.TypeFlagsStringOrNumberLiteral == 0 {
			e.setOther(shape, t)
			return
		}
	}
	props := e.checker.GetPropertiesOfType(t)
	if len(props) != len(keys) || len(e.checker.GetIndexInfosOfType(t)) != 0 {
		e.setOther(shape, t)
		return
	}
	for _, p := range props {
		if isInternalSymbolName(p.Name()) || e.checker.GetTypeOfSymbol(p).Flags()&checker.TypeFlagsInstantiableNonPrimitive != 0 {
			e.setOther(shape, t)
			return
		}
	}
	e.anonymousObjectShape(shape, t)
}

func (e *extractor) anonymousObjectShape(shape *typeShape, t *checker.Type) {
	calls := e.checker.GetSignaturesOfType(t, checker.SignatureKindCall)
	constructs := e.checker.GetSignaturesOfType(t, checker.SignatureKindConstruct)
	properties := e.checker.GetPropertiesOfType(t)
	indexInfos := e.checker.GetIndexInfosOfType(t)
	if len(calls) == 1 && len(constructs) == 0 && len(properties) == 0 && len(indexInfos) == 0 {
		shape.kind = TypeKindFunction
		shape.sigParams, shape.sigMarks, shape.sigReturn = e.signatureParts(calls[0])
		return
	}
	shape.kind = TypeKindObject
	for _, property := range properties {
		if isInternalSymbolName(property.Name()) {
			continue
		}
		shape.props = append(shape.props, e.propertyShape(property))
	}
	sortProps(shape.props)
	shape.callSigs = calls
	shape.ctorSigs = constructs
	shape.indexInfos = indexInfos
	if len(calls) > 0 || len(constructs) > 0 {
		shape.incomplete = append(shape.incomplete, IncompleteSignatures)
	}
}

// classOrInterfaceShape lists the properties of a class or interface that
// has no type parameters or type arguments and whose declarations are all in
// workspace source. Methods are not listed. If any inherited base does not
// resolve, resolved properties are still listed alongside /members_omitted.
// Another class or interface gets /external_members when every declaration is
// in a default library or dependency file, and /members_omitted otherwise.
// The properties are not part of the key, so they do not change the type ID.
func (e *extractor) classOrInterfaceShape(shape *typeShape, t *checker.Type, target *checker.Type) {
	var declarations []*ast.Node
	if symbol := target.Symbol(); symbol != nil {
		declarations = symbol.Declarations()
	}
	declared := target.AsInterfaceType()
	expand := len(declarations) > 0 && len(declared.TypeParameters()) == 0 && len(declared.OuterTypeParameters()) == 0
	if expand && t.ObjectFlags()&checker.ObjectFlagsReference != 0 {
		expand = len(e.checker.GetTypeArguments(t)) == 0
	}
	external := len(declarations) > 0
	for _, declaration := range declarations {
		class := e.fileInfo(ast.GetSourceFileOfNode(declaration)).class
		if class == fileWorkspaceSource {
			for parent := declaration.Parent; parent != nil; parent = parent.Parent {
				if ast.IsModuleDeclaration(parent) && (ast.IsStringLiteral(parent.Name()) || ast.IsGlobalScopeAugmentation(parent)) {
					class = 0
					break
				}
			}
		}
		expand = expand && class == fileWorkspaceSource
		external = external && (class == filePackage || class == fileLib)
	}
	if !expand {
		if external {
			shape.incomplete = append(shape.incomplete, IncompleteExternalMembers)
		} else {
			shape.incomplete = append(shape.incomplete, IncompleteMembersOmitted)
		}
		return
	}
	methods, data := false, e.hasUnresolvedBase(target)
	for _, property := range e.checker.GetPropertiesOfType(t) {
		switch {
		case property.Flags()&ast.SymbolFlagsMethod != 0:
			methods = true
		case isInternalSymbolName(property.Name()):
			data = true
		default:
			prop := e.propertyShape(property)
			prop.visibility = propertyVisibility(property)
			shape.props = append(shape.props, prop)
		}
	}
	sortProps(shape.props)
	switch {
	case data:
		shape.incomplete = append(shape.incomplete, IncompleteMembersOmitted)
	case methods:
		shape.incomplete = append(shape.incomplete, IncompleteMethodsOmitted)
	}
	shape.indexInfos = e.checker.GetIndexInfosOfType(t)
	if len(e.checker.GetSignaturesOfType(t, checker.SignatureKindCall)) > 0 ||
		len(e.checker.GetSignaturesOfType(t, checker.SignatureKindConstruct)) > 0 {
		shape.incomplete = append(shape.incomplete, IncompleteSignatures)
	}
}

// hasUnresolvedBase reports whether a class or interface, or a base that it
// inherits from, has an extends clause with no base type. The checker drops a
// base type that does not resolve, so the type would otherwise look complete
// without the members of that base.
func (e *extractor) hasUnresolvedBase(t *checker.Type) bool {
	if result, ok := e.unresolvedBases[t]; ok {
		return result
	}
	result, _ := e.checkUnresolvedBase(t, make(map[*checker.Type]bool))
	if e.unresolvedBases == nil {
		e.unresolvedBases = make(map[*checker.Type]bool)
	}
	e.unresolvedBases[t] = result
	return result
}

func (e *extractor) checkUnresolvedBase(t *checker.Type, seen map[*checker.Type]bool) (bool, bool) {
	if t == nil {
		return false, false
	}
	if unresolvedType(t) {
		return true, false
	}
	if result, ok := e.unresolvedBases[t]; ok {
		return result, false
	}
	if seen[t] {
		return false, true
	}
	seen[t] = true
	checkAny := func(types []*checker.Type) (bool, bool) {
		cycled := false
		for _, item := range types {
			found, itemCycled := e.checkUnresolvedBase(item, seen)
			if found {
				return true, false
			}
			cycled = cycled || itemCycled
		}
		return false, cycled
	}
	memoize := func(result, cycled bool) (bool, bool) {
		if result || !cycled {
			if e.unresolvedBases == nil {
				e.unresolvedBases = make(map[*checker.Type]bool)
			}
			e.unresolvedBases[t] = result
		}
		return result, cycled
	}
	if t.Flags()&checker.TypeFlagsIntersection != 0 {
		return memoize(checkAny(t.Types()))
	}
	if t.ObjectFlags()&checker.ObjectFlagsMapped != 0 {
		var sources []*checker.Type
		if alias := t.Alias(); alias != nil {
			if args := alias.TypeArguments(); len(args) > 0 {
				sources = append(sources, args...)
			} else if sym := alias.Symbol(); sym != nil {
				for _, decl := range sym.Declarations() {
					if !ast.IsTypeAliasDeclaration(decl) || decl.Type() == nil {
						continue
					}
					rhs := ast.SkipTypeParentheses(decl.Type())
					sources = append(sources, e.checker.GetTypeFromTypeNode(rhs))
					if ast.IsTypeReferenceNode(rhs) {
						for _, argNode := range rhs.TypeArguments() {
							sources = append(sources, e.checker.GetTypeFromTypeNode(argNode))
						}
					}
				}
			}
		}
		if constraint := t.AsMappedType().ConstraintType(); constraint != nil && constraint.Flags()&checker.TypeFlagsIndex != 0 {
			sources = append(sources, constraint.AsIndexType().Target())
		}
		if symbol := t.Symbol(); symbol != nil {
			for _, declaration := range symbol.Declarations() {
				if !ast.IsMappedTypeNode(declaration) {
					continue
				}
				tp := declaration.AsMappedTypeNode().TypeParameter
				if tp == nil {
					continue
				}
				constraint := tp.AsTypeParameterDeclaration().Constraint
				if constraint != nil && ast.IsTypeOperatorNode(constraint) && constraint.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword && constraint.Type() != nil {
					sources = append(sources, e.checker.GetTypeFromTypeNode(constraint.Type()))
				}
			}
		}
		return memoize(checkAny(sources))
	}
	if t.ObjectFlags()&checker.ObjectFlagsReference != 0 && t.Target() != nil && t.Target() != t {
		return memoize(e.checkUnresolvedBase(t.Target(), seen))
	}
	if t.ObjectFlags()&checker.ObjectFlagsClassOrInterface == 0 {
		return false, false
	}
	clauses := 0
	if symbol := t.Symbol(); symbol != nil {
		for _, declaration := range symbol.Declarations() {
			switch {
			case ast.IsInterfaceDeclaration(declaration):
				clauses += len(ast.GetExtendsHeritageClauseElements(declaration))
			case ast.IsClassLike(declaration):
				if ext := ast.GetClassExtendsHeritageElement(declaration); ext != nil {
					expr := ext.Expression()
					if expr == nil || ast.SkipParentheses(expr).Kind != ast.KindNullKeyword {
						clauses++
					}
				}
			}
		}
	}
	bases := e.checker.GetBaseTypes(t)
	if len(bases) < clauses {
		return memoize(true, false)
	}
	return memoize(checkAny(bases))
}

// propertyShape returns the type and marks of an object type property. An
// optional property has its type without the undefined that optionality adds.
func (e *extractor) propertyShape(property *ast.Symbol) shapeProp {
	optional := property.Flags()&ast.SymbolFlagsOptional != 0
	propertyType := e.checker.GetTypeOfSymbol(property)
	if optional {
		propertyType = e.checker.RemoveMissingOrUndefinedType(propertyType)
	}
	return shapeProp{name: property.Name(), t: propertyType, optional: optional, readonly: e.checker.IsReadonlySymbol(property)}
}

// propertyVisibility returns VisibilityPrivate or VisibilityProtected for a
// non-public class member, and "" otherwise.
func propertyVisibility(property *ast.Symbol) string {
	flags := checker.GetDeclarationModifierFlagsFromSymbol(property)
	switch {
	case flags&ast.ModifierFlagsPrivate != 0:
		return VisibilityPrivate
	case flags&ast.ModifierFlagsProtected != 0:
		return VisibilityProtected
	}
	return ""
}

func sortProps(props []shapeProp) {
	slices.SortFunc(props, func(a, b shapeProp) int { return strings.Compare(a.name, b.name) })
}

// setOther makes a shape /other. The key has the text of the type and the
// declaration of its symbol, if it has one, so two unique symbol types
// with one name in two files get two IDs. An alias of an /other type keeps
// its name and arguments.
func (e *extractor) setOther(shape *typeShape, t *checker.Type) {
	shape.kind = TypeKindOther
	shape.incomplete = []string{IncompleteUnsupported}
	text := e.checker.TypeToStringEx(t, nil, checker.TypeFormatFlagsNoTruncation, nil)
	declarationIDs := e.typeDeclarationIDs(t)
	shape.otherKey = jsonList(jsonQuote("other-v2"), jsonQuote(text), jsonList(stringItems(declarationIDs)...))
	flags := t.Flags()
	switch {
	case flags&checker.TypeFlagsIndexedAccess != 0:
		shape.otherParts = []*checker.Type{t.AsIndexedAccessType().ObjectType(), t.AsIndexedAccessType().IndexType()}
	case flags&checker.TypeFlagsIndex != 0:
		shape.otherParts = []*checker.Type{t.AsIndexType().Target()}
	case flags&checker.TypeFlagsConditional != 0:
		shape.otherParts = []*checker.Type{t.AsConditionalType().CheckType(), t.AsConditionalType().ExtendsType()}
	case flags&checker.TypeFlagsTemplateLiteral != 0:
		shape.otherParts = t.AsTemplateLiteralType().Types()
	case flags&checker.TypeFlagsStringMapping != 0:
		shape.otherParts = []*checker.Type{t.AsStringMappingType().Target()}
	case flags&checker.TypeFlagsSubstitution != 0:
		shape.otherParts = []*checker.Type{t.AsSubstitutionType().BaseType()}
	}
	shape.otherParts = slices.DeleteFunc(shape.otherParts, func(part *checker.Type) bool { return part == nil })
}

func (e *extractor) otherShape(t *checker.Type) *typeShape {
	shape := &typeShape{}
	e.setOther(shape, t)
	return shape
}

func isClassOrInterface(t *checker.Type) bool {
	if t.ObjectFlags()&checker.ObjectFlagsClassOrInterface != 0 {
		return true
	}
	return t.ObjectFlags()&checker.ObjectFlagsReference != 0 && t.Target() != nil && t.Target().ObjectFlags()&checker.ObjectFlagsClassOrInterface != 0
}

// unionMembers returns the members of a union. The checker stores boolean
// as the two members true and false. A union that has both gets one
// boolean member instead, as the source writes it.
func (e *extractor) unionMembers(members []*checker.Type) []*checker.Type {
	isBool := func(member *checker.Type, want bool) bool {
		if member.Flags()&checker.TypeFlagsBooleanLiteral == 0 {
			return false
		}
		value, ok := member.AsLiteralType().Value().(bool)
		return ok && value == want
	}
	if !slices.ContainsFunc(members, func(m *checker.Type) bool { return isBool(m, true) }) ||
		!slices.ContainsFunc(members, func(m *checker.Type) bool { return isBool(m, false) }) {
		return members
	}
	result := make([]*checker.Type, 0, len(members)-1)
	for _, member := range members {
		if member.Flags()&checker.TypeFlagsBooleanLiteral == 0 {
			result = append(result, member)
		}
	}
	return append(result, e.checker.GetBooleanType())
}

// signatureParts returns the parameter types of a signature, a mark for
// each parameter ("?" for an optional parameter, "..." for a rest
// parameter) and the return type.
func (e *extractor) signatureParts(sig *checker.Signature) ([]*checker.Type, []string, *checker.Type) {
	parameters := sig.Parameters()
	types := make([]*checker.Type, len(parameters))
	marks := make([]string, len(parameters))
	for index, parameter := range parameters {
		parameterType := e.checker.GetTypeOfSymbol(parameter)
		switch {
		case sig.HasRestParameter() && index == len(parameters)-1:
			marks[index] = "..."
		case index >= sig.MinArgumentCount():
			marks[index] = "?"
			parameterType = e.checker.RemoveMissingOrUndefinedType(parameterType)
		}
		types[index] = parameterType
	}
	return types, marks, e.checker.GetReturnTypeOfSignature(sig)
}

// nameShape names a shape after a declared symbol. It returns false when
// the symbol has no declaration or no name.
func (e *extractor) nameShape(shape *typeShape, symbol *ast.Symbol) bool {
	if symbol == nil || len(symbol.Declarations()) == 0 {
		return false
	}
	name := qualifiedSymbolName(symbol)
	if name == "" {
		return false
	}
	decl := symbol.Declarations()[0]
	shape.named = true
	shape.name = name
	shape.nameDecl = decl
	shape.declarationIDs = e.declarationIDs(symbol.Declarations())
	shape.originKind, shape.origin = e.declarationOrigin(decl)
	return true
}

// declarationOrigin is descriptive metadata. It does not substitute a
// generated declaration's path for an assumed source path.
func (e *extractor) declarationOrigin(decl *ast.Node) (string, string) {
	if kind, origin := e.externalModule(decl); origin != "" {
		return kind, origin
	}
	file := ast.GetSourceFileOfNode(decl)
	if file == nil {
		return "", ""
	}
	return OriginKindSourceFile, e.fileInfo(file).physical
}

func (e *extractor) declarationIDs(declarations []*ast.Node) []string {
	ids := make([]string, 0, len(declarations))
	for _, declaration := range declarations {
		if id := e.declarationID(declaration); id != "" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func (e *extractor) declarationID(declaration *ast.Node) string {
	if declaration == nil {
		return ""
	}
	file := ast.GetSourceFileOfNode(declaration)
	if file == nil {
		return ""
	}
	return e.sourceNodeID("decl", "declaration-v1", declaration)
}

func (e *extractor) typeDeclarationIDs(t *checker.Type) []string {
	var declarations []*ast.Node
	if t != nil {
		if symbol := t.Symbol(); symbol != nil {
			declarations = append(declarations, symbol.Declarations()...)
		}
		if alias := t.Alias(); alias != nil && alias.Symbol() != nil {
			aliasSymbol := e.checker.SkipAlias(alias.Symbol())
			if aliasSymbol != nil {
				declarations = append(declarations, aliasSymbol.Declarations()...)
			}
		}
	}
	return e.declarationIDs(declarations)
}

func stringItems(items []string) []string {
	result := make([]string, len(items))
	for index, item := range items {
		result[index] = jsonQuote(item)
	}
	return result
}

// sortedTypeFacts returns the recorded type facts sorted by ID.
func (e *extractor) sortedTypeFacts() []TypeFact {
	result := make([]TypeFact, 0, len(e.typeFacts))
	for _, fact := range e.typeFacts {
		result = append(result, *fact)
	}
	slices.SortFunc(result, func(a, b TypeFact) int { return strings.Compare(a.ID, b.ID) })
	return result
}

// mergeTypes merges the type facts of a config group into a snapshot. Two
// facts with one ID are merged with mergeTypeFact.
func mergeTypes(existing []TypeFact, incoming []TypeFact) []TypeFact {
	index := make(map[string]int, len(existing))
	for i, item := range existing {
		index[item.ID] = i
	}
	for _, item := range incoming {
		if i, ok := index[item.ID]; ok {
			existing[i] = mergeTypeFact(existing[i], item)
			continue
		}
		index[item.ID] = len(existing)
		existing = append(existing, item)
	}
	return existing
}

// mergeTypeFact merges two facts with one ID: from two config groups, or
// from two checker types in one group. The smallest display text and the
// smallest location are kept. If the facts give different structure, for
// example one declaration under strict and non-strict compiler options,
// the result keeps only the fields that the key fixes (the name, the
// origin and the arguments of a named type), drops the other structure
// and is incomplete with IncompleteConflict. The result does not depend
// on the order of the two facts.
func mergeTypeFact(left TypeFact, right TypeFact) TypeFact {
	display := min(left.Display, right.Display)
	location := left.Location
	description := left.Description
	if location == nil || (right.Location != nil && locationLess(*right.Location, *location)) {
		location = right.Location
		description = right.Description
	} else if right.Location != nil && *right.Location == *location && right.Description != "" && (description == "" || right.Description < description) {
		description = right.Description
	}
	if !sameStructure(left, right) {
		kind := left.Kind
		if left.Kind != right.Kind {
			kind = TypeKindOther
		}
		merged := TypeFact{
			ID:         left.ID,
			Kind:       kind,
			Named:      left.Named,
			OriginKind: left.OriginKind,
			Origin:     left.Origin,
			Name:       left.Name,
			Incomplete: []string{IncompleteConflict},
		}
		if left.Named && slices.Equal(left.Args, right.Args) {
			merged.Args = left.Args
		}
		left = merged
	}
	left.Display = display
	left.Location = location
	left.Description = description
	return left
}

// sameStructure reports whether two facts with one ID agree on every
// field except the display text and the location.
func sameStructure(left TypeFact, right TypeFact) bool {
	left.Display, right.Display = "", ""
	left.Location, right.Location = nil, nil
	left.Description, right.Description = "", ""
	return reflect.DeepEqual(left, right)
}

func locationLess(left SourceLocation, right SourceLocation) bool {
	if left.File != right.File {
		return left.File < right.File
	}
	if left.StartLine != right.StartLine {
		return left.StartLine < right.StartLine
	}
	if left.StartColumn != right.StartColumn {
		return left.StartColumn < right.StartColumn
	}
	if left.EndLine != right.EndLine {
		return left.EndLine < right.EndLine
	}
	return left.EndColumn < right.EndColumn
}
