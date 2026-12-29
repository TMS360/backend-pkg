package auditcheck

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type typeRef struct {
	pkg  string // relative package dir inside repo, or external import path
	name string // empty string means the ref denotes a package itself
}

type funcKey struct {
	pkg  string
	recv string
	name string
}

type funcNode struct {
	key     funcKey
	file    string
	line    int
	decl    *ast.FuncDecl
	imports map[string]string
}

type structInfo struct {
	fields   map[string]typeRef
	embedded []typeRef
}

type ifaceInfo struct {
	methods []string
}

type index struct {
	root          string
	modPath       string
	fset          *token.FileSet
	funcs         map[funcKey]*funcNode
	structs       map[typeRef]*structInfo
	ifaces        map[typeRef]*ifaceInfo
	pkgVars       map[string]map[string]typeRef
	returnTypes   map[funcKey]typeRef
	methodsByName map[string][]funcKey
	methodsByType map[typeRef]map[string]bool
	implCache     map[typeRef][]typeRef
}

func newIndex(root string) *index {
	return &index{
		root:          root,
		fset:          token.NewFileSet(),
		funcs:         make(map[funcKey]*funcNode),
		structs:       make(map[typeRef]*structInfo),
		ifaces:        make(map[typeRef]*ifaceInfo),
		pkgVars:       make(map[string]map[string]typeRef),
		returnTypes:   make(map[funcKey]typeRef),
		methodsByName: make(map[string][]funcKey),
		methodsByType: make(map[typeRef]map[string]bool),
		implCache:     make(map[typeRef][]typeRef),
	}
}

func skipDir(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch name {
	case "vendor", "node_modules", "tests", "mocks", "testdata":
		return true
	}
	return false
}

func skipFile(name string) bool {
	if !strings.HasSuffix(name, ".go") {
		return true
	}
	return name == "generated.go" || name == "models_gen.go" || name == "federation.go" ||
		strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_gen.go")
}

func buildIndex(root string) (*index, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve root: %w", err)
	}
	idx := newIndex(absRoot)
	idx.modPath = readModulePath(filepath.Join(absRoot, "go.mod"))

	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != absRoot && skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if skipFile(d.Name()) {
			return nil
		}
		return idx.parseFile(path)
	})
	if err != nil {
		return nil, fmt.Errorf("walk go files: %w", err)
	}
	return idx, nil
}

func readModulePath(goModPath string) string {
	f, err := os.Open(goModPath)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }() // read-only file close error is non-actionable

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module "))
		}
	}
	return ""
}

func (idx *index) parseFile(path string) error {
	fileAST, err := parser.ParseFile(idx.fset, path, nil, 0)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}

	relFile, err := filepath.Rel(idx.root, path)
	if err != nil {
		relFile = path
	}
	relFile = filepath.ToSlash(relFile)
	pkgDir := filepath.ToSlash(filepath.Dir(relFile))
	imports := idx.extractImports(fileAST)

	for _, decl := range fileAST.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			idx.indexGenDecl(pkgDir, imports, d)
		case *ast.FuncDecl:
			idx.indexFuncDecl(pkgDir, relFile, imports, d)
		}
	}
	return nil
}

func (idx *index) extractImports(fileAST *ast.File) map[string]string {
	imports := make(map[string]string, len(fileAST.Imports))
	for _, spec := range fileAST.Imports {
		raw, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		target := idx.normalizeImport(raw)
		alias := filepath.Base(raw)
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		if alias == "_" || alias == "." {
			continue
		}
		imports[alias] = target
	}
	return imports
}

func (idx *index) normalizeImport(imp string) string {
	if idx.modPath == "" {
		return imp
	}
	if imp == idx.modPath {
		return "."
	}
	prefix := idx.modPath + "/"
	if strings.HasPrefix(imp, prefix) {
		return strings.TrimPrefix(imp, prefix)
	}
	return imp
}

