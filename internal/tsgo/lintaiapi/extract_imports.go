package lintaiapi

import (
	"slices"
	"strings"

	"github.com/bigbizze/lintai/internal/tsgo/internal/ast"
	"github.com/bigbizze/lintai/internal/tsgo/internal/module"
	"github.com/bigbizze/lintai/internal/tsgo/internal/tspath"
)

func sortedAmbientOrigins(origins []AmbientImportOrigin) []AmbientImportOrigin {
	slices.SortFunc(origins, func(a, b AmbientImportOrigin) int {
		if cmp := strings.Compare(a.OriginKind, b.OriginKind); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Origin, b.Origin)
	})
	return slices.Compact(origins)
}

func (e *extractor) collectImport(node *ast.Node, moduleSpecifier *ast.Node, form string, typeOnly bool, owner *functionState, origin observationOrigin) {
	if !e.validateOrigin(origin, "collectImport", node) {
		return
	}
	file := ast.GetSourceFileOfNode(node)
	if file == nil {
		return
	}
	if moduleSpecifier == nil || !ast.IsStringLiteralLike(moduleSpecifier) {
		return
	}
	specifier := moduleSpecifier.Text()
	fromPath := e.sourceFilePath(file).relative
	toPath := specifier
	internal := false
	unresolved := false
	packageName := ""
	var ambientModule string
	var ambientOrigins []AmbientImportOrigin
	if resolved := e.resolveModuleSpecifier(file, moduleSpecifier); resolved.IsResolved() {
		cs := e.host.FS().CaseSensitivity()
		resolvedPath := normalizeSlash(resolved.ResolvedFileName.AsString())
		var info fileInfo
		if sf := e.program.GetSourceFile(resolved.ResolvedFileName); sf != nil {
			info = e.fileInfo(sf)
		} else {
			path := resolvedPath
			if e.programState.plan != nil {
				if planned, ok := e.programState.plan.ownedByKey[cs.PathKey(tspath.RootedPath(resolved.ResolvedFileName))]; ok {
					path = planned
				}
			}
			info = e.classifyPath(path, tspath.IsDeclarationFileName(path), false)
		}
		if info.class == fileWorkspaceSource || info.class == fileWorkspaceDeclaration {
			internal = true
			toPath = info.physical
		}
		packageName = packageNameForResolvedImport(
			resolved,
			e.trimWorkspaceRoot(resolvedPath),
			e.trimWorkspaceRoot(resolved.OriginalPath.AsString()),
			specifier,
			internal,
			cs,
		)
		if packageName == "" && info.class == filePackage {
			packageName = info.packageName
			if strings.HasPrefix(specifier, "@types/") {
				if pkg, ok := packageNameFromNodeModulesPath(e.trimWorkspaceRoot(e.realPath(resolvedPath)), true, cs); ok {
					packageName = pkg
				}
			}
		}
	} else {
		// The checker derives import attributes from the actual specifier. Its
		// location lookup does not recognize every require() expression.
		symbol := e.checker.GetSymbolAtLocation(moduleSpecifier)
		if symbol == nil && form == ImportFormRequire {
			symbol = e.checker.ResolveExternalModuleName(moduleSpecifier, nil)
		}
		if symbol != nil {
			ambientModule, ambientOrigins = e.ambientImport(symbol)
		} else {
			unresolved = true
		}
	}
	location := e.nodeLocation(file, node)
	semanticKey := e.registerSite(node, e.callSourceFor(node, owner))
	e.trackImport(semanticKey, node, form, specifier)
	importedSymbols, hasDefaultImport, hasNamespaceImport, hasNamedImports := extractImportedSymbols(node, typeOnly)
	e.imports = append(e.imports, ImportEdge{
		EntityID:           semanticKey,
		SemanticKey:        semanticKey,
		Specifier:          specifier,
		FromPath:           fromPath,
		ToPath:             toPath,
		Form:               form,
		Internal:           internal,
		Unresolved:         unresolved,
		Package:            packageName,
		AmbientModule:      ambientModule,
		AmbientOrigins:     ambientOrigins,
		ImportedSymbols:    importedSymbols,
		HasDefaultImport:   hasDefaultImport,
		HasNamespaceImport: hasNamespaceImport,
		HasNamedImports:    hasNamedImports,
		IsTypeOnly:         typeOnly,
		Retained:           e.isRetainedTypeImport(node, typeOnly, importedSymbols),
		Range:              location,
	})
}

