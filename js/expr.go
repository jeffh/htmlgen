package js

import "unicode/utf8"

// jsBuf is a pooled byte buffer for assembling JavaScript output without
// discarding its backing array across renders (unlike strings.Builder.Reset).
type jsBuf []byte

func (b *jsBuf) WriteString(s string) { *b = append(*b, s...) }
func (b *jsBuf) WriteByte(c byte) error {
	*b = append(*b, c)
	return nil
}
func (b *jsBuf) WriteRune(r rune) { *b = utf8.AppendRune(*b, r) }
func (b *jsBuf) String() string   { return string(*b) }

// Expr represents a JavaScript expression that produces a value.
// Expr is a fluent value: operator and access methods chain to build
// larger expressions.
//
// The zero value is invalid; construct an Expr via one of the package
// constructors (Int, String, Ident, Raw, etc.).
type Expr struct {
	node exprNode
}

// Stmt represents a JavaScript statement.
//
// Statements are produced by package functions (If, Let, Return, ...) and
// by methods on Expr that yield assignment-like statements (Assign,
// AddAssign, Incr, ...).
type Stmt struct {
	node stmtNode
}

// exprNode is the unexported interface satisfied by every expression
// AST node.
type exprNode interface {
	js(sb *jsBuf)
}

// stmtNode is the unexported interface satisfied by every statement
// AST node.
type stmtNode interface {
	stmt(sb *jsBuf)
}

// js writes the JavaScript expression to sb. nil nodes write nothing.
func (e Expr) js(sb *jsBuf) {
	if e.node == nil {
		return
	}
	e.node.js(sb)
}

// stmt writes the JavaScript statement to sb. nil nodes write nothing.
func (s Stmt) stmt(sb *jsBuf) {
	if s.node == nil {
		return
	}
	s.node.stmt(sb)
}

// rawNode represents arbitrary JS code injected via Raw().
type rawNode string

func (r rawNode) js(sb *jsBuf) { sb.WriteString(string(r)) }

// Raw injects raw JavaScript code. This is the ONLY way to inject arbitrary JS.
// Use with caution as this bypasses type safety.
func Raw(code string) Expr {
	return Expr{node: rawNode(code)}
}

// exprStmtNode wraps an expression to be used as a statement.
type exprStmtNode struct{ expr Expr }

func (e exprStmtNode) stmt(sb *jsBuf) { e.expr.js(sb) }

// Stmt converts an expression to a statement.
func (e Expr) Stmt() Stmt {
	return Stmt{node: exprStmtNode{e}}
}

// ExprStmt converts an expression to a statement. It is equivalent to
// e.Stmt() and is provided as a free function for symmetry with Return,
// Throw, etc.
func ExprStmt(e Expr) Stmt {
	return e.Stmt()
}
