package lintaiapi

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/bigbizze/lintai/internal/tsgo/internal/ast"
)

// FunctionEnclosure links a collected function to the collected function
// whose execution context creates it.
type FunctionEnclosure struct {
	Outer, Inner string
}

// ParameterUse is an unresolved call of, or a function-value transfer of,
// eligible parameter Index of collected function Function.
type ParameterUse struct {
	Site, Function string
	Index          int
}

// ArgumentFunction binds a runtime argument of a call edge to a collected
// function. Ref is the fn_ref site of the argument, and Target its function.
type ArgumentFunction struct {
	Site   string
	Index  int
	Ref    string
	Target string
}

// ArgumentParameter binds a runtime argument of a call edge to eligible
// parameter ParamIndex of the enclosing collected function Function.
type ArgumentParameter struct {
	Site       string
	Index      int
	Function   string
	ParamIndex int
}

// ArgumentNone is a runtime argument of a call edge that is absent, null or
// undefined.
type ArgumentNone struct {
	Site  string
	Index int
}

// parameterScan is the result of one walk of a function subtree.
type parameterScan struct {
	dynamic  bool
	assigned map[*ast.Symbol]bool
}

// enclosingFunction returns the collected function whose execution context
// walkFacts assigns to node. It returns nil at module scope and for an
// uncollected or unsupported context.
func (e *extractor) enclosingFunction(node *ast.Node) *functionDescriptor {
	child := node
	for parent := child.Parent; parent != nil; child, parent = parent, parent.Parent {
		switch {
		case ast.IsFunctionLike(parent) && (child == parent.Body() || ast.IsParameterDeclaration(child)):
			if record := e.functionNodes[parent]; record != nil && record.node == parent {
				return record
			}
			return nil
		case ast.IsParameterDeclaration(parent) && ast.IsDecorator(child) && parent.Parent != nil:
			// A parameter decorator runs where the declaring function is created.
			child, parent = parent, parent.Parent
		case ast.IsPropertyDeclaration(parent) && !ast.IsStatic(parent) && child == parent.Initializer():
			return e.instanceInitializerOwner(parent).record
		}
	}
	return nil
}

// freshInlineCallback reports a function literal that is invoked or passed
// as an argument where it is created, so each invocation of its enclosing
// function creates and uses its own closure.
func freshInlineCallback(node *ast.Node) bool {
	if !ast.IsFunctionExpressionOrArrowFunction(node) {
		return false
	}
	expression := node
	for expression.Parent != nil && ast.IsOuterExpression(expression.Parent, ast.OEKAll) && expression.Parent.Expression() == expression {
		expression = expression.Parent
	}
	parent := expression.Parent
	if parent != nil && (ast.IsCallExpression(parent) || ast.IsNewExpression(parent)) && slices.Contains(parent.Arguments(), expression) {
		return true
	}
	return isCallee(node)
}

// sharesInvocation reports that owner is fn, or runs in the same invocation
// of fn through fresh inline callbacks only.
func (e *extractor) sharesInvocation(owner *functionDescriptor, fn *ast.Node) bool {
	for current := owner; current != nil; current = e.enclosingFunction(current.node) {
		if current.node == fn {
			return true
		}
		if !freshInlineCallback(current.node) {
			return false
		}
	}
	return false
}

// boundParameter returns the collected function and runtime index of the
// eligible parameter that identifier names, when owner shares its invocation.
func (e *extractor) boundParameter(identifier *ast.Node, owner *functionDescriptor) (*functionDescriptor, int, bool) {
	if owner == nil || identifier == nil || !ast.IsIdentifier(identifier) {
		return nil, 0, false
	}
	symbol := e.checker.GetSymbolAtLocation(identifier)
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return nil, 0, false
	}
	parameter := symbol.Declarations()[0]
	if !ast.IsParameterDeclaration(parameter) || parameter.Parent == nil {
		return nil, 0, false
	}
	fn := parameter.Parent
	record := e.functionNodes[fn]
	if record == nil || record.node != fn || !e.sharesInvocation(owner, fn) {
		return nil, 0, false
	}
	declaration := parameter.AsParameterDeclaration()
	if !ast.IsIdentifier(parameter.Name()) || declaration.Initializer != nil || declaration.DotDotDotToken != nil || ast.IsThisParameter(parameter) {
		return nil, 0, false
	}
	index := 0
	for _, candidate := range fn.Parameters() {
		if candidate == parameter {
			break
		}
		if !ast.IsThisParameter(candidate) {
			index++
		}
	}
	scan := e.scanParameters(fn)
	if scan.dynamic || scan.assigned[symbol] {
		return nil, 0, false
	}
	return record, index, true
}

