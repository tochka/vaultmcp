// Package query implements a subset of the Obsidian Bases expression
// language for filtering and projecting notes.
package query

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxSourceLen = 4000
	maxDepth     = 64
)

// Node is a parsed expression.
type Node interface{ pos() int }

type (
	Lit struct {
		P int
		V any
	}
	Ident struct {
		P    int
		Name string
	}
	ListLit struct {
		P     int
		Items []Node
	}
	Unary struct {
		P  int
		Op string
		X  Node
	}
	Binary struct {
		P    int
		Op   string
		L, R Node
	}
	Member struct {
		P    int
		X    Node
		Name string
	}
	IndexExpr struct {
		P      int
		X, Idx Node
	}
	Call struct { // global function call: name(args)
		P    int
		Name string
		Args []Node
	}
	MethodCall struct { // x.name(args)
		P    int
		X    Node
		Name string
		Args []Node
	}
)

func (n *Lit) pos() int        { return n.P }
func (n *Ident) pos() int      { return n.P }
func (n *ListLit) pos() int    { return n.P }
func (n *Unary) pos() int      { return n.P }
func (n *Binary) pos() int     { return n.P }
func (n *Member) pos() int     { return n.P }
func (n *IndexExpr) pos() int  { return n.P }
func (n *Call) pos() int       { return n.P }
func (n *MethodCall) pos() int { return n.P }

// SyntaxError points at a column of the source.
type SyntaxError struct {
	Src string
	Pos int // byte offset
	Msg string
}

func (e *SyntaxError) Error() string {
	col := utf8.RuneCountInString(e.Src[:min(e.Pos, len(e.Src))]) + 1
	return fmt.Sprintf("syntax error at column %d in %q: %s", col, e.Src, e.Msg)
}

type tokKind int

const (
	tEOF tokKind = iota
	tNum
	tStr
	tIdent
	tOp
)

type token struct {
	kind tokKind
	s    string
	num  float64
	pos  int
}

type parser struct {
	src   string
	pos   int
	tok   token
	depth int
}

// Parse parses one expression.
func Parse(src string) (Node, error) {
	if len(src) > maxSourceLen {
		return nil, fmt.Errorf("expression longer than %d bytes", maxSourceLen)
	}
	p := &parser{src: src}
	var node Node
	err := func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				if se, ok := r.(*SyntaxError); ok {
					err = se
					return
				}
				panic(r)
			}
		}()
		p.next()
		node = p.expr(1)
		if p.tok.kind != tEOF {
			p.fail(p.tok.pos, "unexpected %q", p.tok.s)
		}
		return nil
	}()
	if err != nil {
		return nil, err
	}
	if err := validate(node); err != nil {
		return nil, err
	}
	return node, nil
}

func (p *parser) fail(pos int, format string, args ...any) {
	panic(&SyntaxError{Src: p.src, Pos: pos, Msg: fmt.Sprintf(format, args...)})
}

var twoCharOps = []string{"&&", "||", "==", "!=", "<=", ">="}

func (p *parser) next() {
	src := p.src
	for p.pos < len(src) && (src[p.pos] == ' ' || src[p.pos] == '\t' || src[p.pos] == '\n' || src[p.pos] == '\r') {
		p.pos++
	}
	start := p.pos
	if p.pos >= len(src) {
		p.tok = token{kind: tEOF, pos: start}
		return
	}
	c := src[p.pos]
	switch {
	case c >= '0' && c <= '9':
		for p.pos < len(src) && (src[p.pos] >= '0' && src[p.pos] <= '9' || src[p.pos] == '.') {
			p.pos++
		}
		f, err := strconv.ParseFloat(src[start:p.pos], 64)
		if err != nil {
			p.fail(start, "bad number %q", src[start:p.pos])
		}
		p.tok = token{kind: tNum, num: f, s: src[start:p.pos], pos: start}
	case c == '"' || c == '\'':
		p.tok = token{kind: tStr, s: p.scanString(c), pos: start}
	default:
		r, size := utf8.DecodeRuneInString(src[p.pos:])
		if unicode.IsLetter(r) || r == '_' || r == '$' {
			for p.pos < len(src) {
				r, size = utf8.DecodeRuneInString(src[p.pos:])
				if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$') {
					break
				}
				p.pos += size
			}
			p.tok = token{kind: tIdent, s: src[start:p.pos], pos: start}
			return
		}
		for _, op := range twoCharOps {
			if strings.HasPrefix(src[p.pos:], op) {
				p.pos += 2
				p.tok = token{kind: tOp, s: op, pos: start}
				return
			}
		}
		if strings.ContainsRune("!<>+-*/%()[],.", r) {
			p.pos += size
			p.tok = token{kind: tOp, s: string(r), pos: start}
			return
		}
		p.fail(start, "unexpected character %q", string(r))
	}
}