func (idx *index) indexGenDecl(pkgDir string, imports map[string]string, d *ast.GenDecl) {
	for _, spec := range d.Specs {
		switch s := spec.(type) {
		case *ast.TypeSpec:
			idx.indexTypeSpec(pkgDir, imports, s)
		case *ast.ValueSpec:
			idx.indexValueSpec(pkgDir, imports, s)
		}
	}
}

func (idx *index) indexTypeSpec(pkgDir string, imports map[string]string, s *ast.TypeSpec) {
	ref := typeRef{pkg: pkgDir, name: s.Name.Name}
	switch t := s.Type.(type) {
	case *ast.StructType:
		info := &structInfo{fields: make(map[string]typeRef)}
		if t.Fields != nil {
			for _, field := range t.Fields.List {
				ft, ok := resolveTypeExpr(pkgDir, imports, field.Type)
				if !ok {
					continue
				}
				if len(field.Names) == 0 {
					info.embedded = append(info.embedded, ft)
					continue
				}
				for _, n := range field.Names {
					info.fields[n.Name] = ft
				}
			}
		}
		idx.structs[ref] = info
	case *ast.InterfaceType:
		info := &ifaceInfo{}
		if t.Methods != nil {
			for _, m := range t.Methods.List {
				for _, n := range m.Names {
					info.methods = append(info.methods, n.Name)
				}
			}
		}
		idx.ifaces[ref] = info
	}
}

func (idx *index) indexValueSpec(pkgDir string, imports map[string]string, s *ast.ValueSpec) {
	if idx.pkgVars[pkgDir] == nil {
		idx.pkgVars[pkgDir] = make(map[string]typeRef)
	}
	for i, name := range s.Names {
		if s.Type != nil {
			if tr, ok := resolveTypeExpr(pkgDir, imports, s.Type); ok {
				idx.pkgVars[pkgDir][name.Name] = tr
				continue
			}
		}
		if i < len(s.Values) {
			if tr, ok := inferLiteralType(pkgDir, imports, s.Values[i]); ok {
				idx.pkgVars[pkgDir][name.Name] = tr
			}
		}
	}
}

func (idx *index) indexFuncDecl(pkgDir, relFile string, imports map[string]string, d *ast.FuncDecl) {
	recv := extractReceiverType(d)
	key := funcKey{pkg: pkgDir, recv: recv, name: d.Name.Name}
	pos := idx.fset.Position(d.Pos())
	idx.funcs[key] = &funcNode{
		key:     key,
		file:    relFile,
		line:    pos.Line,
		decl:    d,
		imports: imports,
	}

	if recv != "" {
		idx.methodsByName[d.Name.Name] = append(idx.methodsByName[d.Name.Name], key)
		tr := typeRef{pkg: pkgDir, name: recv}
		if idx.methodsByType[tr] == nil {
			idx.methodsByType[tr] = make(map[string]bool)
		}
		idx.methodsByType[tr][d.Name.Name] = true
	}

	if d.Type.Results != nil {
		for _, res := range d.Type.Results.List {
			if tr, ok := resolveTypeExpr(pkgDir, imports, res.Type); ok && tr.name != "error" {
				idx.returnTypes[key] = tr
				break
			}
		}
	}
}

func (idx *index) mutationResolvers() []*funcNode {
	var out []*funcNode
	for _, fn := range idx.funcs {
		if strings.EqualFold(fn.key.recv, "mutationResolver") && ast.IsExported(fn.key.name) {
			out = append(out, fn)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].key.name < out[j].key.name
	})
	return out
}

func (idx *index) reachesAudit(start funcKey, cache map[funcKey]bool) bool {
	if cached, ok := cache[start]; ok {
		return cached
	}
	visited := make(map[funcKey]bool)
	result := idx.dfsAudit(start, visited, cache)
	cache[start] = result
	return result
}

