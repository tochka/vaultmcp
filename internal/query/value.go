package query

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tochka/vaultmcp/internal/vault"
)

// Values are plain Go values: nil, bool, float64, string, []any,
// map[string]any, plus the types below.

// Date is a point in time; HasTime is false for whole days.
type Date struct {
	T       time.Time
	HasTime bool
}

// Duration is a calendar-aware span: months are kept apart from fixed time.
type Duration struct {
	Months int
	D      time.Duration
}

func (d Duration) approx() time.Duration {
	return time.Duration(d.Months)*30*24*time.Hour + d.D
}

// Link is a link to a note, from frontmatter or link().
type Link struct {
	Target  string
	Display string
	From    string // folder of the note the link was written in
}

// File is a note seen as a file: file.*, link.asFile(), file(…).
type File struct{ N *vault.Note }

// NoteRef is a note seen as a namespace: `this`, whose members are its
// properties plus `file`.
type NoteRef struct{ N *vault.Note }

// Regex is a /…/ literal.
type Regex struct {
	Re     *regexp.Regexp
	Global bool
	Src    string
}

func compileRegex(pat, flags string) (*Regex, error) {
	prefix := ""
	global := false
	for _, f := range flags {
		switch f {
		case 'i':
			prefix += "i"
		case 'm':
			prefix += "m"
		case 's':
			prefix += "s"
		case 'g':
			global = true
		case 'u', 'y':
		default:
			return nil, fmt.Errorf("unknown flag %q", f)
		}
	}
	src := pat
	if prefix != "" {
		src = "(?" + prefix + ")" + pat
	}
	re, err := regexp.Compile(src)
	if err != nil {
		return nil, err
	}
	return &Regex{Re: re, Global: global, Src: "/" + pat + "/" + flags}, nil
}

