package query

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/tochka/vaultmcp/internal/vault"
)

type globalFunc func(e *Env, c *Call) (any, error)

var globalFuncs map[string]globalFunc

var unsupportedFuncs = map[string]bool{"image": true, "icon": true, "html": true, "escapeHTML": true}

func init() {
	globalFuncs = map[string]globalFunc{
		"today": func(e *Env, c *Call) (any, error) {
			n := e.Now.In(e.loc())
			return Date{T: time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, e.loc())}, nil
		},
		"now": func(e *Env, c *Call) (any, error) {
			return Date{T: e.Now.In(e.loc()), HasTime: true}, nil
		},
		"date": func(e *Env, c *Call) (any, error) {
			args, err := e.evalArgs(c.Args, 1, 1, "date")
			if err != nil {
				return nil, err
			}
			switch t := args[0].(type) {
			case Date:
				return t, nil
			case string:
				if d, ok := ParseDate(t, e.loc()); ok {
					return d, nil
				}
				return nil, fmt.Errorf("date(%q): expected YYYY-MM-DD or YYYY-MM-DD HH:mm:ss", t)
			}
			return nil, nil
		},
		"duration": func(e *Env, c *Call) (any, error) {
			args, err := e.evalArgs(c.Args, 1, 1, "duration")
			if err != nil {
				return nil, err
			}
			if d, ok := asDuration(args[0]); ok {
				return d, nil
			}
			return nil, fmt.Errorf("duration(%s): expected e.g. \"14d\", \"2 weeks\", \"1M\"", Format(args[0]))
		},
		"link": func(e *Env, c *Call) (any, error) {
			args, err := e.evalArgs(c.Args, 1, 2, "link")
			if err != nil {
				return nil, err
			}
			l := Link{}
			switch t := args[0].(type) {
			case Link:
				l = t
			case *File:
				if t == nil || t.N == nil {
					return nil, nil
				}
				l.Target = strings.TrimSuffix(t.N.Path, ".md")
			case *NoteRef:
				l.Target = strings.TrimSuffix(t.N.Path, ".md")
			case string:
				l.Target = linkText(t)
			default:
				return nil, nil
			}
			if len(args) > 1 {
				l.Display = toString(args[1])
			}
			return l, nil
		},
		"file": func(e *Env, c *Call) (any, error) {
			args, err := e.evalArgs(c.Args, 1, 1, "file")
			if err != nil {
				return nil, err
			}
			if p := e.targetPath(args[0]); p != "" {
				return &File{N: e.S.Note(p)}, nil
			}
			return nil, nil
		},
		"list": func(e *Env, c *Call) (any, error) {
			args, err := e.evalArgs(c.Args, 1, 1, "list")
			if err != nil {
				return nil, err
			}
			if l, ok := args[0].([]any); ok {
				return l, nil
			}
			if args[0] == nil {
				return []any{}, nil
			}
			return []any{args[0]}, nil
		},
		"if": func(e *Env, c *Call) (any, error) {
			if len(c.Args) < 2 || len(c.Args) > 3 {
				return nil, fmt.Errorf("if(condition, then, else?) takes 2 or 3 arguments")
			}
			cond, err := e.eval(c.Args[0])
			if err != nil {
				return nil, err
			}
			if Truthy(cond) {
				return e.eval(c.Args[1])
			}
			if len(c.Args) == 3 {
				return e.eval(c.Args[2])
			}
			return nil, nil
		},
		"number": func(e *Env, c *Call) (any, error) {
			args, err := e.evalArgs(c.Args, 1, 1, "number")
			if err != nil {
				return nil, err
			}
			return toNumber(args[0]), nil
		},
		"max": func(e *Env, c *Call) (any, error) { return e.extreme(c, 1) },
		"min": func(e *Env, c *Call) (any, error) { return e.extreme(c, -1) },
	}
}

func toNumber(v any) any {
	switch t := v.(type) {
	case float64:
		return t
	case bool:
		return b2f(t)
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil {
			return f
		}
	case Date:
		return float64(t.T.UnixMilli())
	case Duration:
		return float64(t.approx().Milliseconds())
	}
	return nil
}

func (e *Env) extreme(c *Call, sign int) (any, error) {
	args, err := e.evalArgs(c.Args, 1, 1000, c.Name)
	if err != nil {
		return nil, err
	}
	return e.listExtreme(args, sign), nil
}

func (e *Env) listExtreme(items []any, sign int) any {
	var best any
	for _, v := range items {
		if v == nil {
			continue
		}
		if best == nil {
			best = v
			continue
		}
		if c, ok := e.compare(v, best); ok && c*sign > 0 {
			best = v
		}
	}
	return best
}

