package lintaiapi

import (
	"fmt"
	"strings"
	"time"

	"github.com/bigbizze/lintai/internal/tsgo/internal/ast"
	"github.com/bigbizze/lintai/internal/tsgo/internal/checker"
	"github.com/bigbizze/lintai/internal/tsgo/internal/scanner"
)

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

func newFunctionState(node *ast.Node, record *functionDescriptor, currentFunction *functionState) *functionState {
	state := &functionState{record: record, decoratorOwner: currentFunction}
	if record == nil || node.Body() == nil {
		state.reason = "unsupported_context"
	}
	return state
}

func (e *extractor) walkFunctions(node *ast.Node, currentFunction *functionState, origin observationOrigin) {
	if node == nil {
		return
	}
	if !e.validateOrigin(origin, "function traversal", node) {
		return
	}
	var functionOwner *functionState
	indexedFunction := false
	if ast.IsFunctionLike(node) {
		e.collectFunction(node, currentFunction, origin)
		functionOwner = newFunctionState(node, e.functionNodes[node], currentFunction)
		if e.parameters != nil && node.Body() != nil {
			e.parameters.enterFunction(node)
			indexedFunction = true
		}
	} else if e.parameters != nil {
		e.indexParameterNode(node)
	}
	node.ForEachChild(func(child *ast.Node) bool {
		e.walkFunctions(child, e.childFunctionOwner(node, child, currentFunction, functionOwner), origin)
		return false
	})
	if indexedFunction {
		e.parameters.stack = e.parameters.stack[:len(e.parameters.stack)-1]
	}
}

func (e *extractor) indexFunctions(node *ast.Node) {
	if node == nil {
		return
	}
	if ast.IsFunctionLike(node) && node.Body() != nil {
		file := ast.GetSourceFileOfNode(node)
		if file != nil {
			meta, _, _, _, displayName := functionSyntax(node, file)
			descriptor := &functionDescriptor{SemanticKey: e.sourceNodeID("fn", "function-v1", node), Name: displayName, FilePath: e.sourceFilePath(file).relative, node: node}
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
	stored := e.functionNodes[node]
	if stored == nil {
		return nil
	}
	meta, binding, omitted, containerName, displayName := functionSyntax(node, file)
	nameRange := e.nodeLocation(file, meta.nameNode)
	var returnType string
	var parameterTypes []string
	var observation *FunctionSignatureObservation
	if !omitted && e.demand.has(DemandSignatures) {
		returnType, parameterTypes = e.functionTypes(node, origin)
		value := e.functionSignatureObservation(node, parameterTypes, returnType)
		observation = &value
	}
	source := e.callSourceFor(node, currentFunction)
	owner := source.key
	if source.module {
		owner = moduleID(source.path)
	}
	semanticKey := stored.SemanticKey
	record := Function{
		EntityID:          semanticKey,
		SemanticKey:       semanticKey,
		Name:              displayName,
		Kind:              meta.kind,
		FilePath:          nameRange.File,
		ContainerName:     containerName,
		IsExported:        meta.exported || e.isExportedFunction(node, meta) || binding != nil && (binding.exported || e.isExportedFunction(node, binding)),
		IsAsync:           ast.HasSyntacticModifier(node, ast.ModifierFlagsAsync),
		Owner:             owner,
		UnsupportedReason: source.reason,
		Signature:         observation,
		SignatureOmitted:  omitted,
		Range:             e.nodeLocation(file, node),
	}
	e.trackNull(semanticKey, "function", node)
	e.trackNamed(semanticKey, "function", node)
	e.functions = append(e.functions, record)
	return stored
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
