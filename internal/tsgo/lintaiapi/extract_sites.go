package lintaiapi

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bigbizze/lintai/internal/tsgo/internal/ast"
	"github.com/bigbizze/lintai/internal/tsgo/internal/core"
	"github.com/bigbizze/lintai/internal/tsgo/internal/scanner"
	"github.com/bigbizze/lintai/internal/tsgo/internal/tspath"
)

func (e *extractor) walkFacts(node *ast.Node, currentFunction *functionState, origin observationOrigin, fileState *fileWalkState) {
	if e.programState.visits != nil {
		e.programState.visits.walkFacts++
	}
	if node == nil {
		return
	}
	if !e.validateOrigin(origin, "source-site traversal", node) {
		return
	}
	if e.demand.has(DemandSuspensions) {
		if node.Kind == ast.KindAwaitExpression {
			e.collectSuspension(node, "await", currentFunction, origin)
		} else if node.Kind == ast.KindForOfStatement && node.AsForInOrOfStatement().AwaitModifier != nil {
			e.collectSuspension(node, "for_await", currentFunction, origin)
		} else if node.Kind == ast.KindVariableDeclarationList && ast.IsVarAwaitUsing(node) {
			e.collectSuspension(node, "await_using", currentFunction, origin)
		}
	}
	if e.demand.has(DemandAccesses) && ast.IsPropertyAccessExpression(node) {
		e.collectAccess(node, currentFunction, origin)
	}
	if e.demand.has(DemandImports) {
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
	case e.demand.has(DemandTypeRefs) && ast.IsTypeReferenceNode(node):
		e.collectTypeRef(node.AsTypeReferenceNode().TypeName, node.AsTypeReferenceNode().TypeName.AsNode(), currentFunction, origin)
	case e.demand.has(DemandTypeRefs) && ast.IsExpressionWithTypeArguments(node):
		expression := node.AsExpressionWithTypeArguments().Expression
		e.collectTypeRef(expression.AsNode(), expression.AsNode(), currentFunction, origin)
	case e.demand.has(DemandCalls) && (ast.IsCallExpression(node) || ast.IsNewExpression(node) || ast.IsTaggedTemplateExpression(node)) && !ast.IsImportCall(node) && !ast.IsRequireCall(node, false):
		e.collectCall(e.callSourceFor(node, currentFunction), node, origin, fileState)
	}
	if e.demand.has(DemandAssertions) && isTypeAssertionNode(node) {
		e.collectTypeAssertion(node, currentFunction, origin)
	}
	if fileState.ambientFile != nil {
		switch node.Kind {
		case ast.KindIdentifier:
			e.matchAmbient(fileState.ambientFile, node, currentFunction, origin)
			e.matchGlobalRef(fileState.ambientFile, node, currentFunction, origin)
		case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression, ast.KindBindingElement, ast.KindShorthandPropertyAssignment, ast.KindPropertyAssignment:
			e.matchAmbientMember(fileState.ambientFile, node, currentFunction, origin)
		}
	}
	if fileState.functionRefs && ast.IsIdentifier(node) {
		e.matchFnRef(node, currentFunction, origin, fileState)
	}

	var functionOwner *functionState
	if ast.IsFunctionLike(node) {
		record := e.functionNodes[node]
		functionOwner = newFunctionState(node, record, currentFunction)
		if record != nil && node.Body() != nil && fileState.functionRefs && createsFunctionValue(node) {
			ref := e.recordFnRef(e.callSourceFor(node, currentFunction), record, node)
			if slot, ok := fileState.pendingArguments[node]; ok {
				e.argumentFunctions = append(e.argumentFunctions, ArgumentFunction{Site: slot.site, Index: slot.index, Ref: ref})
			}
		}
	}
	node.ForEachChild(func(child *ast.Node) bool {
		e.walkFacts(child, e.childFunctionOwner(node, child, currentFunction, functionOwner), origin, fileState)
		return false
	})
}

func (e *extractor) collectSuspension(node *ast.Node, kind string, owner *functionState, origin observationOrigin) {
	if !e.validateOrigin(origin, "collectSuspension", node) {
		return
	}
	file := ast.GetSourceFileOfNode(node)
	if file == nil {
		return
	}
	path := e.sourceFilePath(file).relative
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
	relative := e.sourceFilePath(file).relative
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
		entry = &sourceFilePath{}
		if planned, ok := e.programState.plan.ownedPath(file); ok {
			name = planned
			entry.relative = e.relativePath(name)
		} else {
			entry.info = e.classifyPath(name, file.IsDeclarationFile, e.program.IsSourceFileDefaultLibrary(file.PathKey()))
			entry.relative = entry.info.physical
		}
		entry.quotedIdentity = jsonQuote(e.canonicalFileIdentity(name))
		if e.sourceFilePaths == nil {
			e.sourceFilePaths = make(map[*ast.SourceFile]*sourceFilePath)
		}
		e.sourceFilePaths[file] = entry
	}
	return entry
}

func (e *extractor) fileInfo(file *ast.SourceFile) fileInfo {
	if file == nil {
		return fileInfo{}
	}
	entry := e.sourceFilePath(file)
	if entry.info.class == 0 {
		name := file.FileName().AsString()
		if planned, ok := e.programState.plan.ownedPath(file); ok {
			name = planned
		}
		entry.info = e.classifyPath(name, file.IsDeclarationFile, e.program.IsSourceFileDefaultLibrary(file.PathKey()))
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
	if rest, ok := cs.TrimPrefix(path, root); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		return rest, true
	}
	return "", false
}

func (e *extractor) relativePath(fileName string) string {
	relative, err := filepath.Rel(filepath.FromSlash(e.workspaceRoot), filepath.FromSlash(fileName))
	if err != nil {
		return normalizeSlash(fileName)
	}
	return filepath.ToSlash(relative)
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
