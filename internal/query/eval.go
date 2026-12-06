package query

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/tochka/vaultmcp/internal/vault"
)

// maxSteps bounds the work one expression may do on one note.
const maxSteps = 200_000

var errBudget = errors.New("expression is too expensive to evaluate")

// Env is the evaluation context for one note.
type Env struct {
	S    *vault.Snapshot
	Cur  *vault.Note // the note being filtered; nil for note-less evaluation
	This *vault.Note // `this`, from the request's context path
	Now  time.Time

	vars  map[string]any
	steps int
}

// Eval evaluates n. Type mismatches on data yield null rather than errors, as
// in Bases; only real problems (budget, bad arguments to date()…) error.
func (e *Env) Eval(n Node) (any, error) {
	e.steps = 0
	return e.eval(n)
}

func (e *Env) loc() *time.Location { return e.S.Opts.Location }

func (e *Env) eval(n Node) (any, error) {
	e.steps++
	if e.steps > maxSteps {
		return nil, errBudget
	}
	switch t := n.(type) {
	case *Lit:
		return t.V, nil
	case *Ident:
		return e.ident(t.Name), nil
	case *ListLit:
		out := make([]any, 0, len(t.Items))
		for _, it := range t.Items {
			v, err := e.eval(it)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case *Unary:
		v, err := e.eval(t.X)
		if err != nil {
			return nil, err
		}
		if t.Op == "!" {
			return !Truthy(v), nil
		}
		switch x := v.(type) {
		case float64:
			return -x, nil
		case Duration:
			return Duration{Months: -x.Months, D: -x.D}, nil
		}
		return nil, nil
	case *Binary:
		return e.binary(t)
	case *Member:
		x, err := e.eval(t.X)
		if err != nil {
			return nil, err
		}
		return e.member(x, t.Name), nil
	case *IndexExpr:
		x, err := e.eval(t.X)
		if err != nil {
			return nil, err
		}
		idx, err := e.eval(t.Idx)
		if err != nil {
			return nil, err
		}
		return e.index(x, idx), nil
	case *Call:
		return e.call(t)
	case *MethodCall:
		x, err := e.eval(t.X)
		if err != nil {
			return nil, err
		}
		return e.method(x, t)
	}
	return nil, fmt.Errorf("unknown node %T", n)
}

func (e *Env) ident(name string) any {
	if v, ok := e.vars[name]; ok {
		return v
	}
	switch name {
	case "file":
		if e.Cur == nil {
			return nil
		}
		return &File{N: e.Cur}
	case "note":
		if e.Cur == nil {
			return nil
		}
		return e.props(e.Cur)
	case "this":
		if e.This == nil {
			return nil
		}
		return &NoteRef{N: e.This}
	}
	if e.Cur == nil {
		return nil
	}
	return e.prop(e.Cur, name)
}

// props returns the converted properties of a note, cached per snapshot.
func (e *Env) props(n *vault.Note) map[string]any {
	if v, ok := e.S.Cache.Load(n); ok {
		return v.(map[string]any)
	}
	out := make(map[string]any, len(n.Props))
	for k, v := range n.Props {
		out[k] = convertProp(k, v, e.S.Opts.Types, n.Folder, e.loc())
	}
	e.S.Cache.Store(n, out)
	return out
}

func (e *Env) prop(n *vault.Note, key string) any {
	p := e.props(n)
	if v, ok := p[key]; ok {
		return v
	}
	for k, v := range p {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return nil
}

func (e *Env) resolve(l Link) *vault.Note {
	if p := e.S.Resolve(l.Target, l.From); p != "" {
		return e.S.Note(p)
	}
	return nil
}

// targetPath is the note path a value refers to, or "".
func (e *Env) targetPath(v any) string {
	switch t := v.(type) {
	case *File:
		if t != nil && t.N != nil {
			return t.N.Path
		}
	case *NoteRef:
		return t.N.Path
	case Link:
		if n := e.resolve(t); n != nil {
			return n.Path
		}
	case string:
		if m := wikiOnly.FindStringSubmatch(t); m != nil {
			t = strings.SplitN(m[1], "|", 2)[0]
		}
		return e.S.Resolve(t, "")
	}
	return ""
}

func (e *Env) member(x any, name string) any {
	switch t := x.(type) {
	case nil:
		return nil
	case *File:
		if t == nil || t.N == nil {
			return nil
		}
		return e.fileMember(t.N, name)
	case *NoteRef:
		if name == "file" {
			return &File{N: t.N}
		}
		return e.prop(t.N, name)
	case Link:
		if n := e.resolve(t); n != nil {
			return e.fileMember(n, name)
		}
		return nil
	case map[string]any:
		return t[name]
	case Date:
		switch name {
		case "year":
			return float64(t.T.Year())
		case "month":
			return float64(t.T.Month())
		case "day":
			return float64(t.T.Day())
		case "hour":
			return float64(t.T.Hour())
		case "minute":
			return float64(t.T.Minute())
		case "second":
			return float64(t.T.Second())
		case "millisecond":
			return float64(t.T.Nanosecond() / 1e6)
		}
	case string:
		if name == "length" {
			return float64(len([]rune(t)))
		}
	case []any:
		if name == "length" {
			return float64(len(t))
		}
	}
	return nil
}

func (e *Env) fileMember(n *vault.Note, name string) any {
	switch name {
	case "name":
		return n.Name
	case "basename":
		return n.Basename
	case "path":
		return n.Path
	case "folder":
		return n.Folder
	case "ext":
		return n.Ext
	case "size":
		return float64(n.Size)
	case "ctime":
		return Date{T: n.CTime.In(e.loc()), HasTime: true}
	case "mtime":
		return Date{T: n.MTime.In(e.loc()), HasTime: true}
	case "tags":
		out := make([]any, len(n.Tags))
		for i, t := range n.Tags {
			out[i] = t
		}
		return out
	case "links", "embeds":
		var out []any
		seen := map[string]bool{}
		for _, l := range n.Links {
			if l.Embed != (name == "embeds") || seen[l.Target] {
				continue
			}
			seen[l.Target] = true
			from := ""
			if l.Markdown {
				from = n.Folder
			}
			out = append(out, Link{Target: l.Target, Display: l.Display, From: from})
		}
		if out == nil {
			out = []any{}
		}
		return out
	case "backlinks":
		bl := e.S.Backlinks(n.Path)
		out := make([]any, len(bl))
		for i, b := range bl {
			out[i] = Link{Target: strings.TrimSuffix(b.Path, ".md")}
		}
		return out
	case "properties":
		return e.props(n)
	case "file":
		return &File{N: n}
	}
	// Extension: any other member of a file is that note's property, so that
	// link.asFile().status works.
	return e.prop(n, name)
}

func (e *Env) index(x, idx any) any {
	switch t := x.(type) {
	case []any:
		f, ok := idx.(float64)
		if !ok {
			return nil
		}
		i := int(f)
		if i < 0 {
			i += len(t)
		}
		if i < 0 || i >= len(t) {
			return nil
		}
		return t[i]
	case map[string]any:
		if k, ok := idx.(string); ok {
			return t[k]
		}
	case *NoteRef:
		if k, ok := idx.(string); ok {
			return e.prop(t.N, k)
		}
	case *File:
		if k, ok := idx.(string); ok && t != nil && t.N != nil {
			return e.fileMember(t.N, k)
		}
	case string:
		if f, ok := idx.(float64); ok {
			r := []rune(t)
			if i := int(f); i >= 0 && i < len(r) {
				return string(r[i])
			}
		}
	}
	return nil
}

func (e *Env) binary(b *Binary) (any, error) {
	l, err := e.eval(b.L)
	if err != nil {
		return nil, err
	}
	switch b.Op {
	case "&&":
		if !Truthy(l) {
			return l, nil
		}
		return e.eval(b.R)
	case "||":
		if Truthy(l) {
			return l, nil
		}
		return e.eval(b.R)
	}
	r, err := e.eval(b.R)
	if err != nil {
		return nil, err
	}
	switch b.Op {
	case "==":
		return e.equal(l, r), nil
	case "!=":
		return !e.equal(l, r), nil
	case "<", "<=", ">", ">=":
		c, ok := e.compare(l, r)
		if !ok {
			return false, nil
		}
		switch b.Op {
		case "<":
			return c < 0, nil
		case "<=":
			return c <= 0, nil
		case ">":
			return c > 0, nil
		default:
			return c >= 0, nil
		}
	}
	return e.arith(b.Op, l, r), nil
}

func asDuration(v any) (Duration, bool) {
	switch t := v.(type) {
	case Duration:
		return t, true
	case string:
		return ParseDuration(t)
	}
	return Duration{}, false
}

func (e *Env) arith(op string, l, r any) any {
	switch a := l.(type) {
	case float64:
		if b, ok := r.(float64); ok {
			switch op {
			case "+":
				return a + b
			case "-":
				return a - b
			case "*":
				return a * b
			case "/":
				return a / b
			case "%":
				return math.Mod(a, b)
			}
		}
	case Date:
		if b, ok := r.(Date); ok && op == "-" {
			return Duration{D: a.T.Sub(b.T)}
		}
		if d, ok := asDuration(r); ok && (op == "+" || op == "-") {
			sign := 1
			if op == "-" {
				sign = -1
			}
			return addDuration(a, d, sign)
		}
	case Duration:
		if b, ok := asDuration(r); ok && (op == "+" || op == "-") {
			if op == "-" {
				b = Duration{Months: -b.Months, D: -b.D}
			}
			return Duration{Months: a.Months + b.Months, D: a.D + b.D}
		}
		if f, ok := r.(float64); ok {
			switch op {
			case "*":
				return Duration{Months: int(float64(a.Months) * f), D: time.Duration(float64(a.D) * f)}
			case "/":
				if f != 0 {
					return Duration{Months: int(float64(a.Months) / f), D: time.Duration(float64(a.D) / f)}
				}
			}
		}
	}
	if op == "+" {
		_, ls := l.(string)
		_, rs := r.(string)
		if ls || rs {
			return toString(l) + toString(r)
		}
	}
	return nil
}

func (e *Env) equal(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	switch x := a.(type) {
	case Link, *File, *NoteRef:
		return e.sameNote(x, b)
	case Date:
		switch y := b.(type) {
		case Date:
			return x.T.Equal(y.T)
		case string:
			if d, ok := ParseDate(y, e.loc()); ok {
				return x.T.Equal(d.T)
			}
		}
		return false
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !e.equal(x[i], y[i]) {
				return false
			}
		}
		return true
	case string:
		switch b.(type) {
		case Link, *File, *NoteRef, Date:
			return e.equal(b, a)
		}
	case Duration:
		if y, ok := asDuration(b); ok {
			return x.approx() == y.approx()
		}
		return false
	case *Regex:
		y, ok := b.(*Regex)
		return ok && x.Src == y.Src
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			if !e.equal(v, y[k]) {
				return false
			}
		}
		return true
	}
	return a == b
}

