package gobzlmod

import (
	"slices"
	"strconv"
	"strings"

	"github.com/albertocavalcante/go-bzlmod-ast/third_party/buildtools/build"
)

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
// integer, True, False, None, a list of such values, or the concatenation of
// strings; used after that statement. A name bound twice, inside an if or a
// loop, as a parameter or by load(), or used before its statement, is left as
// it is and ends up as an unsupported input like any other computed value.
func resolveTopLevelConstants(f *build.File) {
	bound := bindingCounts(f)
	constants := map[string]build.Expr{}
	for _, stmt := range f.Stmt {
		switch s := stmt.(type) {
		case *build.AssignExpr:
			name, ok := s.LHS.(*build.Ident)
			if !ok || s.Op != "=" || bound[name.Name] != 1 {
				continue
			}
			if value := evalLiteral(s.RHS, constants); value != nil {
				constants[name.Name] = value
			}
		case *build.CallExpr:
			for _, arg := range s.List {
				if assign, ok := arg.(*build.AssignExpr); ok && assign.Op == "=" {
					if value := evalLiteral(assign.RHS, constants); value != nil {
						assign.RHS = value
					}
				}
			}
		}
	}
}

// bindingCounts counts how often each name is bound anywhere in the file:
// by assignment (also augmented), a for loop or comprehension, a function
// parameter or name, or load().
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
		case *build.UnaryExpr: // *args, **kwargs
			bindNames(e.X)
		case *build.AssignExpr: // a parameter with a default
			bindNames(e.LHS)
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
				if _, isFunc := parameterOf(stack[len(stack)-1], x); isFunc {
					return // counted with the function
				}
			}
			bindNames(x.LHS)
		case *build.ForClause:
			bindNames(x.Vars)
		case *build.ForStmt:
			bindNames(x.Vars)
			for _, p := range x.Params {
				bindNames(p)
			}
		case *build.DefStmt:
			counts[x.Name]++
			for _, p := range x.Params {
				bindNames(p)
			}
		case *build.LambdaExpr:
			for _, p := range x.Params {
				bindNames(p)
			}
		case *build.LoadStmt:
			for _, to := range x.To {
				counts[to.Name]++
			}
		}
	})
	return counts
}

// parameterOf reports whether assign is a default-valued parameter of the
// function-like parent.
func parameterOf(parent build.Expr, assign *build.AssignExpr) (params []build.Expr, ok bool) {
	switch p := parent.(type) {
	case *build.DefStmt:
		params = p.Params
	case *build.LambdaExpr:
		params = p.Params
	default:
		return nil, false
	}
	return params, slices.ContainsFunc(params, func(e build.Expr) bool { return e == build.Expr(assign) })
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
		if e.Op == "+" && lok && rok {
			return &build.StringExpr{Start: left.Start, Value: left.Value + right.Value}
		}
	}
	return nil
}

// literalText is the text a string or integer literal contributes to a
// formatted string, and false for anything else.
func literalText(e build.Expr) (string, bool) {
	switch e := e.(type) {
	case *build.StringExpr:
		return e.Value, true
	case *build.LiteralExpr:
		if _, err := strconv.ParseInt(e.Token, 0, 64); err == nil {
			return e.Token, true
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
	if next != len(args) {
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
	if next != len(operands) {
		return nil
	}
	return &build.StringExpr{Start: format.Start, Value: out.String()}
}