// scanParameters walks fn once, including nested functions, for writes to its
// parameters and for dynamic scope.
func (e *extractor) scanParameters(fn *ast.Node) *parameterScan {
	if scan := e.parameterScans[fn]; scan != nil {
		return scan
	}
	if e.operations.visits != nil {
		e.operations.visits.parameterScans++
	}
	scan := &parameterScan{assigned: make(map[*ast.Symbol]bool)}
	if e.parameterScans == nil {
		e.parameterScans = make(map[*ast.Node]*parameterScan)
	}
	e.parameterScans[fn] = scan
	names := make(map[string]bool)
	for _, parameter := range fn.Parameters() {
		if name := parameter.Name(); name != nil && ast.IsIdentifier(name) {
			names[name.Text()] = true
		}
	}
	var visit func(node *ast.Node) bool
	visit = func(node *ast.Node) bool {
		switch {
		case ast.IsWithStatement(node):
			scan.dynamic = true
		case ast.IsIdentifier(node):
			if node.Text() == "arguments" {
				scan.dynamic = true
			} else if names[node.Text()] && isAssignedName(node) {
				var symbol *ast.Symbol
				if ast.IsShorthandPropertyAssignment(node.Parent) && node.Parent.Name() == node {
					symbol = e.checker.GetShorthandAssignmentValueSymbol(node.Parent)
				} else {
					symbol = e.checker.GetSymbolAtLocation(node)
				}
				if symbol != nil {
					scan.assigned[symbol] = true
				}
			}
		case ast.IsCallExpression(node):
			if callee := ast.SkipOuterExpressions(node.Expression(), ast.OEKAll); ast.IsIdentifier(callee) && callee.Text() == "eval" {
				scan.dynamic = true
			}
		}
		return scan.dynamic || node.ForEachChild(visit)
	}
	fn.ForEachChild(visit)
	return scan
}

// isAssignedName reports an identifier that an assignment, update, destructuring
// assignment or for-in/of statement writes, through type-only wrappers.
func isAssignedName(identifier *ast.Node) bool {
	target := identifier
	for target.Parent != nil && ast.IsOuterExpression(target.Parent, ast.OEKAll) && target.Parent.Expression() == target {
		target = target.Parent
	}
	return target.Parent != nil && ast.IsAssignmentTarget(target)
}

func (e *extractor) recordParameterCall(source callSource, node *ast.Node, site string) {
	if !ast.IsCallExpression(node) {
		return
	}
	callee := ast.SkipOuterExpressions(node.Expression(), ast.OEKAll)
	if fn, index, ok := e.boundParameter(callee, source.fn); ok {
		e.parameterCalls = append(e.parameterCalls, ParameterUse{Site: site, Function: fn.SemanticKey, Index: index})
	}
}

func (e *extractor) recordParameterEscape(source callSource, value *ast.Node, site string) {
	if fn, index, ok := e.boundParameter(value, source.fn); ok {
		e.parameterEscapes = append(e.parameterEscapes, ParameterUse{Site: site, Function: fn.SemanticKey, Index: index})
	}
}