var (
	wikiOnly = regexp.MustCompile(`^\s*!?\[\[([^\[\]\n]+?)\]\]\s*$`)
	isoDate  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	isoTime  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?$`)
	anyDate  = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
)

// ParseDate parses the date forms used in notes and expressions.
func ParseDate(s string, loc *time.Location) (Date, bool) {
	s = strings.TrimSpace(s)
	switch {
	case isoDate.MatchString(s):
		t, err := time.ParseInLocation("2006-01-02", s, loc)
		return Date{T: t}, err == nil
	case isoTime.MatchString(s):
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02T15:04:05Z0700", "2006-01-02T15:04Z07:00"} {
			if t, err := time.ParseInLocation(layout, s, loc); err == nil {
				return Date{T: t, HasTime: true}, true
			}
		}
	}
	return Date{}, false
}

// ParseDuration parses "14d", "1 week", "1M 4h", "-2w"…
func ParseDuration(s string) (Duration, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Duration{}, false
	}
	sign := 1
	if strings.HasPrefix(s, "-") {
		sign = -1
		s = strings.TrimSpace(s[1:])
	} else if strings.HasPrefix(s, "+") {
		s = strings.TrimSpace(s[1:])
	}
	var d Duration
	seen := false
	for s != "" {
		i := 0
		for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
			i++
		}
		if i == 0 {
			return Duration{}, false
		}
		num, err := strconv.ParseFloat(s[:i], 64)
		if err != nil {
			return Duration{}, false
		}
		s = strings.TrimLeft(s[i:], " ")
		j := 0
		for j < len(s) && (s[j] >= 'a' && s[j] <= 'z' || s[j] >= 'A' && s[j] <= 'Z') {
			j++
		}
		unit := s[:j]
		s = strings.TrimLeft(s[j:], " ,")
		switch unit {
		case "y", "year", "years":
			d.Months += int(num * 12)
		case "M", "month", "months":
			d.Months += int(num)
		case "w", "week", "weeks":
			d.D += time.Duration(num * float64(7*24*time.Hour))
		case "d", "day", "days":
			d.D += time.Duration(num * float64(24*time.Hour))
		case "h", "hour", "hours":
			d.D += time.Duration(num * float64(time.Hour))
		case "m", "minute", "minutes":
			d.D += time.Duration(num * float64(time.Minute))
		case "s", "second", "seconds":
			d.D += time.Duration(num * float64(time.Second))
		case "ms", "millisecond", "milliseconds":
			d.D += time.Duration(num * float64(time.Millisecond))
		default:
			return Duration{}, false
		}
		seen = true
	}
	if !seen {
		return Duration{}, false
	}
	d.Months *= sign
	d.D *= time.Duration(sign)
	return d, true
}

func addDuration(t Date, d Duration, sign int) Date {
	out := t.T.AddDate(0, sign*d.Months, 0).Add(time.Duration(sign) * d.D)
	hasTime := t.HasTime || d.D%(24*time.Hour) != 0
	return Date{T: out, HasTime: hasTime}
}

// convertProp turns a decoded YAML value into a query value, using the
// vault's property types where known.
func convertProp(key string, v any, types map[string]string, from string, loc *time.Location) any {
	switch types[key] {
	case "date", "datetime":
		switch t := v.(type) {
		case time.Time:
			return Date{T: t, HasTime: types[key] == "datetime"}
		case string:
			if d, ok := ParseDate(t, loc); ok {
				return d
			}
		}
	case "number":
		switch t := v.(type) {
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil {
				return f
			}
		}
	case "checkbox":
		if s, ok := v.(string); ok {
			return strings.EqualFold(s, "true")
		}
	case "multitext", "tags", "aliases":
		if s, ok := v.(string); ok {
			return []any{convertValue(s, from, loc)}
		}
	}
	return convertValue(v, from, loc)
}

func convertValue(v any, from string, loc *time.Location) any {
	switch t := v.(type) {
	case nil, bool, float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case uint64:
		return float64(t)
	case time.Time:
		hasTime := t.Hour() != 0 || t.Minute() != 0 || t.Second() != 0
		if !hasTime {
			t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
		}
		return Date{T: t, HasTime: hasTime}
	case string:
		if m := wikiOnly.FindStringSubmatch(t); m != nil {
			target, display, _ := strings.Cut(m[1], "|")
			return Link{Target: vault.StripSubpath(target), Display: display, From: from}
		}
		if d, ok := ParseDate(t, loc); ok {
			return d
		}
		return t
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = convertValue(e, from, loc)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = convertValue(e, from, loc)
		}
		return out
	default:
		return fmt.Sprint(t)
	}
}

// Truthy follows JavaScript truthiness.
func Truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case float64:
		return t != 0 && !math.IsNaN(t)
	case string:
		return t != ""
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	case *File:
		return t != nil && t.N != nil
	}
	return true
}

func isEmpty(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	}
	return false
}

func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "list"
	case map[string]any:
		return "object"
	case Date:
		return "date"
	case Duration:
		return "duration"
	case Link:
		return "link"
	case *File:
		return "file"
	case *NoteRef:
		return "file"
	case *Regex:
		return "regexp"
	}
	return "unknown"
}

// Format renders a value for tool output.
func Format(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case string:
		return t
	case Date:
		if t.HasTime {
			return t.T.Format("2006-01-02 15:04")
		}
		return t.T.Format("2006-01-02")
	case Duration:
		return formatDuration(t)
	case Link:
		if t.Display != "" {
			return "[[" + t.Target + "|" + t.Display + "]]"
		}
		return "[[" + t.Target + "]]"
	case *File:
		if t == nil || t.N == nil {
			return "null"
		}
		return "[[" + t.N.Basename + "]]"
	case *NoteRef:
		return "[[" + t.N.Basename + "]]"
	case *Regex:
		return t.Src
	case []any:
		parts := make([]string, len(t))
		for i, e := range t {
			parts[i] = Format(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = k + ": " + Format(t[k])
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return fmt.Sprint(v)
}

func toString(v any) string {
	if v == nil {
		return ""
	}
	return Format(v)
}

func formatDuration(d Duration) string {
	var parts []string
	if d.Months != 0 {
		parts = append(parts, fmt.Sprintf("%dM", d.Months))
	}
	rest := d.D
	if days := rest / (24 * time.Hour); days != 0 {
		parts = append(parts, fmt.Sprintf("%dd", days))
		rest -= days * 24 * time.Hour
	}
	if rest != 0 || len(parts) == 0 {
		parts = append(parts, rest.String())
	}
	return strings.Join(parts, " ")
}

// formatMoment renders a date with a subset of Moment.js tokens.
func formatMoment(t time.Time, layout string) string {
	var b strings.Builder
	tokens := []struct {
		tok string
		fn  func() string
	}{
		{"YYYY", func() string { return fmt.Sprintf("%04d", t.Year()) }},
		{"YY", func() string { return fmt.Sprintf("%02d", t.Year()%100) }},
		{"MMMM", func() string { return t.Month().String() }},
		{"MMM", func() string { return t.Month().String()[:3] }},
		{"MM", func() string { return fmt.Sprintf("%02d", int(t.Month())) }},
		{"M", func() string { return strconv.Itoa(int(t.Month())) }},
		{"DD", func() string { return fmt.Sprintf("%02d", t.Day()) }},
		{"D", func() string { return strconv.Itoa(t.Day()) }},
		{"dddd", func() string { return t.Weekday().String() }},
		{"ddd", func() string { return t.Weekday().String()[:3] }},
		{"HH", func() string { return fmt.Sprintf("%02d", t.Hour()) }},
		{"H", func() string { return strconv.Itoa(t.Hour()) }},
		{"mm", func() string { return fmt.Sprintf("%02d", t.Minute()) }},
		{"ss", func() string { return fmt.Sprintf("%02d", t.Second()) }},
	}
	for i := 0; i < len(layout); {
		if layout[i] == '[' {
			if j := strings.IndexByte(layout[i:], ']'); j > 0 {
				b.WriteString(layout[i+1 : i+j])
				i += j + 1
				continue
			}
		}
		matched := false
		for _, tk := range tokens {
			if strings.HasPrefix(layout[i:], tk.tok) {
				b.WriteString(tk.fn())
				i += len(tk.tok)
				matched = true
				break
			}
		}
		if !matched {
			b.WriteByte(layout[i])
			i++
		}
	}
	return b.String()
}
