package gobzlmod

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	ast "github.com/albertocavalcante/go-bzlmod-ast"
	"github.com/albertocavalcante/go-bzlmod-ast/buildutil"
	"github.com/albertocavalcante/go-bzlmod-ast/third_party/buildtools/build"
)

// parseModuleFile reads a MODULE.bazel from disk and follows its include()
// calls. ignoreDev skips dev_dependency includes, as the root module does
// with --ignore_dev_dependency and as a module with a non-registry override
// always does (Bazel 8.5+ lets such modules include files). requireModule is
// false only for a root module, which Bazel lets omit module().
func parseModuleFile(filename string, ignoreDev, requireModule bool) (*ModuleInfo, error) {
	data, err := os.ReadFile(filename) // #nosec G304 -- intentional file read by caller-provided path
	if err != nil {
		return nil, fmt.Errorf("read module file: %w", err)
	}
	f, err := build.ParseModule(filename, data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", filename, err)
	}
	resolveTopLevelConstants(f)
	var origins map[build.Expr]string
	if hasInclude(f) {
		f, origins, err = spliceIncludes(filename, f, ignoreDev)
		if err != nil {
			return nil, err
		}
	}
	return extractModuleInfo(f, "", requireModule, origins)
}

func hasInclude(f *build.File) bool {
	for _, stmt := range f.Stmt {
		if call, ok := stmt.(*build.CallExpr); ok && buildutil.FuncName(call) == directiveInclude {
			return true
		}
	}
	return false
}

// spliceIncludes expands literal includes using the raw syntax tree. Each file
// is folded separately, so its constants are visible only to its own statements.
// The higher-level AST extractor validates literal selecting arguments before
// folding, which would reject an otherwise valid constant in an included file.
// Reuse its include label rules, error types and resource limits instead.
func spliceIncludes(filename string, root *build.File, ignoreDev bool) (*build.File, map[build.Expr]string, error) {
	dir, err := os.OpenRoot(filepath.Dir(filename))
	if err != nil {
		return nil, nil, fmt.Errorf("open module directory: %w", err)
	}
	defer func() { _ = dir.Close() }()

	expander := includeExpander{
		fsys:      dir.FS(),
		ignoreDev: ignoreDev,
		files:     make(map[string]*build.File),
		origins:   make(map[build.Expr]string),
	}
	if err := expander.splice(root, filepath.Base(filename), nil); err != nil {
		return nil, nil, err
	}
	return &build.File{Path: filename, Type: build.TypeModule, Stmt: expander.stmts}, expander.origins, nil
}

type includeExpander struct {
	fsys          fs.FS
	ignoreDev     bool
	files         map[string]*build.File
	stmts         []build.Expr
	origins       map[build.Expr]string
	expansions    int
	statements    int
	includedBytes int64
}

// splice walks statements in evaluation order. Repeated includes reuse the
// parsed file, but each expansion counts against the depth/file/statement limits.
func (x *includeExpander) splice(f *build.File, from string, chain []ast.IncludeSite) error {
	seenInclude := false
	for _, stmt := range f.Stmt {
		x.statements++
		if x.statements > ast.DefaultIncludeStatements {
			return &ast.IncludeError{Kind: ast.ErrIncludeLimit, Pos: includeSpan(from, stmt).Start, Chain: chain,
				Detail: fmt.Sprintf("MaxStatements (%d) reached", ast.DefaultIncludeStatements)}
		}
		call, ok := stmt.(*build.CallExpr)
		if !ok || buildutil.FuncName(call) != directiveInclude {
			if ok && seenInclude && buildutil.FuncName(call) == directiveModule {
				return fmt.Errorf("if module() is called, it must be called before any other functions")
			}
			x.stmts = append(x.stmts, stmt)
			if len(chain) != 0 {
				x.origins[stmt] = from
			}
			continue
		}
		seenInclude = true
		dev, valid := includeShape(call)
		span := includeSpan(from, call)
		if !valid {
			return &BadModuleError{Message: fmt.Sprintf("%s:%d:%d: the `include` directive MUST be called with one positional string literal argument and, optionally, `dev_dependency` as a boolean literal",
				span.Start.Filename, span.Start.Line, span.Start.Column)}
		}
		if x.ignoreDev && dev {
			continue
		}
		label := unparen(call.List[0]).(*build.StringExpr).Value
		if err := x.expand(ast.IncludeSite{Label: label, Pos: span}, chain); err != nil {
			return err
		}
	}
	return nil
}

func includeSpan(filename string, expr build.Expr) ast.Span {
	start, end := expr.Span()
	return ast.Span{
		Start: ast.Position{Filename: filename, Line: start.Line, Column: start.LineRune},
		End:   ast.Position{Filename: filename, Line: end.Line, Column: end.LineRune},
	}
}

