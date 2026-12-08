package lintaiapi

import (
	"fmt"

	"github.com/bigbizze/lintai/internal/tsgo/internal/ast"
	"github.com/bigbizze/lintai/internal/tsgo/internal/checker"
)

// collectCallArguments publishes the arguments before the first spread. Each
// argument site uses the raw argument node and the source of its call.
func (e *extractor) collectCallArguments(source callSource, call string, node *ast.Node, origin observationOrigin) {
	if !e.validateOrigin(origin, "call arguments", node) {
		return
	}
	if ast.IsTaggedTemplateExpression(node) {
		e.callArgumentsIncomplete = append(e.callArgumentsIncomplete, CallArgumentsIncomplete{Call: call, Reason: "unsupported"})
		return
	}
	for position, argument := range node.Arguments() {
		if ast.IsSpreadElement(argument) {
			e.callArgumentsIncomplete = append(e.callArgumentsIncomplete, CallArgumentsIncomplete{Call: call, Reason: "spread"})
			return
		}
		site := e.registerSite(argument, source)
		if site == "" {
			continue
		}
		e.callArguments = append(e.callArguments, CallArgument{Call: call, Position: position, Site: site})
		// An unwrapped literal import is also an import site. Give it the
		// import's tracking key so that the key does not depend on imports demand.
		switch {
		case ast.IsImportCall(argument):
			if specifiers := argument.Arguments(); len(specifiers) > 0 && ast.IsStringLiteralLike(specifiers[0]) {
				e.trackImport(site, argument, ImportFormDynamic, specifiers[0].Text())
			}
		case ast.IsRequireCall(argument, true):
			e.trackImport(site, argument, ImportFormRequire, argument.Arguments()[0].Text())
		}
		if e.operations.parameterBindings {
			e.bindArgument(site, argument, origin)
		}
	}
}

// bindArgument links a plain identifier argument to the parameter it names,
// or marks it unsupported when it can hold a parameter value lintai does not follow.
func (e *extractor) bindArgument(site string, argument *ast.Node, origin observationOrigin) {
	if !e.validateOrigin(origin, "argument binding", argument) {
		return
	}
	value := ast.SkipOuterExpressions(argument, ast.OEKAll)
	if value == nil || !ast.IsIdentifier(value) {
		return
	}
	if e.operations.visits != nil {
		e.operations.visits.parameterBindings++
	}
	symbol := e.checker.GetSymbolAtLocation(value)
	if symbol == nil {
		e.parameterUnsupported = append(e.parameterUnsupported, ParameterReferenceUnsupported{Site: site, Reason: "unresolved"})
		return
	}
	declaration := symbol.ValueDeclaration()
	if declaration == nil {
		return
	}
	unsupported := func(reason string) {
		e.parameterUnsupported = append(e.parameterUnsupported, ParameterReferenceUnsupported{Site: site, Reason: reason})
	}
	switch {
	case ast.IsParameterDeclaration(declaration) && ast.IsIdentifier(declaration.Name()):
		if function, position, ok := e.parameterOf(declaration); ok {
			e.parameterReferences = append(e.parameterReferences, ParameterReference{Site: site, Function: function, Position: position})
		} else {
			unsupported("unsupported")
		}
	case ast.IsBindingElement(declaration) && ast.IsParameterDeclaration(ast.GetRootDeclaration(declaration)):
		unsupported("destructured")
	case ast.IsVariableDeclaration(declaration) || ast.IsBindingElement(declaration) && ast.IsVariableDeclaration(ast.GetRootDeclaration(declaration)):
		root := ast.GetRootDeclaration(declaration)
		if ast.FindAncestor(root.Parent, ast.IsFunctionLike) != nil ||
			root.Flags&ast.NodeFlagsAmbient == 0 && !ast.IsVarConstLike(root) {
			unsupported("alias")
		}
	}
}

// parameterOf returns the collected function of a parameter and its position
// without a leading this parameter, as signature_param numbers it.
func (e *extractor) parameterOf(parameter *ast.Node) (string, int, bool) {
	function := parameter.Parent
	if function == nil || function.Body() == nil {
		return "", 0, false
	}
	record := e.functionNodes[function]
	if record == nil {
		return "", 0, false
	}
	position := 0
	for _, candidate := range function.Parameters() {
		if ast.IsThisParameter(candidate) {
			continue
		}
		if candidate == parameter {
			return record.SemanticKey, position, true
		}
		position++
	}
	return "", 0, false
}

// collectParameterAssignment records a write to a parameter binding: an
// assignment target, or a var redeclaration of the parameter that has a value.
func (e *extractor) collectParameterAssignment(node *ast.Node, origin observationOrigin) {
	if !e.validateOrigin(origin, "parameter assignment", node) {
		return
	}
	parent := node.Parent
	if parent == nil {
		return
	}
	var lookup func() *ast.Symbol
	if (ast.IsVariableDeclaration(parent) || ast.IsBindingElement(parent)) && parent.Name() == node {
		root := ast.GetRootDeclaration(parent)
		if !ast.IsVariableDeclaration(root) {
			return
		}
		list := root.Parent
		inLoopHead := list != nil && list.Parent != nil && (ast.IsForInStatement(list.Parent) || ast.IsForOfStatement(list.Parent)) && list.Parent.Initializer() == list
		if root.Initializer() == nil && !inLoopHead {
			return
		}
		lookup = func() *ast.Symbol { return e.checker.GetSymbolAtLocation(node) }
	} else {
		target := node
		for target.Parent != nil && ast.IsOuterExpression(target.Parent, ast.OEKAll) && target.Parent.Expression() == target {
			target = target.Parent
		}
		if !ast.IsAssignmentTarget(target) {
			return
		}
		if ast.IsShorthandPropertyAssignment(parent) && parent.Name() == node {
			lookup = func() *ast.Symbol { return e.checker.GetShorthandAssignmentValueSymbol(parent) }
		} else {
			lookup = func() *ast.Symbol { return e.checker.GetSymbolAtLocation(node) }
		}
	}
	if e.operations.visits != nil {
		e.operations.visits.parameterBindings++
	}
	symbol := lookup()
	if symbol == nil {
		return
	}
	declaration := symbol.ValueDeclaration()
	if declaration == nil || !ast.IsParameterDeclaration(declaration) || !ast.IsIdentifier(declaration.Name()) {
		return
	}
	if function, position, ok := e.parameterOf(declaration); ok {
		e.parameterAssignments = append(e.parameterAssignments, ParameterAssignment{Function: function, Position: position})
	}
}

