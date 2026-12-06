package query

import (
	"fmt"
	"strings"
)

// Filter is a Bases filter: an expression string, or {and|or|not: [...]}.
// A plain list means "and". `not` is true when none of its items is true.
type Filter struct {
	Op   string // "expr", "and", "or", "not"
	Src  string
	Expr Node
	Kids []*Filter
}

// CompileFilter accepts the shapes Bases uses in `filters:`.
func CompileFilter(v any) (*Filter, error) {
	switch t := v.(type) {
	case nil:
		return nil, nil
	case string:
		if strings.TrimSpace(t) == "" {
			return nil, nil
		}
		n, err := Parse(t)
		if err != nil {
			return nil, err
		}
		return &Filter{Op: "expr", Src: t, Expr: n}, nil
	case []any:
		return compileGroup("and", t)
	case map[string]any:
		if len(t) != 1 {
			return nil, fmt.Errorf("a filter object must have exactly one key: and, or or not")
		}
		for k, items := range t {
			list, ok := items.([]any)
			if !ok {
				if s, isStr := items.(string); isStr {
					list = []any{s}
				} else {
					return nil, fmt.Errorf("%q must hold a list of filters", k)
				}
			}
			switch k {
			case "and", "or", "not":
				return compileGroup(k, list)
			}
			return nil, fmt.Errorf("unknown filter key %q: use and, or or not", k)
		}
	}
	return nil, fmt.Errorf("a filter must be an expression string or {and|or|not: [...]}, got %T", v)
}

func compileGroup(op string, items []any) (*Filter, error) {
	f := &Filter{Op: op}
	for _, it := range items {
		k, err := CompileFilter(it)
		if err != nil {
			return nil, err
		}
		if k != nil {
			f.Kids = append(f.Kids, k)
		}
	}
	return f, nil
}

// Match evaluates the filter for env.Cur. A nil filter matches everything.
func (f *Filter) Match(e *Env) (bool, error) {
	if f == nil {
		return true, nil
	}
	switch f.Op {
	case "expr":
		v, err := e.Eval(f.Expr)
		if err != nil {
			return false, fmt.Errorf("%s: %w", f.Src, err)
		}
		return Truthy(v), nil
	case "and":
		for _, k := range f.Kids {
			ok, err := k.Match(e)
			if err != nil || !ok {
				return false, err
			}
		}
		return true, nil
	case "or":
		for _, k := range f.Kids {
			ok, err := k.Match(e)
			if err != nil {
				return false, err
			}
			if ok {
				return true, nil
			}
		}
		return len(f.Kids) == 0, nil
	case "not":
		for _, k := range f.Kids {
			ok, err := k.Match(e)
			if err != nil {
				return false, err
			}
			if ok {
				return false, nil
			}
		}
		return true, nil
	}
	return false, fmt.Errorf("bad filter op %q", f.Op)
}