func (e *Env) evalArgs(nodes []Node, minN, maxN int, name string) ([]any, error) {
	if len(nodes) < minN || len(nodes) > maxN {
		if minN == maxN {
			return nil, fmt.Errorf("%s() takes %d argument(s), got %d", name, minN, len(nodes))
		}
		return nil, fmt.Errorf("%s() takes %d to %d arguments, got %d", name, minN, maxN, len(nodes))
	}
	out := make([]any, len(nodes))
	for i, n := range nodes {
		v, err := e.eval(n)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (e *Env) call(c *Call) (any, error) {
	f, ok := globalFuncs[c.Name]
	if !ok {
		return nil, fmt.Errorf("unknown function %s()", c.Name)
	}
	return f(e, c)
}

// knownMethods is every method name accepted on any type; checked at parse
// time.
var knownMethods = map[string]bool{
	// any
	"isTruthy": true, "isType": true, "toString": true, "isEmpty": true,
	// date
	"date": true, "format": true, "time": true, "relative": true,
	// string
	"contains": true, "containsAll": true, "containsAny": true, "startsWith": true, "endsWith": true,
	"lower": true, "upper": true, "title": true, "trim": true, "replace": true, "repeat": true,
	"reverse": true, "slice": true, "split": true, "dates": true,
	// number
	"abs": true, "ceil": true, "floor": true, "round": true, "toFixed": true,
	// list
	"filter": true, "map": true, "reduce": true, "flat": true, "join": true, "sort": true,
	"unique": true, "max": true, "min": true,
	// link / file
	"asFile": true, "linksTo": true, "asLink": true, "hasTag": true, "hasLink": true,
	"inFolder": true, "hasProperty": true, "section": true,
	// object / regexp
	"keys": true, "values": true, "matches": true,
}

func (e *Env) method(x any, m *MethodCall) (any, error) {
	// Lambda methods take their argument unevaluated.
	if list, ok := x.([]any); ok {
		switch m.Name {
		case "filter", "map":
			return e.lambdaList(list, m)
		case "reduce":
			return e.reduce(list, m)
		}
	}
	args := make([]any, len(m.Args))
	for i, a := range m.Args {
		v, err := e.eval(a)
		if err != nil {
			return nil, err
		}
		args[i] = v
	}
	arg := func(i int) any {
		if i < len(args) {
			return args[i]
		}
		return nil
	}

	switch m.Name {
	case "isTruthy":
		return Truthy(x), nil
	case "isType":
		return typeName(x) == toString(arg(0)), nil
	case "toString":
		return toString(x), nil
	case "isEmpty":
		return isEmpty(x), nil
	}

	switch t := x.(type) {
	case nil:
		return nil, nil
	case string:
		return e.stringMethod(t, m.Name, args)
	case float64:
		return numberMethod(t, m.Name, args), nil
	case Date:
		return e.dateMethod(t, m.Name, args), nil
	case []any:
		return e.listMethod(t, m.Name, args), nil
	case Link:
		switch m.Name {
		case "asFile":
			if n := e.resolve(t); n != nil {
				return &File{N: n}, nil
			}
			return nil, nil
		case "linksTo":
			if n := e.resolve(t); n != nil {
				return e.fileMethod(n, "hasLink", args), nil
			}
			return false, nil
		}
		if n := e.resolve(t); n != nil {
			return e.fileMethod(n, m.Name, args), nil
		}
		if m.Name == "contains" || m.Name == "startsWith" {
			return e.stringMethod(t.Target, m.Name, args)
		}
		return nil, nil
	case *File:
		if t == nil || t.N == nil {
			return nil, nil
		}
		return e.fileMethod(t.N, m.Name, args), nil
	case *NoteRef:
		return e.fileMethod(t.N, m.Name, args), nil
	case map[string]any:
		switch m.Name {
		case "keys":
			out := make([]any, 0, len(t))
			for _, k := range sortedKeys(t) {
				out = append(out, k)
			}
			return out, nil
		case "values":
			out := make([]any, 0, len(t))
			for _, k := range sortedKeys(t) {
				out = append(out, t[k])
			}
			return out, nil
		}
	case *Regex:
		if m.Name == "matches" {
			return t.Re.MatchString(toString(arg(0))), nil
		}
	}
	return nil, nil
}

func (e *Env) withVars(vars map[string]any, fn func() (any, error)) (any, error) {
	saved := e.vars
	merged := make(map[string]any, len(saved)+len(vars))
	for k, v := range saved {
		merged[k] = v
	}
	for k, v := range vars {
		merged[k] = v
	}
	e.vars = merged
	defer func() { e.vars = saved }()
	return fn()
}

func (e *Env) lambdaList(list []any, m *MethodCall) (any, error) {
	if len(m.Args) != 1 {
		return nil, fmt.Errorf(".%s() takes one expression using `value` (and `index`)", m.Name)
	}
	out := make([]any, 0, len(list))
	for i, v := range list {
		r, err := e.withVars(map[string]any{"value": v, "index": float64(i)}, func() (any, error) { return e.eval(m.Args[0]) })
		if err != nil {
			return nil, err
		}
		if m.Name == "map" {
			out = append(out, r)
		} else if Truthy(r) {
			out = append(out, v)
		}
	}
	return out, nil
}

func (e *Env) reduce(list []any, m *MethodCall) (any, error) {
	if len(m.Args) < 1 || len(m.Args) > 2 {
		return nil, fmt.Errorf(".reduce(expression, initial) uses `value`, `index` and `acc`")
	}
	var acc any
	if len(m.Args) == 2 {
		v, err := e.eval(m.Args[1])
		if err != nil {
			return nil, err
		}
		acc = v
	}
	for i, v := range list {
		r, err := e.withVars(map[string]any{"value": v, "index": float64(i), "acc": acc}, func() (any, error) { return e.eval(m.Args[0]) })
		if err != nil {
			return nil, err
		}
		acc = r
	}
	return acc, nil
}

func strArgs(args []any) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = toString(a)
	}
	return out
}