// sameNote: two links are equal when they point to the same note, or, when
// unresolved, when their text matches.
func (e *Env) sameNote(a, b any) bool {
	pa, pb := e.targetPath(a), e.targetPath(b)
	if pa != "" || pb != "" {
		return pa == pb
	}
	return strings.EqualFold(linkText(a), linkText(b))
}

func linkText(v any) string {
	switch t := v.(type) {
	case Link:
		return t.Target
	case string:
		if m := wikiOnly.FindStringSubmatch(t); m != nil {
			return vault.StripSubpath(strings.SplitN(m[1], "|", 2)[0])
		}
		return t
	}
	return Format(v)
}

func (e *Env) compare(a, b any) (int, bool) {
	switch x := a.(type) {
	case float64:
		switch y := b.(type) {
		case float64:
			return cmp3(x, y), true
		case Duration:
			return cmp3(x, float64(y.approx().Milliseconds())), true
		}
	case string:
		switch y := b.(type) {
		case string:
			return strings.Compare(x, y), true
		case Date:
			if d, ok := ParseDate(x, e.loc()); ok {
				return d.T.Compare(y.T), true
			}
		}
	case Date:
		switch y := b.(type) {
		case Date:
			return x.T.Compare(y.T), true
		case string:
			if d, ok := ParseDate(y, e.loc()); ok {
				return x.T.Compare(d.T), true
			}
		}
	case Duration:
		if y, ok := asDuration(b); ok {
			return cmp3(float64(x.approx()), float64(y.approx())), true
		}
		if y, ok := b.(float64); ok {
			return cmp3(float64(x.approx().Milliseconds()), y), true
		}
	case bool:
		if y, ok := b.(bool); ok {
			return cmp3(b2f(x), b2f(y)), true
		}
	case Link:
		return strings.Compare(strings.ToLower(x.Target), strings.ToLower(linkText(b))), true
	}
	return 0, false
}

func cmp3(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// Compare orders two values for sorting: nulls last, then by natural order,
// falling back to the formatted text.
func (e *Env) Compare(a, b any) int {
	if a == nil || b == nil {
		switch {
		case a == nil && b == nil:
			return 0
		case a == nil:
			return 1
		default:
			return -1
		}
	}
	if c, ok := e.compare(a, b); ok {
		return c
	}
	return strings.Compare(strings.ToLower(Format(a)), strings.ToLower(Format(b)))
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedSet(m map[string]bool) []string { return sortedKeys(m) }