// recordArgumentBindings classifies each fixed runtime parameter slot of the
// call edge target. Function bindings stay candidates until the matching
// fn_ref is known.
func (e *extractor) recordArgumentBindings(source callSource, node *ast.Node, site string, target *functionDescriptor) {
	if target.node == nil || !(ast.IsCallExpression(node) || ast.IsNewExpression(node)) {
		return
	}
	if e.operations.visits != nil {
		e.operations.visits.argumentBindings++
	}
	arguments := node.Arguments()
	spread := slices.IndexFunc(arguments, ast.IsSpreadElement)
	index := 0
	for _, parameter := range target.node.Parameters() {
		if ast.IsThisParameter(parameter) {
			continue
		}
		position := index
		index++
		if parameter.AsParameterDeclaration().DotDotDotToken != nil || spread >= 0 && position >= spread {
			return
		}
		if parameter.Initializer() != nil {
			continue
		}
		if position >= len(arguments) {
			if e.operations.argumentBindings {
				e.argumentNone = append(e.argumentNone, ArgumentNone{Site: site, Index: position})
			}
			continue
		}
		value := ast.SkipOuterExpressions(arguments[position], ast.OEKAll)
		// Neither an absent value nor a parameter has a certain function
		// target, so function bindings alone can skip these checks.
		if e.operations.argumentBindings {
			if e.absentValue(value) {
				e.argumentNone = append(e.argumentNone, ArgumentNone{Site: site, Index: position})
				continue
			}
			if fn, parameterIndex, ok := e.boundParameter(value, source.fn); ok {
				e.argumentParameters = append(e.argumentParameters, ArgumentParameter{Site: site, Index: position, Function: fn.SemanticKey, ParamIndex: parameterIndex})
				continue
			}
		}
		if !e.operations.argumentFunctions {
			continue
		}
		var function *functionDescriptor
		switch {
		case ast.IsFunctionExpressionOrArrowFunction(value):
			if record := e.functionNodes[value]; record != nil && record.node == value {
				function = record
			}
		case ast.IsIdentifier(value), ast.IsPropertyAccessExpression(value):
			function = e.certainBindingTarget(e.checker.GetSymbolAtLocation(value))
		}
		if function != nil {
			e.argumentCandidates = append(e.argumentCandidates, ArgumentFunction{
				Site: site, Index: position, Ref: e.sourceNodeID("site", "site-v1", value), Target: function.SemanticKey,
			})
		}
	}
}

// absentValue reports null, a void expression or the global undefined.
func (e *extractor) absentValue(value *ast.Node) bool {
	switch {
	case value.Kind == ast.KindNullKeyword, ast.IsVoidExpression(value):
		return true
	case ast.IsIdentifier(value):
		return e.checker.IsUndefinedSymbol(e.checker.GetSymbolAtLocation(value))
	}
	return false
}

// keepArgumentFunctions keeps a candidate only when the file has its fn_ref
// with the same target and the reference has the call's attribution.
func (e *extractor) keepArgumentFunctions(refs []FnRef) {
	if len(e.argumentCandidates) == 0 {
		return
	}
	known := make(map[[2]string]bool, len(refs))
	for _, ref := range refs {
		known[[2]string{ref.SemanticKey, ref.ToSemanticKey}] = true
	}
	for _, candidate := range e.argumentCandidates {
		call, callOK := e.sites[candidate.Site]
		ref, refOK := e.sites[candidate.Ref]
		if known[[2]string{candidate.Ref, candidate.Target}] && callOK && refOK && call.Owner == ref.Owner && call.UnsupportedReason == ref.UnsupportedReason {
			e.argumentFunctions = append(e.argumentFunctions, candidate)
		}
	}
	e.argumentCandidates = e.argumentCandidates[:0]
}

// keepCallbackBindings retains rows whose functions, call evidence and
// referenced entities survived keepModuleFiles.
func keepCallbackBindings(snap *Snapshot, hasFunction func(string) bool) {
	snap.FunctionEnclosures = slices.DeleteFunc(snap.FunctionEnclosures, func(item FunctionEnclosure) bool {
		return !hasFunction(item.Outer) || !hasFunction(item.Inner)
	})
	unresolved := make(map[string]bool, len(snap.CallsUnresolved))
	for _, item := range snap.CallsUnresolved {
		unresolved[item.SemanticKey] = true
	}
	unknownEscapes := make(map[string]bool)
	for _, item := range snap.FunctionEscapes {
		if item.Unknown {
			unknownEscapes[item.Site] = true
		}
	}
	snap.ParameterCalls = slices.DeleteFunc(snap.ParameterCalls, func(item ParameterUse) bool {
		return !hasFunction(item.Function) || !unresolved[item.Site]
	})
	snap.ParameterEscapes = slices.DeleteFunc(snap.ParameterEscapes, func(item ParameterUse) bool {
		return !hasFunction(item.Function) || !unknownEscapes[item.Site]
	})
	edges := make(map[string]bool, len(snap.CallEdges))
	for _, item := range snap.CallEdges {
		edges[item.SemanticKey] = true
	}
	refs := make(map[[2]string]bool, len(snap.FnRefs))
	for _, item := range snap.FnRefs {
		refs[[2]string{item.SemanticKey, item.ToSemanticKey}] = true
	}
	snap.ArgumentFunctions = slices.DeleteFunc(snap.ArgumentFunctions, func(item ArgumentFunction) bool {
		return !edges[item.Site] || !refs[[2]string{item.Ref, item.Target}]
	})
	snap.ArgumentParameters = slices.DeleteFunc(snap.ArgumentParameters, func(item ArgumentParameter) bool {
		return !edges[item.Site] || !hasFunction(item.Function)
	})
	snap.ArgumentNone = slices.DeleteFunc(snap.ArgumentNone, func(item ArgumentNone) bool { return !edges[item.Site] })
}

