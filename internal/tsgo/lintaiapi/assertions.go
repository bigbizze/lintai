package lintaiapi

import (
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
	// Wrappers that share this site ID are the same site; the operand is the
	// first assertion with a different ID.
	for operand := ast.SkipParentheses(node.Expression()); operand != nil && isTypeAssertionNode(operand); operand = ast.SkipParentheses(operand.Expression()) {
		operandID := e.sourceNodeID("site", "site-v1", operand)
		if operandID == "" {
			break
		}
		if operandID != key {
			item.Operand = operandID
			break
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
	resolve := func(part string, t *checker.Type) string {
		if t == nil {
			item.Incomplete = append(item.Incomplete, TypeAssertionUncertainty{Part: part, Reason: "unsupported"})
			return ""
		}
		return e.emitFunctionType(t, origin)
	}
	item.Source = resolve("source", source)
	item.Target = resolve("target", target)
}
