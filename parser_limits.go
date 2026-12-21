package gobzlmod

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	ast "github.com/albertocavalcante/go-bzlmod-ast"
	"github.com/albertocavalcante/go-bzlmod-ast/third_party/buildtools/build"
)

// The static parser accepts larger files and deeper syntax than the optional
// evaluator. Bound the raw bytes and recursive grammar shapes before invoking
// the buildtools parser. This preserves the existing 12,000-depth static
// parsing benchmark while refusing extreme adversarial inputs.
const (
	maxStaticModuleBytes = 4 << 20
	maxStaticNesting     = 16_384
	maxStaticOperators   = 32_768
	maxStaticTokens      = 500_000
	maxStaticStatements  = ast.DefaultIncludeStatements
)

func parseStaticSyntax(filename string, data []byte) (*build.File, error) {
	if err := checkStaticModuleLimits(data); err != nil {
		return nil, fmt.Errorf("parse %s: %w", filename, err)
	}
	f, err := build.ParseModule(filename, data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", filename, err)
	}
	return f, nil
}

func readModuleFile(filename string) ([]byte, error) {
	data, err := readBoundedModuleFile(os.DirFS(filepath.Dir(filename)), filepath.Base(filename), maxStaticModuleBytes)
	if err != nil {
		return nil, fmt.Errorf("read module file: %w", err)
	}
	return data, nil
}

// readStaticModuleBytes also caps registry response bodies before allocating
// their complete contents.
func readStaticModuleBytes(reader io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxStaticModuleBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxStaticModuleBytes {
		return nil, fmt.Errorf("MODULE.bazel exceeds %d-byte static parser limit", maxStaticModuleBytes)
	}
	return data, nil
}

// checkStaticModuleLimits is a conservative lexical preflight. It counts
// whole strings and comments as single tokens, and counts operators (including
// word operators and calls) and nesting across continued expressions. Syntax errors themselves
// are still reported by the parser.
func checkStaticModuleLimits(data []byte) error {
	if len(data) > maxStaticModuleBytes {
		return fmt.Errorf("MODULE.bazel exceeds %d-byte static parser limit", maxStaticModuleBytes)
	}
	depth, operators, tokens, statements := 0, 0, 0, 0
	continued, statementOpen := false, false
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case '\n', ';', ' ', '\t', '\r', '\\':
		default:
			tokens++
			if tokens > maxStaticTokens {
				return fmt.Errorf("MODULE.bazel exceeds static parser token limit (%d)", maxStaticTokens)
			}
			if !statementOpen {
				statements++
				if statements > maxStaticStatements {
					return fmt.Errorf("MODULE.bazel exceeds static parser statement limit (%d)", maxStaticStatements)
				}
				statementOpen = true
			}
		}
		switch data[i] {
		case '#':
			for i+1 < len(data) && data[i+1] != '\n' {
				i++
			}
		case '\'', '"':
			i = skipStaticString(data, i)
			continued = false
		case '(', '[', '{':
			depth++
			operators++
			if depth > maxStaticNesting {
				return fmt.Errorf("MODULE.bazel exceeds static parser nesting limit (%d)", maxStaticNesting)
			}
			continued = false
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
			continued = false
		case '\\':
			continued = true
		case '\n', ';':
			if depth == 0 && !continued {
				operators = 0
				statementOpen = false
			}
			continued = false
		case ' ', '\t', '\r':
		case '+', '-', '*', '/', '%', '<', '>', '=', '!', '~', '&', '|', '^', '.', ':', ',':
			operators++
			continued = false
		default:
			if isStaticIdentifierChar(data[i]) {
				start := i
				for i+1 < len(data) && isStaticIdentifierChar(data[i+1]) {
					i++
				}
				switch string(data[start : i+1]) {
				case "not", "and", "or", "if", "else", "for", "in", "lambda":
					operators++
				}
			}
			continued = false
		}
		if operators > maxStaticOperators {
			return fmt.Errorf("MODULE.bazel exceeds static parser expression limit (%d)", maxStaticOperators)
		}
	}
	return nil
}

func isStaticIdentifierChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func skipStaticString(data []byte, start int) int {
	quote := data[start]
	triple := start+2 < len(data) && data[start+1] == quote && data[start+2] == quote
	i := start + 1
	if triple {
		i += 2
	}
	for i < len(data) {
		if data[i] == '\\' {
			i += 2
			continue
		}
		if data[i] == quote {
			if !triple {
				return i
			}
			if i+2 < len(data) && data[i+1] == quote && data[i+2] == quote {
				return i + 2
			}
		}
		i++
	}
	return len(data)
}