func (e *Env) stringMethod(s, name string, args []any) (any, error) {
	arg := func(i int) any {
		if i < len(args) {
			return args[i]
		}
		return nil
	}
	switch name {
	case "contains":
		return strings.Contains(s, toString(arg(0))), nil
	case "containsAll":
		for _, a := range strArgs(args) {
			if !strings.Contains(s, a) {
				return false, nil
			}
		}
		return true, nil
	case "containsAny":
		for _, a := range strArgs(args) {
			if strings.Contains(s, a) {
				return true, nil
			}
		}
		return false, nil
	case "startsWith":
		return strings.HasPrefix(s, toString(arg(0))), nil
	case "endsWith":
		return strings.HasSuffix(s, toString(arg(0))), nil
	case "lower":
		return strings.ToLower(s), nil
	case "upper":
		return strings.ToUpper(s), nil
	case "title":
		prev := ' '
		return strings.Map(func(r rune) rune {
			defer func() { prev = r }()
			if unicode.IsSpace(prev) {
				return unicode.ToUpper(r)
			}
			return r
		}, s), nil
	case "trim":
		return strings.TrimSpace(s), nil
	case "replace":
		repl := toString(arg(1))
		if re, ok := arg(0).(*Regex); ok {
			if re.Global {
				return re.Re.ReplaceAllString(s, repl), nil
			}
			loc := re.Re.FindStringSubmatchIndex(s)
			if loc == nil {
				return s, nil
			}
			var dst []byte
			dst = re.Re.ExpandString(dst, repl, s, loc)
			return s[:loc[0]] + string(dst) + s[loc[1]:], nil
		}
		return strings.ReplaceAll(s, toString(arg(0)), repl), nil
	case "repeat":
		if n, ok := arg(0).(float64); ok && n >= 0 && n*float64(len(s)) < 1e6 {
			return strings.Repeat(s, int(n)), nil
		}
		return nil, nil
	case "reverse":
		r := []rune(s)
		for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
			r[i], r[j] = r[j], r[i]
		}
		return string(r), nil
	case "slice":
		r := []rune(s)
		a, b := sliceBounds(len(r), args)
		return string(r[a:b]), nil
	case "split":
		var parts []string
		if re, ok := arg(0).(*Regex); ok {
			parts = re.Re.Split(s, -1)
		} else {
			parts = strings.Split(s, toString(arg(0)))
		}
		if n, ok := arg(1).(float64); ok && int(n) >= 0 && int(n) < len(parts) {
			parts = parts[:int(n)]
		}
		out := make([]any, len(parts))
		for i, p := range parts {
			out[i] = p
		}
		return out, nil
	case "dates":
		var out []any
		for _, m := range anyDate.FindAllString(s, -1) {
			if d, ok := ParseDate(m, e.loc()); ok {
				out = append(out, d)
			}
		}
		if out == nil {
			out = []any{}
		}
		return out, nil
	}
	return nil, nil
}

func sliceBounds(n int, args []any) (int, int) {
	norm := func(v any, def int) int {
		f, ok := v.(float64)
		if !ok {
			return def
		}
		i := int(f)
		if i < 0 {
			i += n
		}
		return max(0, min(i, n))
	}
	var a, b any
	if len(args) > 0 {
		a = args[0]
	}
	if len(args) > 1 {
		b = args[1]
	}
	start, end := norm(a, 0), norm(b, n)
	if end < start {
		end = start
	}
	return start, end
}

