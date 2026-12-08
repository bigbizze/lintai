package lintaiapi

import (
	"slices"
	"strings"
	"time"

	"github.com/bigbizze/lintai/internal/tsgo/internal/ast"
	"github.com/bigbizze/lintai/internal/tsgo/internal/checker"
)

const (
	AssertionFormAs             = "as"
	AssertionFormAngleBracket   = "angle_bracket"
	AssertionFormNonNull        = "non_null"
	AssertionFormSatisfies      = "satisfies"
	AssertionFormJSDocType      = "jsdoc_type"
	AssertionFormJSDocSatisfies = "jsdoc_satisfies"
)

func isTypeAssertionNode(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindAsExpression, ast.KindTypeAssertionExpression, ast.KindSatisfiesExpression, ast.KindNonNullExpression:
		return true
	}
	return false
}

// assertionForm classifies an assertion node with the table in section 5 of
// the type assertion facts spec. A JSDoc cast has a reparsed type node.
func assertionForm(node *ast.Node) string {
	reparsed := node.Type() != nil && node.Type().Flags&ast.NodeFlagsReparsed != 0
	switch node.Kind {
	case ast.KindAsExpression:
		if reparsed {
			return AssertionFormJSDocType
		}
		return AssertionFormAs
	case ast.KindTypeAssertionExpression:
		return AssertionFormAngleBracket
	case ast.KindSatisfiesExpression:
		if reparsed {
			return AssertionFormJSDocSatisfies
		}
		return AssertionFormSatisfies
	}
	return AssertionFormNonNull
}

func (e *extractor) collectTypeAssertion(node *ast.Node, owner *functionState, origin observationOrigin) {
	if !e.validateOrigin(origin, "collectTypeAssertion", node) {
		return
	}
	file := ast.GetSourceFileOfNode(node)
	if file == nil {
		return
	}
	if _, ok := e.primaryFiles[normalizeSlash(file.FileName().AsString())]; !ok {
		return
	}
	key := e.registerSite(node, e.callSourceFor(node, owner))
	if key == "" {
		return
	}
	// A JSDoc cast can wrap an assertion of the same kind and span. Both
	// nodes have one site ID; keep the outer one, which is visited first.
	if _, ok := e.typeAssertionKeys[key]; ok {
		return
	}
	if e.typeAssertionKeys == nil {
		e.typeAssertionKeys = make(map[string]struct{})
	}
	e.typeAssertionKeys[key] = struct{}{}
	location := e.nodeLocation(file, node)
	item := TypeAssertion{
		EntityID:    key,
		SemanticKey: key,
		FilePath:    location.File,
		Form:        assertionForm(node),
		Const:       ast.IsConstAssertion(node),
		Range:       location,
	}
	if operand := ast.SkipParentheses(node.Expression()); operand != nil && isTypeAssertionNode(operand) {
		if operandID := e.sourceNodeID("site", "site-v1", operand); operandID != "" && operandID != key {
			item.Operand = operandID
		}
	}
	if e.operations.assertionTypes && !item.Const {
		e.resolveAssertionTypes(node, &item, origin)
	}
	e.typeAssertions = append(e.typeAssertions, item)
}

func (e *extractor) resolveAssertionTypes(node *ast.Node, item *TypeAssertion, origin observationOrigin) {
	started := time.Now()
	defer func() { e.timing.types += time.Since(started) }()
	if e.operations.visits != nil {
		e.operations.visits.assertionTypes++
	}
	var target *checker.Type
	if node.Kind == ast.KindNonNullExpression {
		target = e.checker.GetTypeAtLocation(node)
	} else if node.Type() != nil {
		target = e.checker.GetTypeFromTypeNode(node.Type())
	}
	source := e.checker.GetTypeAtLocation(node.Expression())
	var incomplete []TypeAssertionUncertainty
	resolve := func(part string, t *checker.Type) string {
		switch {
		case t == nil:
			incomplete = append(incomplete, TypeAssertionUncertainty{Part: part, Reason: "unsupported"})
			return ""
		case unresolvedType(t):
			incomplete = append(incomplete, TypeAssertionUncertainty{Part: part, Reason: "unresolved"})
			return ""
		}
		return e.emitFunctionType(t, origin)
	}
	item.Target = resolve("target", target)
	item.Source = resolve("source", source)
	if item.Target != "" && node.Type() != nil && e.typeNodeHasUnresolvedPart(node.Type()) {
		incomplete = append(incomplete, TypeAssertionUncertainty{Part: "target", Reason: "unresolved"})
	}
	slices.SortFunc(incomplete, func(a, b TypeAssertionUncertainty) int {
		if cmp := strings.Compare(a.Part, b.Part); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Reason, b.Reason)
	})
	item.Incomplete = slices.Compact(incomplete)
}

// typeNodeHasUnresolvedPart reports whether a reference inside a written
// type resolves to an error type, as in Box<Missing>.
func (e *extractor) typeNodeHasUnresolvedPart(typeNode *ast.Node) bool {
	found := false
	var visit func(node *ast.Node) bool
	visit = func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindTypeReference, ast.KindTypeQuery, ast.KindImportType, ast.KindIndexedAccessType, ast.KindThisType:
			if t := e.checker.GetTypeFromTypeNode(node); t != nil && unresolvedType(t) {
				found = true
				return true
			}
		}
		return node.ForEachChild(visit)
	}
	visit(typeNode)
	return found
}

// unresolvedType matches the checker's error and unresolved intrinsic types
// and its isErrorType alias rule. classifyType publishes them as /any.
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
