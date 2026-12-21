package gobzlmod

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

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
	var origins map[build.Expr]string
	if hasInclude(f) {
		f, origins, err = spliceIncludes(filename, data, ignoreDev)
		if err != nil {
			return nil, err
		}
	} else {
		resolveTopLevelConstants(f)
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

// spliceIncludes returns the statements of the module file at filename with
// each include() call replaced by the statements of the file it names, as
// Bazel evaluates them (the include() global of ModuleFileGlobals, Bazel
// 9.3.3:
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileGlobals.java).
// go-bzlmod-ast's ExpandIncludes reads the files and enforces Bazel's
// rules: labels inside the module, no cycles, no module() in an included
// file, and size limits. Included files are read through os.Root, so a
// symlink cannot lead outside the module directory.
func spliceIncludes(filename string, data []byte, ignoreDev bool) (*build.File, map[build.Expr]string, error) {
	parsed, err := ast.ParseContent(filepath.Base(filename), data)
	if err != nil {
		return nil, nil, fmt.Errorf("parse %s: %w", filename, err)
	}
	dir, err := os.OpenRoot(filepath.Dir(filename))
	if err != nil {
		return nil, nil, fmt.Errorf("open module directory: %w", err)
	}
	defer func() { _ = dir.Close() }()

	expanded, err := ast.ExpandIncludes(context.Background(), parsed, dir.FS(),
		ast.IncludeOptions{Role: ast.RootModule, IgnoreDevDependency: ignoreDev})
	if err != nil {
		return nil, nil, err
	}
	if expanded.HasErrors() {
		return nil, nil, expanded.Errors[0]
	}

	files := make(map[string]*build.File, len(expanded.Files))
	for _, mf := range expanded.Files {
		raw := mf.Raw()
		// Starlark bindings are local to each file, including the root.
		// Fold each distinct file before flattening its dependency directives.
		resolveTopLevelConstants(raw)
		files[mf.Path] = raw
	}
	var stmts []build.Expr
	origins := map[build.Expr]string{}
	var splice func(f *build.File, from string) error
	splice = func(f *build.File, from string) error {
		seenInclude := false
		for _, stmt := range f.Stmt {
			call, ok := stmt.(*build.CallExpr)
			if !ok || buildutil.FuncName(call) != directiveInclude {
				if ok && seenInclude && buildutil.FuncName(call) == directiveModule {
					return fmt.Errorf("if module() is called, it must be called before any other functions")
				}
				stmts = append(stmts, stmt)
				if from != "" {
					origins[stmt] = from
				}
				continue
			}
			seenInclude = true
			if ignoreDev && buildutil.Bool(call, attributeDevDependency) {
				continue
			}
			// ExpandIncludes accepted the call, so its first argument is the label.
			label, _ := call.List[0].(*build.StringExpr)
			path, _ := ast.IncludePath(label.Value)
			included, ok := files[path]
			if !ok {
				return fmt.Errorf("include in %s: %q was not expanded", filename, label.Value)
			}
			if err := splice(included, path); err != nil {
				return err
			}
		}
		return nil
	}
	if err := splice(expanded.Files[0].Raw(), ""); err != nil {
		return nil, nil, err
	}
	return &build.File{Path: filename, Type: build.TypeModule, Stmt: stmts}, origins, nil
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
	if !ok {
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