func (x *includeExpander) expand(site ast.IncludeSite, chain []ast.IncludeSite) error {
	fail := func(kind error, detail string, cause error) error {
		return &ast.IncludeError{Kind: kind, Pos: site.Pos.Start, Label: site.Label, Path: site.Path, Chain: chain,
			Detail: detail, Err: cause}
	}

	path, err := ast.IncludePath(site.Label)
	if err != nil {
		return fail(ast.ErrInvalidIncludeLabel, "", err)
	}
	site.Path = path
	if slices.ContainsFunc(chain, func(ancestor ast.IncludeSite) bool { return ancestor.Path == path }) {
		return fail(ast.ErrIncludeCycle, "", nil)
	}
	if len(chain) >= ast.DefaultIncludeMaxDepth {
		return fail(ast.ErrIncludeLimit, fmt.Sprintf("MaxDepth (%d) reached", ast.DefaultIncludeMaxDepth), nil)
	}
	if x.expansions >= ast.DefaultIncludeMaxFiles {
		return fail(ast.ErrIncludeLimit, fmt.Sprintf("MaxFiles (%d) reached", ast.DefaultIncludeMaxFiles), nil)
	}
	x.expansions++
	child, ok := x.files[path]
	if !ok {
		child, err = x.read(path)
		if err != nil {
			var includeErr *ast.IncludeError
			if errors.As(err, &includeErr) {
				return fail(includeErr.Kind, includeErr.Detail, includeErr.Err)
			}
			return fail(ast.ErrIncludeUnreadable, "", err)
		}
		// An included file cannot declare its module. Check before reading
		// any children, as the AST include expander did.
		for _, stmt := range child.Stmt {
			if call, ok := stmt.(*build.CallExpr); ok && buildutil.FuncName(call) == directiveModule {
				return &ast.IncludeError{Kind: ast.ErrIncludeForbiddenStatement, Pos: includeSpan(path, call).Start,
					Label: site.Label, Path: path, Chain: append(slices.Clip(chain), site),
					Detail: "module() must precede every other call, include() included, so it cannot appear in an included file"}
			}
		}
		x.files[path] = child
	}
	return x.splice(child, path, append(slices.Clip(chain), site))
}

func (x *includeExpander) read(path string) (*build.File, error) {
	// A stat through os.Root protects against opening a FIFO or traversing
	// symlinks outside the module root. A bounded read protects against files
	// that grow after stat, even when the reported size is small.
	stat, err := fs.Stat(x.fsys, path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &ast.IncludeError{Kind: ast.ErrIncludeNotFound, Err: err}
	}
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() {
		return nil, &ast.IncludeError{Kind: ast.ErrIncludeUnreadable, Detail: "not a regular file"}
	}
	f, err := x.fsys.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	limit := min(int64(ast.DefaultIncludeFileBytes), int64(ast.DefaultIncludeTotalBytes)-x.includedBytes)
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, &ast.IncludeError{Kind: ast.ErrIncludeLimit, Detail: "included file or total byte limit exceeded"}
	}
	x.includedBytes += int64(len(data))
	raw, err := build.ParseModule(path, data)
	if err != nil {
		return nil, err
	}
	resolveTopLevelConstants(raw)
	return raw, nil
}

// dropRegistryModuleIncludes applies Bazel's rule for include() in a module
// from a registry. Any include() but a dev_dependency one fails the module
// (ModuleFileFunction.compute, Bazel 9.3.3:
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileFunction.java#L222),
// and a dev_dependency one is ignored, as dev dependencies are for every
// module but the root (ModuleThreadContext.include, Bazel 9.3.3:
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleThreadContext.java#L333).
func dropRegistryModuleIncludes(f *build.File) (*build.File, error) {
	stmts := make([]build.Expr, 0, len(f.Stmt))
	nonDev := ""
	seenInclude := false
	moduleAfterInclude := false
	for _, stmt := range f.Stmt {
		call, ok := stmt.(*build.CallExpr)
		if !ok || buildutil.FuncName(call) != directiveInclude {
			if ok && seenInclude && buildutil.FuncName(call) == directiveModule {
				moduleAfterInclude = true
			}
			stmts = append(stmts, stmt)
			continue
		}
		seenInclude = true
		start, _ := call.Span()
		at := fmt.Sprintf("%s:%d:%d", f.Path, start.Line, start.LineRune)
		dev, wellFormed := includeShape(call)
		if !wellFormed {
			return nil, &BadModuleError{Message: at + ": the `include` directive MUST be called with one positional " +
				"string literal argument and, optionally, `dev_dependency` as a boolean literal"}
		}
		if !dev && nonDev == "" {
			nonDev = at
		}
	}
	// Bazel's syntax check covers the whole file before compute looks for a
	// non-dev include(), so a malformed include() is reported first wherever
	// it is.
	if nonDev != "" {
		return nil, &BadModuleError{Message: "include() directive found at " + nonDev +
			", but it can only be used in the root module or in modules with non-registry overrides"}
	}
	if moduleAfterInclude {
		return nil, fmt.Errorf("if module() is called, it must be called before any other functions")
	}
	return &build.File{Path: f.Path, Type: f.Type, Stmt: stmts}, nil
}