// ambientImport uses the declared name, including wildcard patterns, instead
// of the symbol name, which can be a quoted path to a non-ambient file.
func (e *extractor) ambientImport(symbol *ast.Symbol) (string, []AmbientImportOrigin) {
	decl := ast.GetNonAugmentationDeclaration(symbol)
	if decl == nil || !ast.IsModuleDeclaration(decl) || decl.Name() == nil || !ast.IsStringLiteral(decl.Name()) {
		return "", nil
	}
	moduleName := decl.Name().Text()
	if moduleName == "" {
		return "", nil
	}
	var origins []AmbientImportOrigin
	for _, decl := range symbol.Declarations() {
		if decl == nil {
			continue
		}
		kind, origin := e.declarationOrigin(decl)
		if kind != "" && origin != "" && kind != OriginKindAmbientModule {
			origins = append(origins, AmbientImportOrigin{OriginKind: kind, Origin: origin})
		}
	}
	return moduleName, sortedAmbientOrigins(origins)
}

// isRetainedTypeImport reports an import or re-export declaration that tsc
// keeps in the output although every binding is type-only. With
// verbatimModuleSyntax, import { type X } from "m" becomes import {} from "m",
// and export { type X } from "m" becomes export {} from "m". A default or
// namespace binding is a value binding, so it does not need the flag.
func (e *extractor) isRetainedTypeImport(node *ast.Node, typeOnly bool, symbols []ImportedSymbol) bool {
	if typeOnly || !(ast.IsImportDeclaration(node) || ast.IsExportDeclaration(node)) || len(symbols) == 0 || !e.program.Options().VerbatimModuleSyntax.IsTrue() {
		return false
	}
	for _, symbol := range symbols {
		if !symbol.IsTypeOnly {
			return false
		}
	}
	return true
}

// resolveModuleSpecifier returns the program's resolution of a specifier. The
// program does not resolve some specifiers, for example require() calls in
// TypeScript files, so it falls back to the program's resolver.
func (e *extractor) resolveModuleSpecifier(file *ast.SourceFile, moduleSpecifier *ast.Node) *module.ResolvedModule {
	if resolved := e.program.GetResolvedModuleFromModuleSpecifier(file, moduleSpecifier); resolved.IsResolved() {
		return resolved
	}
	mode := e.program.GetModeForUsageLocation(file, moduleSpecifier)
	resolved, _, _ := e.resolver.ResolveModuleName(moduleSpecifier.Text(), file.FileName(), mode, nil)
	return resolved
}

// packageNameFromSpecifier returns the package part of a bare specifier:
// "next" for "next/server" and "@scope/pkg" for "@scope/pkg/sub".
func packageNameFromSpecifier(specifier string) string {
	if specifier == "" || tspath.IsExternalModuleNameRelative(specifier) {
		return ""
	}
	parts := strings.Split(specifier, "/")
	if strings.HasPrefix(specifier, "@") && len(parts) > 1 {
		return parts[0] + "/" + parts[1]
	}
	return parts[0]
}

func normalizeTypesPackageName(packageName string, keepTypesPrefix bool) string {
	if keepTypesPrefix {
		return packageName
	}
	typed, ok := strings.CutPrefix(packageName, "@types/")
	if !ok {
		return packageName
	}
	if scope, name, scoped := strings.Cut(typed, "__"); scoped {
		return "@" + scope + "/" + name
	}
	return typed
}

func hasNodeModulesSegment(path string, cs tspath.CaseSensitivity) bool {
	key := cs.PathKey(tspath.RootedPath(path)).AsString()
	return strings.Contains(key+"/", "/node_modules/")
}

func afterLastNodeModules(fileName string, cs tspath.CaseSensitivity) (string, bool) {
	const marker = "/node_modules/"
	key := cs.Canonicalize(fileName)
	index := strings.LastIndex(key, marker)
	if index < 0 {
		return "", false
	}
	return cs.TrimPrefix(fileName, key[:index+len(marker)])
}

// packageNameFromNodeModulesPath extracts the npm package name from the last
// "/node_modules/" segment of fileName, normalizing @types/scope__name -> @scope/name
// and @types/name -> name unless keepTypesPrefix is true.
func packageNameFromNodeModulesPath(fileName string, keepTypesPrefix bool, cs tspath.CaseSensitivity) (string, bool) {
	after, ok := afterLastNodeModules(fileName, cs)
	if !ok {
		return "", false
	}
	packageName := packageNameFromSpecifier(after)
	if packageName == "" || strings.HasSuffix(packageName, "/") || strings.HasPrefix(packageName, "@") && !strings.Contains(packageName, "/") {
		return "", false
	}
	return normalizeTypesPackageName(packageName, keepTypesPrefix), true
}

