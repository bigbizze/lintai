package lintaiapi

import (
	"slices"
	"strings"

	"github.com/bigbizze/lintai/internal/tsgo/internal/ast"
	"github.com/bigbizze/lintai/internal/tsgo/internal/checker"
)

// callSource is the caller of a call: a collected function, or module scope.
type callSource struct {
	key    string
	name   string
	path   string
	module bool
	reason string
	owner  *functionState
}

func (e *extractor) callSourceFor(node *ast.Node, currentFunction *functionState) callSource {
	if currentFunction != nil {
		if currentFunction.record == nil {
			path := e.sourceFilePath(ast.GetSourceFileOfNode(node)).relative
			reason := currentFunction.reason
			if reason == "" {
				reason = "unsupported_context"
			}
			return callSource{path: path, reason: reason}
		}
		record := currentFunction.record
		return callSource{key: record.SemanticKey, name: record.Name, path: record.FilePath, owner: currentFunction}
	}
	relative := e.sourceFilePath(ast.GetSourceFileOfNode(node)).relative
	return callSource{key: relative, name: relative, path: relative, module: true}
}

func (source callSource) siteKey() string {
	if source.reason != "" {
		return source.path + "::unsupported"
	}
	return source.key
}

// collectCall records one fact for a call or new expression: a call edge to
// a collected function, an external call, or an unresolved call.
func (e *extractor) collectCall(source callSource, node *ast.Node, origin observationOrigin, fileState *fileWalkState) {
	if !e.validateOrigin(origin, "call", node) {
		return
	}
	site := e.recordRuntimeCall(source, node, fileState)
	if e.demand.has(DemandArguments) && site != "" {
		e.collectCallArguments(source, site, node)
	}
	if e.demand.has(DemandCallDeclarations) && site != "" {
		e.collectCallDeclaration(node, site, origin)
	}
}

func (e *extractor) recordRuntimeCall(source callSource, node *ast.Node, fileState *fileWalkState) string {
	file := ast.GetSourceFileOfNode(node)
	if file == nil {
		return ""
	}
	semanticKey := e.registerSite(node, source)
	target, declaration := e.resolveCallTarget(node)
	location := e.nodeLocation(file, node)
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
	if e.demand.has(DemandArgumentBindings) || e.demand.has(DemandArgumentFunctions) {
		e.recordArgumentBindings(source, node, semanticKey, target, fileState)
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
		if evidence.Unknown && e.demand.has(DemandParameterUses) {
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
func (e *extractor) recordFnRef(source callSource, target *functionDescriptor, node *ast.Node) string {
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
	return semanticKey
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
	if e.demand.has(DemandParameterUses) {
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
func (e *extractor) matchFnRef(node *ast.Node, currentFunction *functionState, origin observationOrigin, fileState *fileWalkState) {
	if e.programState.visits != nil {
		e.programState.visits.matchFnRef++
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
	ref := e.recordFnRef(e.callSourceFor(reference, currentFunction), target, reference)
	if slot, ok := fileState.pendingArguments[reference]; ok && e.certainBindingTarget(symbol) == target {
		e.argumentFunctions = append(e.argumentFunctions, ArgumentFunction{Site: slot.site, Index: slot.index, Ref: ref})
	}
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