// includeShape reports whether an include() call has the one shape Bazel
// accepts, a string literal label and an optional dev_dependency = True or
// False (CompiledModuleFile's syntax check, Bazel 9.3.3), and whether it is
// a dev_dependency include.
func includeShape(call *build.CallExpr) (dev, ok bool) {
	if n := len(call.List); n == 0 || n > 2 {
		return false, false
	}
	if _, isString := unparen(call.List[0]).(*build.StringExpr); !isString {
		return false, false
	}
	if len(call.List) == 1 {
		return false, true
	}
	kw, ok := call.List[1].(*build.AssignExpr)
	if !ok || kw.Op != "=" {
		return false, false
	}
	name, nameOK := kw.LHS.(*build.Ident)
	value, valueOK := unparen(kw.RHS).(*build.Ident)
	if !nameOK || !valueOK || name.Name != attributeDevDependency || (value.Name != literalTrue && value.Name != literalFalse) {
		return false, false
	}
	return value.Name == literalTrue, true
}

// dropIgnoredComprehensions removes the top-level comprehensions of a registry
// module that declare nothing Bazel reads from it: bazel_dep calls with a
// literal dev_dependency = True, which Bazel ignores in any module but the
// root, and overrides, which it also ignores there. Such a comprehension is
// often a loop over test fixtures that the module's own tests use. Any other
// content in it keeps it, and so keeps it unsupported: a directive anywhere
// else in the comprehension (in a clause, in an argument) may declare a real
// dependency, so the number of directive names in it must be the number of the
// ignored calls found in its body.
func dropIgnoredComprehensions(f *build.File) *build.File {
	var kept []build.Expr
	dropped := false
	for _, stmt := range f.Stmt {
		if c, ok := stmt.(*build.Comprehension); ok {
			if n, ok := ignoredCalls(c.Body); ok && n == directiveMentions(c) {
				dropped = true
				continue
			}
		}
		kept = append(kept, stmt)
	}
	if !dropped {
		return f
	}
	out := *f
	out.Stmt = kept
	return &out
}

// ignoredCalls counts the calls in e if e is a bazel_dep call with a literal
// dev_dependency = True or an override call, or a list, tuple or parenthesis of
// only those; ok is false for anything else.
func ignoredCalls(e build.Expr) (n int, ok bool) {
	switch e := e.(type) {
	case *build.ParenExpr:
		return ignoredCalls(e.X)
	case *build.ListExpr:
		return ignoredCallsOf(e.List)
	case *build.TupleExpr:
		return ignoredCallsOf(e.List)
	case *build.CallExpr:
		switch buildutil.FuncName(e) {
		case directiveSingleVersion, directiveMultipleVersion, directiveLocalPath, directiveGit, directiveArchive:
			return 1, true
		case directiveBazelDep:
			for _, arg := range e.List {
				if assign, ok := arg.(*build.AssignExpr); ok && assign.Op == "=" {
					if name, ok := assign.LHS.(*build.Ident); ok && name.Name == attributeDevDependency {
						value, ok := assign.RHS.(*build.Ident)
						return 1, ok && value.Name == literalTrue
					}
				}
			}
		}
	}
	return 0, false
}

func ignoredCallsOf(list []build.Expr) (n int, ok bool) {
	for _, e := range list {
		k, ok := ignoredCalls(e)
		if !ok {
			return 0, false
		}
		n += k
	}
	return n, len(list) > 0
}

// directiveMentions counts the names of the directives that select modules
// anywhere in e, other than as the name of a keyword argument.
func directiveMentions(e build.Expr) int {
	n := 0
	build.Walk(e, func(x build.Expr, stack []build.Expr) {
		id, ok := x.(*build.Ident)
		if !ok {
			return
		}
		switch id.Name {
		case directiveModule, directiveBazelDep, directiveSingleVersion, directiveMultipleVersion, directiveLocalPath, directiveGit, directiveArchive, directiveInclude:
		default:
			return
		}
		if len(stack) >= 2 {
			if assign, ok := stack[len(stack)-1].(*build.AssignExpr); ok && assign.LHS == id {
				if _, keyword := stack[len(stack)-2].(*build.CallExpr); keyword {
					return
				}
			}
		}
		n++
	})
	return n
}

// Bazel's Starlark AST discards grouping parentheses. Buildtools retains
// them, so normalize direct call statements and parenthesized identifier
// callees before recognizing directives. Non-call expressions remain intact.
func normalizeTopLevelCalls(f *build.File) {
	for i, stmt := range f.Stmt {
		call, ok := unparen(stmt).(*build.CallExpr)
		if !ok {
			continue
		}
		if ident, ok := unparen(call.X).(*build.Ident); ok {
			call.X = ident
		}
		f.Stmt[i] = call
	}
}

// unparen returns e without the parentheses around it, which Bazel's syntax
// check does not see.
func unparen(e build.Expr) build.Expr {
	for {
		p, ok := e.(*build.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}