func (p *parser) scanString(q byte) string {
	start := p.pos
	p.pos++
	var b strings.Builder
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case c == q:
			p.pos++
			return b.String()
		case c == '\\' && p.pos+1 < len(p.src):
			p.pos++
			switch e := p.src[p.pos]; e {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'u':
				if p.pos+4 < len(p.src) {
					if v, err := strconv.ParseUint(p.src[p.pos+1:p.pos+5], 16, 32); err == nil {
						b.WriteRune(rune(v))
						p.pos += 4
						break
					}
				}
				b.WriteByte('u')
			default:
				b.WriteByte(e)
			}
			p.pos++
		default:
			b.WriteByte(c)
			p.pos++
		}
	}
	p.fail(start, "unterminated string")
	return ""
}

func (p *parser) scanRegex(start int) (string, string) {
	i := start
	var b strings.Builder
	for i < len(p.src) {
		c := p.src[i]
		if c == '\\' && i+1 < len(p.src) {
			if p.src[i+1] == '/' {
				b.WriteByte('/')
			} else {
				b.WriteByte(c)
				b.WriteByte(p.src[i+1])
			}
			i += 2
			continue
		}
		if c == '/' {
			i++
			fstart := i
			for i < len(p.src) && p.src[i] >= 'a' && p.src[i] <= 'z' {
				i++
			}
			p.pos = i
			return b.String(), p.src[fstart:i]
		}
		b.WriteByte(c)
		i++
	}
	p.fail(start-1, "unterminated regular expression")
	return "", ""
}

func (p *parser) expect(op string) {
	if p.tok.kind != tOp || p.tok.s != op {
		p.fail(p.tok.pos, "expected %q", op)
	}
	p.next()
}

func binPrec(t token) int {
	if t.kind != tOp {
		return 0
	}
	switch t.s {
	case "||":
		return 1
	case "&&":
		return 2
	case "==", "!=":
		return 3
	case "<", "<=", ">", ">=":
		return 4
	case "+", "-":
		return 5
	case "*", "/", "%":
		return 6
	}
	return 0
}

func (p *parser) expr(minPrec int) Node {
	p.depth++
	if p.depth > maxDepth {
		p.fail(p.tok.pos, "expression nested too deeply")
	}
	defer func() { p.depth-- }()
	left := p.unary()
	for {
		prec := binPrec(p.tok)
		if prec == 0 || prec < minPrec {
			return left
		}
		op := p.tok
		p.next()
		right := p.expr(prec + 1)
		left = &Binary{P: op.pos, Op: op.s, L: left, R: right}
	}
}

func (p *parser) unary() Node {
	if p.tok.kind == tOp && (p.tok.s == "!" || p.tok.s == "-") {
		op := p.tok
		p.next()
		p.depth++
		if p.depth > maxDepth {
			p.fail(op.pos, "expression nested too deeply")
		}
		x := p.unary()
		p.depth--
		return &Unary{P: op.pos, Op: op.s, X: x}
	}
	return p.postfix(p.primary())
}

func (p *parser) args() []Node {
	p.expect("(")
	var out []Node
	for !(p.tok.kind == tOp && p.tok.s == ")") {
		out = append(out, p.expr(1))
		if p.tok.kind == tOp && p.tok.s == "," {
			p.next()
			continue
		}
		if !(p.tok.kind == tOp && p.tok.s == ")") {
			p.fail(p.tok.pos, "expected \",\" or \")\"")
		}
	}
	p.next()
	return out
}

