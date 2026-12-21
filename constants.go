package gobzlmod

import (
	"strconv"
	"strings"

	"github.com/albertocavalcante/go-bzlmod-ast/buildutil"
	"github.com/albertocavalcante/go-bzlmod-ast/third_party/buildtools/build"
)

// maxConstantLen bounds every string this file builds or treats as a constant.
// Real MODULE.bazel values are a few dozen bytes; the bound keeps a small file
// from making the parser build a huge one by repeated doubling.
const maxConstantLen = 4096

// maxIntegerTokenLen bounds the written form of an integer treated as a
// constant. An int64 needs 20 characters; the rest is room for 0x and zeros.
const maxIntegerTokenLen = 64

// resolveTopLevelConstants replaces, in the arguments of the statements of f,
// every part that Bazel would evaluate to a literal by that literal. A
// MODULE.bazel is Starlark, so after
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
// Every node is looked at once, children before their parent, so the work is
// linear in the size of the file; the text built while resolving is bounded
// per string (maxConstantLen) and per file (maxResolvedBytes), and every name
// replaced by a string counts against the file's bound. A resolved value takes
// the position of the name it replaces, so an error about it points at the use.
//
// The arguments of include() are left alone: Bazel's syntax check wants a
// string literal label and True or False there, and a name is neither.
func resolveTopLevelConstants(f *build.File) *UnsupportedInputError {
	normalizeTopLevelCalls(f)
	bound, shadowed := bindingCounts(f)
	if shadowed != nil {
		return unsupportedAt(shadowed, UnsupportedInputError{Directive: shadowed.Name, Reason: "rebinding a predeclared constant requires evaluation"})
	}
	if hasStatementBazelRejects(f) {
		return nil
	}
	r := &resolver{constants: map[string]build.Expr{}, bound: bound, lists: map[*build.ListExpr]bool{}}
	for i := range f.Stmt {
		if assign, ok := f.Stmt[i].(*build.AssignExpr); ok && assign.Op == "=" {
			assign.RHS = r.fold(assign.RHS)
			if name, ok := assign.LHS.(*build.Ident); ok && r.bound[name.Name] == 1 && r.isLiteral(assign.RHS) {
				if r.isConstant(assign.RHS) {
					r.constants[name.Name] = assign.RHS
				}
			}
			continue
		}
		f.Stmt[i] = r.fold(f.Stmt[i])
	}
	return nil
}

// maxResolvedBytes bounds the text built by one file's resolution in total.
const maxResolvedBytes = 1 << 20

type resolver struct {
	constants map[string]build.Expr
	bound     map[string]int
	built     int // bytes of text built so far
	lists     map[*build.ListExpr]bool
}