func mergeCallbackBindings(into, partial *Snapshot) {
	into.FunctionEnclosures = mergeByEntityID(into.FunctionEnclosures, partial.FunctionEnclosures, func(item FunctionEnclosure) string {
		return item.Outer + "\x00" + item.Inner
	})
	use := func(item ParameterUse) string {
		return item.Site + "\x00" + item.Function + "\x00" + strconv.Itoa(item.Index)
	}
	into.ParameterCalls = mergeByEntityID(into.ParameterCalls, partial.ParameterCalls, use)
	into.ParameterEscapes = mergeByEntityID(into.ParameterEscapes, partial.ParameterEscapes, use)
	into.ArgumentFunctions = mergeByEntityID(into.ArgumentFunctions, partial.ArgumentFunctions, func(item ArgumentFunction) string {
		return item.Site + "\x00" + strconv.Itoa(item.Index) + "\x00" + item.Ref + "\x00" + item.Target
	})
	into.ArgumentParameters = mergeByEntityID(into.ArgumentParameters, partial.ArgumentParameters, func(item ArgumentParameter) string {
		return item.Site + "\x00" + strconv.Itoa(item.Index) + "\x00" + item.Function + "\x00" + strconv.Itoa(item.ParamIndex)
	})
	into.ArgumentNone = mergeByEntityID(into.ArgumentNone, partial.ArgumentNone, func(item ArgumentNone) string {
		return item.Site + "\x00" + strconv.Itoa(item.Index)
	})
}

func sortCallbackBindings(snap *Snapshot) {
	slices.SortFunc(snap.FunctionEnclosures, func(a, b FunctionEnclosure) int {
		return cmp.Or(strings.Compare(a.Outer, b.Outer), strings.Compare(a.Inner, b.Inner))
	})
	snap.FunctionEnclosures = slices.Compact(snap.FunctionEnclosures)
	use := func(a, b ParameterUse) int {
		return cmp.Or(strings.Compare(a.Site, b.Site), strings.Compare(a.Function, b.Function), cmp.Compare(a.Index, b.Index))
	}
	slices.SortFunc(snap.ParameterCalls, use)
	snap.ParameterCalls = slices.Compact(snap.ParameterCalls)
	slices.SortFunc(snap.ParameterEscapes, use)
	snap.ParameterEscapes = slices.Compact(snap.ParameterEscapes)
	slices.SortFunc(snap.ArgumentFunctions, func(a, b ArgumentFunction) int {
		return cmp.Or(strings.Compare(a.Site, b.Site), cmp.Compare(a.Index, b.Index), strings.Compare(a.Ref, b.Ref), strings.Compare(a.Target, b.Target))
	})
	snap.ArgumentFunctions = slices.Compact(snap.ArgumentFunctions)
	slices.SortFunc(snap.ArgumentParameters, func(a, b ArgumentParameter) int {
		return cmp.Or(strings.Compare(a.Site, b.Site), cmp.Compare(a.Index, b.Index), strings.Compare(a.Function, b.Function), cmp.Compare(a.ParamIndex, b.ParamIndex))
	})
	snap.ArgumentParameters = slices.Compact(snap.ArgumentParameters)
	slices.SortFunc(snap.ArgumentNone, func(a, b ArgumentNone) int {
		return cmp.Or(strings.Compare(a.Site, b.Site), cmp.Compare(a.Index, b.Index))
	})
	snap.ArgumentNone = slices.Compact(snap.ArgumentNone)
}