func (p *parser) primary() Node {
	t := p.tok
	switch t.kind {
	case tNum:
		p.next()
		return &Lit{P: t.pos, V: t.num}
	case tStr:
		p.next()
		return &Lit{P: t.pos, V: t.s}
	case tIdent:
		p.next()
		switch t.s {
		case "true":
			return &Lit{P: t.pos, V: true}
		case "false":
			return &Lit{P: t.pos, V: false}
		case "null":
			return &Lit{P: t.pos, V: nil}
		}
		if p.tok.kind == tOp && p.tok.s == "(" {
			return &Call{P: t.pos, Name: t.s, Args: p.args()}
		}
		return &Ident{P: t.pos, Name: t.s}
	case tOp:
		switch t.s {
		case "(":
			p.next()
			x := p.expr(1)
			p.expect(")")
			return x
		case "[":
			p.next()
			l := &ListLit{P: t.pos}
			for !(p.tok.kind == tOp && p.tok.s == "]") {
				l.Items = append(l.Items, p.expr(1))
				if p.tok.kind == tOp && p.tok.s == "," {
					p.next()
					continue
				}
				if !(p.tok.kind == tOp && p.tok.s == "]") {
					p.fail(p.tok.pos, "expected \",\" or \"]\"")
				}
			}
			p.next()
			return l
		case "/":
			pat, flags := p.scanRegex(t.pos + 1)
			p.next()
			re, err := compileRegex(pat, flags)
			if err != nil {
				p.fail(t.pos, "bad regular expression: %v", err)
			}
			return &Lit{P: t.pos, V: re}
		}
	}
	if t.kind == tEOF {
		p.fail(t.pos, "unexpected end of expression")
	}
	p.fail(t.pos, "unexpected %q", t.s)
	return nil
}

func (p *parser) postfix(x Node) Node {
	for p.tok.kind == tOp {
		switch p.tok.s {
		case ".":
			dot := p.tok
			p.next()
			if p.tok.kind != tIdent {
				p.fail(p.tok.pos, "expected a name after \".\"")
			}
			name := p.tok.s
			p.next()
			if p.tok.kind == tOp && p.tok.s == "(" {
				x = &MethodCall{P: dot.pos, X: x, Name: name, Args: p.args()}
			} else {
				x = &Member{P: dot.pos, X: x, Name: name}
			}
		case "[":
			br := p.tok
			p.next()
			idx := p.expr(1)
			p.expect("]")
			x = &IndexExpr{P: br.pos, X: x, Idx: idx}
		default:
			return x
		}
	}
	return x
}

// validate rejects unknown global functions and methods up front, so that a
// typo is an error instead of a silently empty result.
func validate(n Node) error {
	var err error
	var walk func(Node)
	walk = func(n Node) {
		if err != nil || n == nil {
			return
		}
		switch t := n.(type) {
		case *ListLit:
			for _, it := range t.Items {
				walk(it)
			}
		case *Unary:
			walk(t.X)
		case *Binary:
			walk(t.L)
			walk(t.R)
		case *Member:
			walk(t.X)
		case *IndexExpr:
			walk(t.X)
			walk(t.Idx)
		case *Call:
			if _, ok := globalFuncs[t.Name]; !ok {
				if unsupportedFuncs[t.Name] {
					err = fmt.Errorf("function %s() is not supported: it only renders views in Obsidian", t.Name)
				} else {
					err = fmt.Errorf("unknown function %s(); supported: %s", t.Name, strings.Join(sortedKeys(globalFuncs), ", "))
				}
				return
			}
			for _, a := range t.Args {
				walk(a)
			}
		case *MethodCall:
			if !knownMethods[t.Name] {
				err = fmt.Errorf("unknown method .%s(); supported: %s", t.Name, strings.Join(sortedSet(knownMethods), ", "))
				return
			}
			walk(t.X)
			for _, a := range t.Args {
				walk(a)
			}
		case *Ident:
			if t.Name == "formula" {
				err = fmt.Errorf("formula.* is not supported: formulas belong to a .base file")
			}
		}
	}
	walk(n)
	return err
}