// fold resolves the children of e, then e itself when it has become a literal
// value, and returns the expression to use in its place.
func (r *resolver) fold(e build.Expr) build.Expr {
	if call, ok := e.(*build.CallExpr); ok && buildutil.FuncName(call) == directiveInclude {
		return e
	}
	build.WalkOnce(e, func(child *build.Expr) {
		switch p := e.(type) {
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
		*child = r.fold(*child)
	})
	if value := r.eval(e); value != nil {
		return atUse(value, e)
	}
	return e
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
// It also identifies any binding that shadows a predeclared literal name.
func bindingCounts(f *build.File) (counts map[string]int, shadowed *build.Ident) {
	counts = map[string]int{}
	var bindNames func(build.Expr)
	bindNames = func(e build.Expr) {
		switch e := e.(type) {
		case *build.Ident:
			counts[e.Name]++
			if shadowed == nil && (e.Name == literalTrue || e.Name == literalFalse || e.Name == "None") {
				shadowed = e
			}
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
	return counts, shadowed
}

// atUse returns value as a new node that spans where use does.
func atUse(value, use build.Expr) build.Expr {
	pos, end := use.Span()
	switch v := value.Copy().(type) {
	case *build.StringExpr:
		v.Start, v.End = pos, end
		return v
	case *build.LiteralExpr:
		v.Start = pos
		return v
	case *build.Ident:
		v.NamePos = pos
		return v
	case *build.ListExpr:
		v.Start, v.Pos = pos, end
		return v
	case *build.UnaryExpr:
		v.OpStart = pos
		return v
	}
	return value
}

// isConstant reports whether the value of a name may replace the name: a
// literal that is neither a list (which can change after it is bound), nor a
// string longer than maxConstantLen, nor an integer written with more than
// maxIntegerTokenLen characters.
func (r *resolver) isConstant(e build.Expr) bool {
	switch e := e.(type) {
	case *build.ListExpr:
		return false
	case *build.StringExpr:
		return len(e.Value) <= maxConstantLen
	case *build.LiteralExpr:
		return len(e.Token) <= maxIntegerTokenLen
	case *build.UnaryExpr:
		if lit, ok := e.X.(*build.LiteralExpr); ok && len(lit.Token) > maxIntegerTokenLen {
			return false
		}
	}
	return r.isLiteral(e)
}

// isLiteral reports whether e is a value that needs no evaluation. A list is
// one when every element is, and the answer for each list is remembered, so that
// the check of a list looks at its elements and not at everything below them.
func (r *resolver) isLiteral(e build.Expr) bool {
	switch e := e.(type) {
	case *build.StringExpr, *build.LiteralExpr:
		return true
	case *build.Ident:
		return e.Name == literalTrue || e.Name == literalFalse || e.Name == "None"
	case *build.UnaryExpr:
		_, ok := e.X.(*build.LiteralExpr)
		return ok && e.Op == "-"
	case *build.ListExpr:
		if known, ok := r.lists[e]; ok {
			return known
		}
		literal := true
		for _, x := range e.List {
			if !r.isLiteral(x) {
				literal = false
				break
			}
		}
		r.lists[e] = literal
		return literal
	}
	return false
}

// eval returns the literal e stands for, given that its children are already
// folded, or nil.
func (r *resolver) eval(e build.Expr) build.Expr {
	switch e := e.(type) {
	case *build.Ident:
		if value, ok := r.constants[e.Name]; ok {
			if !r.charge(len(e.Name)) || !r.charge(textLen(value)) {
				return nil
			}
			return value
		}
		if r.isLiteral(e) {
			return e
		}
	case *build.StringExpr, *build.LiteralExpr:
		return e
	case *build.ParenExpr:
		if r.isLiteral(e.X) {
			return e.X
		}
	case *build.UnaryExpr, *build.ListExpr:
		if r.isLiteral(e) {
			return e
		}
	case *build.CallExpr:
		return r.evalFormatCall(e)
	case *build.BinaryExpr:
		if e.Op == "%" {
			return r.evalPercentFormat(e)
		}
		left, lok := e.X.(*build.StringExpr)
		right, rok := e.Y.(*build.StringExpr)
		if e.Op == "+" && lok && rok {
			return r.text(left.Start, left.Value, right.Value)
		}
	}
	return nil
}

// charge counts n bytes against the file's bound and reports whether they fit.
func (r *resolver) charge(n int) bool {
	if r.built+n > maxResolvedBytes {
		return false
	}
	r.built += n
	return true
}

// textLen is the length of the text a literal holds or is written with, and 0
// for the others.
func textLen(e build.Expr) int {
	switch e := e.(type) {
	case *build.StringExpr:
		return len(e.Value)
	case *build.LiteralExpr:
		return len(e.Token)
	case *build.UnaryExpr:
		return 1 + textLen(e.X)
	}
	return 0
}

// text returns a string literal of the concatenation of parts, or nil when it
// would be longer than maxConstantLen or the file has built too much already.
func (r *resolver) text(start build.Position, parts ...string) build.Expr {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	if n > maxConstantLen || !r.charge(n) {
		return nil
	}
	return &build.StringExpr{Start: start, Value: strings.Join(parts, "")}
}

// literalText is the text a string or integer literal contributes to a
// formatted string, and false for anything else. An integer is printed in
// decimal whatever base it was written in; the forms Starlark does not accept
// (leading zeros, underscores) and those that do not fit an int64 are refused.
func literalText(e build.Expr) (string, bool) {
	switch e := e.(type) {
	case *build.StringExpr:
		return e.Value, len(e.Value) <= maxConstantLen
	case *build.LiteralExpr:
		if len(e.Token) > maxIntegerTokenLen {
			return "", false
		}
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
func (r *resolver) evalFormatCall(call *build.CallExpr) build.Expr {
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
		text, ok := literalText(arg)
		if !ok {
			return nil
		}
		args = append(args, text)
	}
	var out strings.Builder
	next := 0
	for rest := format.Value; rest != ""; {
		if out.Len() > maxConstantLen {
			return nil
		}
		switch {
		case strings.HasPrefix(rest, "{{"), strings.HasPrefix(rest, "}}"):
			out.WriteByte(rest[0])
			rest = rest[2:]
		case strings.HasPrefix(rest, "{}"):
			if next == len(args) {
				return nil
			}
			if out.Len()+len(args[next]) > maxConstantLen {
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
	return r.text(format.Start, out.String())
}

// evalPercentFormat evaluates "text %s %d" % (a, b) with %s, %d and %% and
// literal operands of the matching kind.
func (r *resolver) evalPercentFormat(e *build.BinaryExpr) build.Expr {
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
		value := operands[next]
		next++
		text, ok := literalText(value)
		if _, isInt := value.(*build.LiteralExpr); !ok || (format.Value[i] == 'd' && !isInt) {
			return nil
		}
		if out.Len()+len(text) > maxConstantLen {
			return nil
		}
		out.WriteString(text)
	}
	if next != len(operands) {
		return nil
	}
	return r.text(format.Start, out.String())
}