func packageNameForResolvedImport(resolved *module.ResolvedModule, resolvedPath, originalPath, specifier string, internal bool, cs tspath.CaseSensitivity) string {
	keepTypesPrefix := strings.HasPrefix(specifier, "@types/")
	if pkg, ok := packageNameFromNodeModulesPath(resolvedPath, keepTypesPrefix, cs); ok {
		return pkg
	}
	if pkg, ok := packageNameFromNodeModulesPath(originalPath, keepTypesPrefix, cs); ok {
		return pkg
	}
	if (internal || resolved.IsExternalLibraryImport) && resolved.PackageId.Name != "" {
		return normalizeTypesPackageName(resolved.PackageId.Name, keepTypesPrefix)
	}
	if resolved.IsExternalLibraryImport {
		return packageNameFromSpecifier(specifier)
	}
	return ""
}

// collectOpaqueImport records an import() or require() whose specifier is
// not a string literal.
func (e *extractor) collectOpaqueImport(node *ast.Node, owner *functionState, origin observationOrigin) {
	if !e.validateOrigin(origin, "collectOpaqueImport", node) {
		return
	}
	file := ast.GetSourceFileOfNode(node)
	if file == nil {
		return
	}
	fromPath := e.sourceFilePath(file).relative
	semanticKey := e.registerSite(node, e.callSourceFor(node, owner))
	e.opaque = append(e.opaque, ImportOpaque{
		EntityID:    semanticKey,
		SemanticKey: semanticKey,
		FromPath:    fromPath,
		Range:       e.nodeLocation(file, node),
	})
}

// extractImportedSymbols returns the bindings that an import declaration,
// a re-export or an import-equals declaration introduces. For a re-export,
// the names are the names that the target module exports.
func extractImportedSymbols(node *ast.Node, isTypeOnly bool) ([]ImportedSymbol, bool, bool, bool) {
	switch {
	case ast.IsExportDeclaration(node):
		return extractReexportedSymbols(node, isTypeOnly)
	case ast.IsImportEqualsDeclaration(node):
		return []ImportedSymbol{{Name: node.Name().Text(), Kind: "namespace", IsTypeOnly: isTypeOnly}}, false, true, false
	case !ast.IsImportDeclaration(node):
		return nil, false, false, false
	}
	decl := node.AsImportDeclaration()
	if decl.ImportClause == nil {
		return nil, false, false, false
	}
	clause := decl.ImportClause.AsImportClause()
	if clause == nil {
		return nil, false, false, false
	}

	symbols := make([]ImportedSymbol, 0, 4)
	hasDefaultImport := false
	hasNamespaceImport := false
	hasNamedImports := false

	if name := clause.Name(); name != nil {
		hasDefaultImport = true
		symbols = append(symbols, ImportedSymbol{
			Name:       name.Text(),
			Kind:       "default",
			IsTypeOnly: isTypeOnly,
		})
	}
	if clause.NamedBindings == nil {
		return symbols, hasDefaultImport, hasNamespaceImport, hasNamedImports
	}

	switch clause.NamedBindings.Kind {
	case ast.KindNamespaceImport:
		hasNamespaceImport = true
		if name := clause.NamedBindings.Name(); name != nil {
			symbols = append(symbols, ImportedSymbol{
				Name:       name.Text(),
				Kind:       "namespace",
				IsTypeOnly: clause.NamedBindings.IsTypeOnly(),
			})
		}
	case ast.KindNamedImports:
		hasNamedImports = true
		for _, specifier := range clause.NamedBindings.Elements() {
			if specifier == nil || specifier.Name() == nil {
				continue
			}
			symbols = append(symbols, ImportedSymbol{
				Name:       specifier.Name().Text(),
				Kind:       "named",
				IsTypeOnly: specifier.IsTypeOnly() || isTypeOnly,
			})
		}
	}
	return symbols, hasDefaultImport, hasNamespaceImport, hasNamedImports
}

func extractReexportedSymbols(node *ast.Node, isTypeOnly bool) ([]ImportedSymbol, bool, bool, bool) {
	clause := node.AsExportDeclaration().ExportClause
	if clause == nil {
		return nil, false, false, false
	}
	if clause.Kind == ast.KindNamespaceExport {
		return []ImportedSymbol{{Name: clause.Name().Text(), Kind: "namespace", IsTypeOnly: isTypeOnly}}, false, true, false
	}
	symbols := make([]ImportedSymbol, 0, 4)
	for _, specifier := range clause.Elements() {
		if specifier == nil || specifier.Name() == nil {
			continue
		}
		nameNode := specifier.Name()
		if property := specifier.PropertyName(); property != nil {
			nameNode = property
		}
		symbols = append(symbols, ImportedSymbol{
			Name:       nameNode.Text(),
			Kind:       "named",
			IsTypeOnly: specifier.IsTypeOnly() || isTypeOnly,
		})
	}
	return symbols, false, false, len(symbols) > 0
}
