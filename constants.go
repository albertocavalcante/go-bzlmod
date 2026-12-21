package gobzlmod

import (
	"strconv"
	"strings"

	"github.com/albertocavalcante/go-bzlmod-ast/third_party/buildtools/build"
)

// maxConstantLen bounds every string this file builds. Real MODULE.bazel
// values are a few dozen bytes; the bound keeps a small file from making the
// parser build a huge one by repeated doubling.
const maxConstantLen = 4096

// resolveTopLevelConstants replaces, in the keyword arguments of the
// directives this package reads, a name that Bazel would evaluate to a literal
// by that literal. A MODULE.bazel is Starlark, so after
//
//	VERSION = "1.2.3"
//	bazel_dep(name = "x", version = VERSION)
//
// the dependency is on 1.2.3.
//
// Only what can be known without evaluating anything is resolved: a name bound
// exactly once in the whole file, by a top-level statement, to a string, an
// integer, True, False or None, or to a concatenation or a "{}".format() or %
// of those, used after that statement. A name bound to a list is not resolved,
// because a list can change after it is bound; a list literal written in the
// call itself is, with its elements resolved. A name bound twice, by a
// comprehension, as a tuple, or used before its statement, is left as it is
// and ends up as an unsupported input like any other computed value. A file
// with a for, if, def, lambda or load statement, which Bazel does not allow in
// a MODULE.bazel, resolves nothing.
//
// A resolved value takes the position of the name it replaces, so an error
// about it points at the use.
func resolveTopLevelConstants(f *build.File) {
	if hasStatementBazelRejects(f) {
		return
	}
	bound := bindingCounts(f)
	constants := map[string]build.Expr{}
	for i := range f.Stmt {
		if assign, ok := f.Stmt[i].(*build.AssignExpr); ok && assign.Op == "=" {
			if name, ok := assign.LHS.(*build.Ident); ok && bound[name.Name] == 1 {
				value := evalLiteral(assign.RHS, constants)
				if _, isList := value.(*build.ListExpr); value != nil && !isList {
					constants[name.Name] = value
					continue
				}
			}
			// Not a constant: what it computes may still use some, as in
			// ext = use_extension("//:e.bzl", "e", dev_dependency = DEV).
			assign.RHS = resolveIn(assign.RHS, constants)
			continue
		}
		f.Stmt[i] = resolveIn(f.Stmt[i], constants)
	}
}

// resolveIn replaces, inside the expression e, every part that evaluates
// to a literal by that literal, positional and keyword arguments alike. What it
// leaves alone is where a name is not a value: the callee of a call, the
// receiver of a method or attribute, the name of a keyword argument and the
// variables of a comprehension.
func resolveIn(e build.Expr, constants map[string]build.Expr) build.Expr {
	if value := evalLiteral(e, constants); value != nil {
		return atUse(value, e)
	}
	parent := e
	build.WalkOnce(parent, func(child *build.Expr) {
		switch p := parent.(type) {
		case *build.CallExpr:
			if *child == p.X {
				return
			}
		case *build.AssignExpr:
			if *child == p.LHS {
				return
			}
		case *build.DotExpr:
			return
		case *build.ForClause:
			if *child == p.Vars {
				return
			}
		}
		*child = resolveIn(*child, constants)
	})
	return parent
}

// hasStatementBazelRejects reports whether f has a statement that Bazel's
// syntax check refuses in a MODULE.bazel (for, if, def, lambda, load). Such a
// file is not one Bazel loads, so nothing in it is resolved.
func hasStatementBazelRejects(f *build.File) bool {
	found := false
	build.Walk(f, func(x build.Expr, _ []build.Expr) {
		switch x.(type) {
		case *build.ForStmt, *build.IfStmt, *build.DefStmt, *build.LambdaExpr, *build.LoadStmt:
			found = true
		}
	})
	return found
}

// bindingCounts counts how often each name is bound anywhere in the file: by
// assignment (also augmented, and tuple) or as a comprehension variable.
func bindingCounts(f *build.File) map[string]int {
	counts := map[string]int{}
	var bindNames func(build.Expr)
	bindNames = func(e build.Expr) {
		switch e := e.(type) {
		case *build.Ident:
			counts[e.Name]++
		case *build.TupleExpr:
			for _, x := range e.List {
				bindNames(x)
			}
		case *build.ListExpr:
			for _, x := range e.List {
				bindNames(x)
			}
		case *build.ParenExpr:
			bindNames(e.X)
		}
	}
	build.Walk(f, func(x build.Expr, stack []build.Expr) {
		switch x := x.(type) {
		case *build.AssignExpr:
			// A keyword argument is not a binding.
			if len(stack) > 0 {
				if _, isCall := stack[len(stack)-1].(*build.CallExpr); isCall {
					return
				}
			}
			bindNames(x.LHS)
		case *build.ForClause:
			bindNames(x.Vars)
		}
	})
	return counts
}

// atUse returns value as a new node that starts where use does.
func atUse(value, use build.Expr) build.Expr {
	pos, _ := use.Span()
	switch v := value.Copy().(type) {
	case *build.StringExpr:
		v.Start = pos
		return v
	case *build.LiteralExpr:
		v.Start = pos
		return v
	case *build.Ident:
		v.NamePos = pos
		return v
	case *build.ListExpr:
		v.Start = pos
		return v
	case *build.UnaryExpr:
		v.OpStart = pos
		return v
	}
	return value
}