func (idx *index) dfsAudit(key funcKey, visited map[funcKey]bool, cache map[funcKey]bool) bool {
	if cached, ok := cache[key]; ok {
		return cached
	}
	if visited[key] {
		return false
	}
	visited[key] = true

	fn := idx.funcs[key]
	if fn == nil || fn.decl.Body == nil {
		return false
	}

	locals := idx.collectLocals(fn)
	found := false
	var callees []funcKey

	ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if idx.isDirectAuditCall(call, fn, locals) {
			found = true
			return false
		}
		callees = append(callees, idx.resolveCallee(call.Fun, fn, locals)...)
		for _, arg := range call.Args {
			callees = append(callees, idx.resolveFuncValue(arg, fn, locals)...)
		}
		return true
	})

	if found {
		cache[key] = true
		return true
	}

	for _, next := range callees {
		if idx.dfsAudit(next, visited, cache) {
			cache[key] = true
			return true
		}
	}
	return false
}

func (idx *index) collectLocals(fn *funcNode) map[string]typeRef {
	locals := make(map[string]typeRef)
	if fn.decl.Recv != nil {
		for _, field := range fn.decl.Recv.List {
			if tr, ok := resolveTypeExpr(fn.key.pkg, fn.imports, field.Type); ok {
				for _, n := range field.Names {
					locals[n.Name] = tr
				}
			}
		}
	}
	if fn.decl.Type.Params != nil {
		for _, field := range fn.decl.Type.Params.List {
			if tr, ok := resolveTypeExpr(fn.key.pkg, fn.imports, field.Type); ok {
				for _, n := range field.Names {
					locals[n.Name] = tr
				}
			}
		}
	}
	ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || assign.Tok != token.DEFINE {
			return true
		}
		if len(assign.Lhs) >= 1 && len(assign.Rhs) == 1 {
			if id, ok := assign.Lhs[0].(*ast.Ident); ok && id.Name != "_" {
				if tr, ok := idx.inferExprType(assign.Rhs[0], fn, locals); ok {
					locals[id.Name] = tr
				}
			}
		}
		return true
	})
	return locals
}

func (idx *index) isDirectAuditCall(call *ast.CallExpr, fn *funcNode, locals map[string]typeRef) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	method := sel.Sel.Name
	recvName := exprTailIdent(sel.X)
	recvType, hasType := idx.inferExprType(sel.X, fn, locals)

	switch method {
	case "Event":
		return isTMNameOrType(recvName, recvType, hasType) || isAuditOrOutbox(recvName, recvType, hasType)
	case "Publish":
		return isTMNameOrType(recvName, recvType, hasType) || isAuditOrOutbox(recvName, recvType, hasType)
	case "Emit", "Record", "Write", "Log", "Create", "Insert", "Enqueue":
		return isAuditOrOutbox(recvName, recvType, hasType)
	default:
		return false
	}
}

func isTMNameOrType(name string, tr typeRef, hasType bool) bool {
	lower := strings.ToLower(name)
	if lower == "tm" || lower == "txmgr" || lower == "txmanager" || lower == "transactionmanager" {
		return true
	}
	if !hasType {
		return false
	}
	tLower := strings.ToLower(tr.name)
	return strings.Contains(tLower, "transactionmanager") ||
		strings.Contains(tLower, "transactionrunner") ||
		tLower == "eventbuilder"
}

func isAuditOrOutbox(name string, tr typeRef, hasType bool) bool {
	lower := strings.ToLower(name)
	if strings.Contains(lower, "outbox") || lower == "audit" || strings.HasSuffix(lower, "audit") || strings.Contains(lower, "auditor") {
		return true
	}
	if !hasType {
		return false
	}
	tLower := strings.ToLower(tr.name)
	pLower := strings.ToLower(tr.pkg)
	return strings.Contains(tLower, "outbox") ||
		strings.Contains(tLower, "audit") ||
		strings.HasSuffix(pLower, "/audit") ||
		strings.HasSuffix(pLower, "/securityaudit") ||
		strings.HasSuffix(pLower, "/outbox")
}