// collectFunctionOwner uses the source that site ownership would compute for
// a site at the function node.
func (e *extractor) collectFunctionOwner(record *functionDescriptor, source callSource, node *ast.Node, origin observationOrigin) {
	if !e.validateOrigin(origin, "function owner", node) {
		return
	}
	if e.operations.visits != nil {
		e.operations.visits.functionOwners++
	}
	owner := FunctionOwner{Function: record.SemanticKey}
	switch {
	case source.reason != "":
		owner.UnsupportedReason = source.reason
	case source.module:
		owner.Owner = moduleID(source.path)
	default:
		owner.Owner = source.key
	}
	e.functionOwners = append(e.functionOwners, owner)
}

// classifyDeclarationInitializer applies the closed variable initializer
// population to a variable declaration in a primary file.
func (e *extractor) classifyDeclarationInitializer(origin observationOrigin, fact *DeclarationFact, node *ast.Node) {
	// A re-exported declaration can be in another file than the root.
	if !e.validateOrigin(origin, "declaration initializer", nil) {
		return
	}
	if !ast.IsVariableDeclaration(node) && !ast.IsBindingElement(node) {
		return
	}
	file := ast.GetSourceFileOfNode(node)
	if file == nil || !e.operations.moduleFiles[normalizeSlash(file.FileName().AsString())] {
		return
	}
	if e.operations.visits != nil {
		e.operations.visits.declarationInitializers++
	}
	var value *ast.Node
	if ast.IsVariableDeclaration(node) && node.Initializer() != nil {
		value = ast.SkipOuterExpressions(node.Initializer(), ast.OEKParentheses|ast.OEKSatisfies)
	}
	functionValue := value != nil && ast.IsFunctionExpressionOrArrowFunction(value)
	initializer, reason := "", ""
	switch {
	case !functionValue && !e.variableCallable(node):
		return
	case !ast.IsVarConstLike(node):
		reason = "mutable"
	case ast.IsBindingElement(node):
		reason = "reference"
	case value == nil:
		reason = "unsupported"
	case functionValue:
		if record := e.functionNodes[value]; record != nil {
			initializer = record.SemanticKey
		} else {
			reason = "unsupported"
		}
	case ast.IsAsExpression(value) || ast.IsTypeAssertion(value) || ast.IsNonNullExpression(value):
		reason = "assertion"
	case ast.IsCallExpression(value) || ast.IsNewExpression(value) || ast.IsTaggedTemplateExpression(value):
		reason = "call"
	case ast.IsIdentifier(value) || ast.IsPropertyAccessExpression(value) || ast.IsElementAccessExpression(value):
		reason = "reference"
	default:
		reason = "unsupported"
	}
	var err error
	fact.Initializer, fact.InitializerIncomplete, err = mergeDeclarationInitializer(fact.ID, fact.Initializer, fact.InitializerIncomplete, initializer, reason)
	if err != nil && e.originError == nil {
		e.originError = err
	}
}

// variableCallable reports a variable whose checked type can be called,
// including any, unknown and types that the checker calls as Function.
func (e *extractor) variableCallable(node *ast.Node) bool {
	symbol := node.Symbol()
	if symbol == nil {
		return true
	}
	t := e.checker.GetTypeOfSymbol(symbol)
	if t == nil || t.Flags()&checker.TypeFlagsAnyOrUnknown != 0 {
		return true
	}
	t = e.checker.GetNonNullableType(t)
	members := []*checker.Type{t}
	if t.Flags()&checker.TypeFlagsUnion != 0 {
		members = t.Types()
	}
	var function *checker.Type
	for _, member := range members {
		if len(e.checker.GetSignaturesOfType(member, checker.SignatureKindCall)) > 0 {
			return true
		}
		if member.Flags()&checker.TypeFlagsNever != 0 || len(e.checker.GetSignaturesOfType(member, checker.SignatureKindConstruct)) > 0 {
			continue
		}
		if function == nil {
			global := e.checker.GetGlobalSymbol("Function", ast.SymbolFlagsType, nil)
			if global == nil {
				continue
			}
			function = e.checker.GetDeclaredTypeOfSymbol(global)
		}
		if function != nil && e.checker.IsTypeAssignableTo(member, function) {
			return true
		}
	}
	return false
}

// mergeDeclarationInitializer combines two classifications of one
// declaration. A reason wins over no row; any other difference is an error.
func mergeDeclarationInitializer(id, initializer, reason, otherInitializer, otherReason string) (string, string, error) {
	if initializer == "" && reason == "" {
		initializer, reason = otherInitializer, otherReason
	} else if (otherInitializer != "" || otherReason != "") && (initializer != otherInitializer || reason != otherReason) {
		return "", "", fmt.Errorf("inconsistent initializer classifications for declaration %s", id)
	}
	if initializer != "" && reason != "" {
		return "", "", fmt.Errorf("inconsistent initializer classifications for declaration %s", id)
	}
	return initializer, reason, nil
}