// evalLiteral returns the literal e stands for, or nil. The result is a new
// node that keeps the start of e, so an error about it still points at the
// source.
func evalLiteral(e build.Expr, constants map[string]build.Expr) build.Expr {
	switch e := e.(type) {
	case *build.StringExpr:
		return e
	case *build.LiteralExpr:
		return e
	case *build.Ident:
		switch e.Name {
		case literalTrue, literalFalse, "None":
			return e
		}
		if value, ok := constants[e.Name]; ok {
			return value
		}
	case *build.ParenExpr:
		return evalLiteral(e.X, constants)
	case *build.UnaryExpr:
		if literal, ok := evalLiteral(e.X, constants).(*build.LiteralExpr); ok && e.Op == "-" {
			return &build.UnaryExpr{OpStart: e.OpStart, Op: "-", X: literal}
		}
	case *build.ListExpr:
		values := make([]build.Expr, 0, len(e.List))
		for _, element := range e.List {
			value := evalLiteral(element, constants)
			if value == nil {
				return nil
			}
			values = append(values, value)
		}
		return &build.ListExpr{Start: e.Start, List: values}
	case *build.CallExpr:
		return evalFormatCall(e, constants)
	case *build.BinaryExpr:
		if e.Op == "%" {
			return evalPercentFormat(e, constants)
		}
		left, lok := evalLiteral(e.X, constants).(*build.StringExpr)
		right, rok := evalLiteral(e.Y, constants).(*build.StringExpr)
		if e.Op == "+" && lok && rok && len(left.Value)+len(right.Value) <= maxConstantLen {
			return &build.StringExpr{Start: left.Start, Value: left.Value + right.Value}
		}
	}
	return nil
}

// literalText is the text a string or integer literal contributes to a
// formatted string, and false for anything else. An integer is printed in
// decimal whatever base it was written in; the forms Starlark does not accept
// (leading zeros, underscores) and those that do not fit an int64 are refused.
func literalText(e build.Expr) (string, bool) {
	switch e := e.(type) {
	case *build.StringExpr:
		return e.Value, true
	case *build.LiteralExpr:
		if strings.Contains(e.Token, "_") || (len(e.Token) > 1 && e.Token[0] == '0' && e.Token[1] >= '0' && e.Token[1] <= '9') {
			return "", false
		}
		if n, err := strconv.ParseInt(e.Token, 0, 64); err == nil {
			return strconv.FormatInt(n, 10), true
		}
	}
	return "", false
}

// evalFormatCall evaluates "text {}".format(a, b) with positional arguments
// that are string or integer literals, and as many of them as there are {}.
func evalFormatCall(call *build.CallExpr, constants map[string]build.Expr) build.Expr {
	dot, ok := call.X.(*build.DotExpr)
	if !ok || dot.Name != "format" {
		return nil
	}
	format, ok := dot.X.(*build.StringExpr)
	if !ok {
		return nil
	}
	args := make([]string, 0, len(call.List))
	for _, arg := range call.List {
		text, ok := literalText(evalLiteral(arg, constants))
		if !ok {
			return nil
		}
		args = append(args, text)
	}
	var out strings.Builder
	next := 0
	for rest := format.Value; rest != ""; {
		switch {
		case out.Len() > maxConstantLen:
			return nil
		case strings.HasPrefix(rest, "{{"), strings.HasPrefix(rest, "}}"):
			out.WriteByte(rest[0])
			rest = rest[2:]
		case strings.HasPrefix(rest, "{}"):
			if next == len(args) {
				return nil
			}
			out.WriteString(args[next])
			next++
			rest = rest[2:]
		case rest[0] == '{' || rest[0] == '}':
			return nil
		default:
			out.WriteByte(rest[0])
			rest = rest[1:]
		}
	}
	if next != len(args) || out.Len() > maxConstantLen {
		return nil
	}
	return &build.StringExpr{Start: format.Start, Value: out.String()}
}

// evalPercentFormat evaluates "text %s %d" % (a, b) with %s, %d and %% and
// literal operands of the matching kind.
func evalPercentFormat(e *build.BinaryExpr, constants map[string]build.Expr) build.Expr {
	format, ok := e.X.(*build.StringExpr)
	if !ok {
		return nil
	}
	operands := []build.Expr{e.Y}
	if tuple, ok := e.Y.(*build.TupleExpr); ok {
		operands = tuple.List
	}
	var out strings.Builder
	next := 0
	for i := 0; i < len(format.Value); i++ {
		if out.Len() > maxConstantLen {
			return nil
		}
		if format.Value[i] != '%' {
			out.WriteByte(format.Value[i])
			continue
		}
		i++
		if i == len(format.Value) {
			return nil
		}
		if format.Value[i] == '%' {
			out.WriteByte('%')
			continue
		}
		if (format.Value[i] != 's' && format.Value[i] != 'd') || next == len(operands) {
			return nil
		}
		value := evalLiteral(operands[next], constants)
		next++
		text, ok := literalText(value)
		if _, isInt := value.(*build.LiteralExpr); !ok || (format.Value[i] == 'd' && !isInt) {
			return nil
		}
		out.WriteString(text)
	}
	if next != len(operands) || out.Len() > maxConstantLen {
		return nil
	}
	return &build.StringExpr{Start: format.Start, Value: out.String()}
}
