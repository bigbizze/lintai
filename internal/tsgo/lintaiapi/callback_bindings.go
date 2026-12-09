package lintaiapi

import (
	"cmp"
	"slices"
	"strings"

	"github.com/bigbizze/lintai/internal/tsgo/internal/ast"
)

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

// parameterIndex tracks assigned or rebound parameter declarations and
// functions with dynamic scope, built during walkFunctions.
type parameterIndex struct {
	assigned map[*ast.Node]bool
	dynamic  map[*ast.Node]bool
	names    map[string]int
	stack    []*ast.Node
}

func newParameterIndex() *parameterIndex {
	return &parameterIndex{
		assigned: make(map[*ast.Node]bool),
		dynamic:  make(map[*ast.Node]bool),
		names:    make(map[string]int),
	}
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
func sharesInvocation(owner *functionState, fn *ast.Node) bool {
	for current := owner; current != nil && current.record != nil; current = current.decoratorOwner {
		if current.record.node == fn {
			return true
		}
		if !freshInlineCallback(current.record.node) {
			return false
		}
	}
	return false
}

// boundParameter returns the collected function and runtime index of the
// eligible parameter that identifier names, when owner shares its invocation.
func (e *extractor) boundParameter(identifier *ast.Node, owner *functionState) (*functionDescriptor, int, bool) {
	if owner == nil || identifier == nil || !ast.IsIdentifier(identifier) {
		return nil, 0, false
	}
	symbol := e.checker.GetSymbolAtLocation(identifier)
	if symbol == nil {
		return nil, 0, false
	}
	parameter := symbol.ValueDeclaration()
	if parameter == nil || !ast.IsParameterDeclaration(parameter) || !ast.IsIdentifier(parameter.Name()) || parameter.Parent == nil {
		return nil, 0, false
	}
	fn := parameter.Parent
	record, index, ok := e.parameterOf(parameter)
	if !ok || !sharesInvocation(owner, fn) {
		return nil, 0, false
	}
	declaration := parameter.AsParameterDeclaration()
	if declaration.Initializer != nil || declaration.DotDotDotToken != nil {
		return nil, 0, false
	}
	if e.parameters == nil || e.parameters.dynamic[fn] || e.parameters.assigned[parameter] {
		return nil, 0, false
	}
	return record, index, true
}

func (p *parameterIndex) enterFunction(fn *ast.Node) []string {
	p.stack = append(p.stack, fn)
	parameters := fn.Parameters()
	if len(parameters) == 0 {
		return nil
	}
	var pushed []string
	// A duplicate parameter name or a function declaration directly in the
	// body leaves one symbol for several bindings, so mark every identifier
	// parameter with that name assigned.
	bindings := make(map[string]int, len(parameters))
	var bind func(name *ast.Node)
	bind = func(name *ast.Node) {
		switch {
		case name == nil:
		case ast.IsIdentifier(name):
			bindings[name.Text()]++
		case ast.IsBindingPattern(name):
			for _, element := range name.Elements() {
				bind(element.Name())
			}
		}
	}
	for _, parameter := range parameters {
		if ast.IsThisParameter(parameter) {
			continue
		}
		name := parameter.Name()
		bind(name)
		if name != nil && ast.IsIdentifier(name) {
			text := name.Text()
			p.names[text]++
			pushed = append(pushed, text)
		}
	}
	if len(pushed) > 0 {
		if body := fn.Body(); body != nil && ast.IsBlock(body) {
			for _, statement := range body.Statements() {
				if !ast.IsFunctionDeclaration(statement) || statement.Body() == nil {
					continue
				}
				if name := statement.Name(); name != nil && ast.IsIdentifier(name) && bindings[name.Text()] > 0 {
					bindings[name.Text()]++
				}
			}
		}
		for _, parameter := range parameters {
			if ast.IsThisParameter(parameter) {
				continue
			}
			if name := parameter.Name(); name != nil && ast.IsIdentifier(name) && bindings[name.Text()] > 1 {
				p.assigned[parameter] = true
			}
		}
	}
	return pushed
}

func (p *parameterIndex) leaveFunction(pushed []string) {
	p.stack = p.stack[:len(p.stack)-1]
	for _, name := range pushed {
		if p.names[name] <= 1 {
			delete(p.names, name)
		} else {
			p.names[name]--
		}
	}
}

func (p *parameterIndex) markDynamic() {
	for _, fn := range p.stack {
		p.dynamic[fn] = true
	}
}

func (e *extractor) indexParameterNode(node *ast.Node) {
	switch {
	case ast.IsWithStatement(node):
		e.parameters.markDynamic()
	case ast.IsIdentifier(node):
		name := node.Text()
		if name == "arguments" {
			e.parameters.markDynamic()
		}
		if e.parameters.names[name] > 0 && (isAssignedName(node) || isInitializedVarBinding(node)) {
			if symbol := e.assignedSymbol(node); symbol != nil {
				declaration := symbol.ValueDeclaration()
				if declaration != nil && ast.IsParameterDeclaration(declaration) && ast.IsIdentifier(declaration.Name()) {
					e.parameters.assigned[declaration] = true
				}
			}
		}
	case ast.IsCallExpression(node):
		if callee := ast.SkipOuterExpressions(node.Expression(), ast.OEKAll); ast.IsIdentifier(callee) && callee.Text() == "eval" {
			e.parameters.markDynamic()
		}
	}
}

func (e *extractor) assignedSymbol(node *ast.Node) *ast.Symbol {
	if parent := node.Parent; parent != nil && ast.IsShorthandPropertyAssignment(parent) && parent.Name() == node {
		return e.checker.GetShorthandAssignmentValueSymbol(parent)
	}
	return e.checker.GetSymbolAtLocation(node)
}

func isInitializedVarBinding(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil || (!ast.IsVariableDeclaration(parent) && !ast.IsBindingElement(parent)) || parent.Name() != node {
		return false
	}
	root := ast.GetRootDeclaration(parent)
	if !ast.IsVariableDeclaration(root) {
		return false
	}
	if root.Initializer() != nil {
		return true
	}
	list := root.Parent
	return list != nil && list.Parent != nil &&
		(ast.IsForInStatement(list.Parent) || ast.IsForOfStatement(list.Parent)) &&
		list.Parent.Initializer() == list
}

func (e *extractor) emitParameterAssignments() {
	if e.parameters == nil {
		return
	}
	for declaration := range e.parameters.assigned {
		if function, position, ok := e.parameterOf(declaration); ok {
			e.parameterAssignments = append(e.parameterAssignments, ParameterAssignment{
				Function: function.SemanticKey,
				Position: position,
			})
		}
	}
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
	if fn, index, ok := e.boundParameter(callee, source.owner); ok {
		e.parameterCalls = append(e.parameterCalls, ParameterUse{Site: site, Function: fn.SemanticKey, Index: index})
	}
}

func (e *extractor) recordParameterEscape(source callSource, value *ast.Node, site string) {
	if fn, index, ok := e.boundParameter(value, source.owner); ok {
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
			if fn, parameterIndex, ok := e.boundParameter(value, source.owner); ok {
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

func mergeCallbackBindings(into, partial *Snapshot) {
	into.ParameterCalls = append(into.ParameterCalls, partial.ParameterCalls...)
	into.ParameterEscapes = append(into.ParameterEscapes, partial.ParameterEscapes...)
	into.ArgumentFunctions = append(into.ArgumentFunctions, partial.ArgumentFunctions...)
	into.ArgumentParameters = append(into.ArgumentParameters, partial.ArgumentParameters...)
	into.ArgumentNone = append(into.ArgumentNone, partial.ArgumentNone...)
}

func sortCallbackBindings(snap *Snapshot) {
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