func numberMethod(f float64, name string, args []any) any {
	switch name {
	case "abs":
		return math.Abs(f)
	case "ceil":
		return math.Ceil(f)
	case "floor":
		return math.Floor(f)
	case "round":
		digits := 0.0
		if len(args) > 0 {
			digits, _ = args[0].(float64)
		}
		p := math.Pow(10, digits)
		return math.Round(f*p) / p
	case "toFixed":
		prec := 0
		if len(args) > 0 {
			if p, ok := args[0].(float64); ok {
				prec = int(p)
			}
		}
		return strconv.FormatFloat(f, 'f', max(0, min(prec, 20)), 64)
	}
	return nil
}

func (e *Env) dateMethod(d Date, name string, args []any) any {
	switch name {
	case "date":
		t := d.T
		return Date{T: time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())}
	case "time":
		return d.T.Format("15:04:05")
	case "format":
		layout := "YYYY-MM-DD"
		if len(args) > 0 {
			layout = toString(args[0])
		}
		return formatMoment(d.T, layout)
	case "relative":
		diff := e.Now.Sub(d.T)
		days := int(math.Round(diff.Hours() / 24))
		switch {
		case days == 0:
			return "today"
		case days > 0:
			return fmt.Sprintf("%d days ago", days)
		default:
			return fmt.Sprintf("in %d days", -days)
		}
	}
	return nil
}

func (e *Env) listMethod(l []any, name string, args []any) any {
	contains := func(v any) bool {
		for _, x := range l {
			if e.equal(x, v) {
				return true
			}
		}
		return false
	}
	switch name {
	case "contains":
		if len(args) == 0 {
			return false
		}
		return contains(args[0])
	case "containsAll":
		for _, a := range args {
			if !contains(a) {
				return false
			}
		}
		return true
	case "containsAny":
		for _, a := range args {
			if contains(a) {
				return true
			}
		}
		return false
	case "flat":
		var out []any
		for _, x := range l {
			if sub, ok := x.([]any); ok {
				out = append(out, sub...)
			} else {
				out = append(out, x)
			}
		}
		if out == nil {
			out = []any{}
		}
		return out
	case "join":
		sep := ","
		if len(args) > 0 {
			sep = toString(args[0])
		}
		return strings.Join(strArgs(l), sep)
	case "reverse":
		out := make([]any, len(l))
		for i, x := range l {
			out[len(l)-1-i] = x
		}
		return out
	case "slice":
		a, b := sliceBounds(len(l), args)
		return append([]any{}, l[a:b]...)
	case "sort":
		out := append([]any{}, l...)
		sort.SliceStable(out, func(i, j int) bool { return e.Compare(out[i], out[j]) < 0 })
		return out
	case "unique":
		var out []any
		for _, x := range l {
			dup := false
			for _, y := range out {
				if e.equal(x, y) {
					dup = true
					break
				}
			}
			if !dup {
				out = append(out, x)
			}
		}
		if out == nil {
			out = []any{}
		}
		return out
	case "max":
		return e.listExtreme(l, 1)
	case "min":
		return e.listExtreme(l, -1)
	}
	return nil
}

func (e *Env) fileMethod(n *vault.Note, name string, args []any) any {
	switch name {
	case "hasTag":
		for _, a := range args {
			if n.HasTag(toString(a)) {
				return true
			}
		}
		return false
	case "inFolder":
		if len(args) == 0 {
			return false
		}
		return n.InFolder(toString(args[0]))
	case "hasProperty":
		if len(args) == 0 {
			return false
		}
		key := toString(args[0])
		for k := range n.Props {
			if strings.EqualFold(k, key) {
				return true
			}
		}
		return false
	case "hasLink":
		if len(args) == 0 {
			return false
		}
		want := e.targetPath(args[0])
		text := strings.ToLower(linkText(args[0]))
		for i, p := range e.S.ResolvedLinks(n) {
			if want != "" && p == want {
				return true
			}
			if want == "" && p == "" && strings.ToLower(n.Links[i].Target) == text {
				return true
			}
		}
		return false
	case "asLink":
		l := Link{Target: strings.TrimSuffix(n.Path, ".md")}
		if len(args) > 0 {
			l.Display = toString(args[0])
		}
		return l
	case "section":
		if len(args) == 0 {
			return nil
		}
		if text, ok := n.Section(toString(args[0])); ok {
			return text
		}
		return nil
	case "contains", "startsWith", "endsWith":
		r, _ := e.stringMethod(n.Basename, name, args)
		return r
	}
	return nil
}