func (idx *index) resolveCallee(fun ast.Expr, fn *funcNode, locals map[string]typeRef) []funcKey {
	switch f := fun.(type) {
	case *ast.Ident:
		key := funcKey{pkg: fn.key.pkg, name: f.Name}
		if _, ok := idx.funcs[key]; ok {
			return []funcKey{key}
		}
		return nil
	case *ast.SelectorExpr:
		return idx.resolveSelectorMethod(f, fn, locals)
	default:
		return nil
	}
}

func (idx *index) resolveFuncValue(arg ast.Expr, fn *funcNode, locals map[string]typeRef) []funcKey {
	switch a := arg.(type) {
	case *ast.Ident:
		key := funcKey{pkg: fn.key.pkg, name: a.Name}
		if _, ok := idx.funcs[key]; ok {
			return []funcKey{key}
		}
		return nil
	case *ast.SelectorExpr:
		return idx.resolveSelectorMethod(a, fn, locals)
	default:
		return nil
	}
}

func (idx *index) resolveSelectorMethod(sel *ast.SelectorExpr, fn *funcNode, locals map[string]typeRef) []funcKey {
	method := sel.Sel.Name
	xt, ok := idx.inferExprType(sel.X, fn, locals)
	if !ok {
		return nil
	}
	if xt.name == "" {
		key := funcKey{pkg: xt.pkg, name: method}
		if _, exists := idx.funcs[key]; exists {
			return []funcKey{key}
		}
		return nil
	}
	if targets := idx.lookupMethodOnType(xt, method, make(map[typeRef]bool)); len(targets) > 0 {
		return targets
	}
	if _, isIface := idx.ifaces[xt]; isIface {
		return idx.resolveInterfaceMethod(xt, method)
	}
	return nil
}

func (idx *index) lookupMethodOnType(tr typeRef, method string, seen map[typeRef]bool) []funcKey {
	if seen[tr] {
		return nil
	}
	seen[tr] = true

	key := funcKey{pkg: tr.pkg, recv: tr.name, name: method}
	if _, ok := idx.funcs[key]; ok {
		return []funcKey{key}
	}
	st := idx.structs[tr]
	if st == nil {
		return nil
	}
	for _, emb := range st.embedded {
		if found := idx.lookupMethodOnType(emb, method, seen); len(found) > 0 {
			return found
		}
	}
	return nil
}

func (idx *index) resolveInterfaceMethod(iface typeRef, method string) []funcKey {
	impls := idx.findImplementers(iface)
	var out []funcKey
	for _, impl := range impls {
		key := funcKey{pkg: impl.pkg, recv: impl.name, name: method}
		if _, ok := idx.funcs[key]; ok {
			out = append(out, key)
		}
	}
	return out
}

func (idx *index) findImplementers(iface typeRef) []typeRef {
	if cached, ok := idx.implCache[iface]; ok {
		return cached
	}
	info := idx.ifaces[iface]
	if info == nil || len(info.methods) == 0 {
		idx.implCache[iface] = nil
		return nil
	}

	var samePkg, anyPkg []typeRef
	for tr, methods := range idx.methodsByType {
		if !hasAllMethods(methods, info.methods) {
			continue
		}
		if tr.pkg == iface.pkg {
			samePkg = append(samePkg, tr)
		}
		anyPkg = append(anyPkg, tr)
	}

	result := samePkg
	if len(result) == 0 {
		result = anyPkg
	}
	idx.implCache[iface] = result
	return result
}

func hasAllMethods(have map[string]bool, want []string) bool {
	for _, m := range want {
		if !have[m] {
			return false
		}
	}
	return true
}

func (idx *index) inferExprType(expr ast.Expr, fn *funcNode, locals map[string]typeRef) (typeRef, bool) {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return idx.inferExprType(e.X, fn, locals)
	case *ast.UnaryExpr:
		return idx.inferExprType(e.X, fn, locals)
	case *ast.StarExpr:
		return idx.inferExprType(e.X, fn, locals)
	case *ast.CompositeLit:
		return resolveTypeExpr(fn.key.pkg, fn.imports, e.Type)
	case *ast.Ident:
		if tr, ok := locals[e.Name]; ok {
			return tr, true
		}
		if tr, ok := idx.pkgVars[fn.key.pkg][e.Name]; ok {
			return tr, true
		}
		if imp, ok := fn.imports[e.Name]; ok {
			return typeRef{pkg: imp}, true
		}
		return typeRef{}, false
	case *ast.SelectorExpr:
		return idx.inferSelectorType(e, fn, locals)
	case *ast.CallExpr:
		callees := idx.resolveCallee(e.Fun, fn, locals)
		if len(callees) == 1 {
			if tr, ok := idx.returnTypes[callees[0]]; ok {
				return tr, true
			}
		}
		return typeRef{}, false
	default:
		return typeRef{}, false
	}
}

func (idx *index) inferSelectorType(sel *ast.SelectorExpr, fn *funcNode, locals map[string]typeRef) (typeRef, bool) {
	xt, ok := idx.inferExprType(sel.X, fn, locals)
	if !ok {
		return typeRef{}, false
	}
	if xt.name == "" {
		if tr, ok := idx.pkgVars[xt.pkg][sel.Sel.Name]; ok {
			return tr, true
		}
		return typeRef{}, false
	}
	return idx.lookupFieldOnStruct(xt, sel.Sel.Name, make(map[typeRef]bool))
}

func (idx *index) lookupFieldOnStruct(tr typeRef, field string, seen map[typeRef]bool) (typeRef, bool) {
	if seen[tr] {
		return typeRef{}, false
	}
	seen[tr] = true

	st := idx.structs[tr]
	if st == nil {
		return typeRef{}, false
	}
	if ft, ok := st.fields[field]; ok {
		return ft, true
	}
	for _, emb := range st.embedded {
		if ft, ok := idx.lookupFieldOnStruct(emb, field, seen); ok {
			return ft, true
		}
	}
	return typeRef{}, false
}

func resolveTypeExpr(pkgDir string, imports map[string]string, expr ast.Expr) (typeRef, bool) {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return resolveTypeExpr(pkgDir, imports, t.X)
	case *ast.IndexExpr:
		return resolveTypeExpr(pkgDir, imports, t.X)
	case *ast.IndexListExpr:
		return resolveTypeExpr(pkgDir, imports, t.X)
	case *ast.Ident:
		return typeRef{pkg: pkgDir, name: t.Name}, true
	case *ast.SelectorExpr:
		id, ok := t.X.(*ast.Ident)
		if !ok {
			return typeRef{}, false
		}
		if imp, ok := imports[id.Name]; ok {
			return typeRef{pkg: imp, name: t.Sel.Name}, true
		}
		return typeRef{pkg: id.Name, name: t.Sel.Name}, true
	default:
		return typeRef{}, false
	}
}

func inferLiteralType(pkgDir string, imports map[string]string, expr ast.Expr) (typeRef, bool) {
	switch e := expr.(type) {
	case *ast.UnaryExpr:
		return inferLiteralType(pkgDir, imports, e.X)
	case *ast.CompositeLit:
		return resolveTypeExpr(pkgDir, imports, e.Type)
	default:
		return typeRef{}, false
	}
}

func extractReceiverType(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return ""
	}
	expr := d.Recv.List[0].Type
	for {
		switch t := expr.(type) {
		case *ast.StarExpr:
			expr = t.X
		case *ast.IndexExpr:
			expr = t.X
		case *ast.IndexListExpr:
			expr = t.X
		case *ast.Ident:
			return t.Name
		default:
			return ""
		}
	}
}

func exprTailIdent(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	case *ast.ParenExpr:
		return exprTailIdent(e.X)
	case *ast.StarExpr:
		return exprTailIdent(e.X)
	default:
		return ""
	}
}
