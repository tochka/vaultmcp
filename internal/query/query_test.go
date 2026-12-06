package query_test

import (
	"strings"
	"testing"
	"time"

	"github.com/tochka/vaultmcp/internal/query"
	"github.com/tochka/vaultmcp/internal/testvault"
	"github.com/tochka/vaultmcp/internal/vault"
)

func snapshot(t *testing.T) *vault.Snapshot {
	t.Helper()
	ix, err := vault.Open(vault.Options{Root: testvault.Make(t), Location: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	s, err := ix.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var now = time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC)

func eval(t *testing.T, s *vault.Snapshot, note, expr string) any {
	t.Helper()
	n, err := query.Parse(expr)
	if err != nil {
		t.Fatalf("parse %q: %v", expr, err)
	}
	env := &query.Env{S: s, Now: now}
	if note != "" {
		env.Cur = s.Note(note)
		if env.Cur == nil {
			t.Fatalf("no note %s", note)
		}
	}
	v, err := env.Eval(n)
	if err != nil {
		t.Fatalf("eval %q: %v", expr, err)
	}
	return v
}

func TestExpressions(t *testing.T) {
	s := snapshot(t)
	alpha := "Projects/Alpha.md"
	cases := []struct {
		note, expr, want string
	}{
		{alpha, `file.hasTag("project")`, "true"},
		{alpha, `file.hasTag("#work")`, "true"}, // nested inline tag
		{alpha, `file.hasTag("work/meeting", "nope")`, "true"},
		{alpha, `file.hasTag("meeting")`, "false"},
		{alpha, `file.inFolder("Projects")`, "true"},
		{alpha, `file.inFolder("Proj")`, "false"},
		{alpha, `status == "active" && !file.inFolder("Templates")`, "true"},
		{alpha, `["active", "waiting"].contains(status)`, "true"},
		{alpha, `up == link("Home")`, "true"},
		{alpha, `up == "[[Home]]"`, "true"},
		{alpha, `up.asFile().aliases`, "[home]"},
		{alpha, `file.name`, "Alpha.md"},
		{alpha, `file.basename + "!"`, "Alpha!"},
		{alpha, `file.folder`, "Projects"},
		{alpha, `start`, "2026-11-01"},
		{alpha, `start < date("2026-12-01")`, "true"},
		{alpha, `start >= today() - "14d"`, "false"},
		{alpha, `start >= today() - "2M"`, "true"},
		{alpha, `start.format("DD.MM.YYYY")`, "01.11.2026"},
		{alpha, `start.year`, "2026"},
		{alpha, `rating + 1`, "5"}, // typed as number by types.json
		{alpha, `missing.isEmpty()`, "true"},
		{alpha, `missing == null`, "true"},
		{alpha, `missing.lower()`, "null"},
		{alpha, `file.section("Log").dates().max()`, "2026-12-01"},
		{alpha, `file.section("log").split("\n").length`, "2"},
		{alpha, `file.section("Missing")`, "null"},
		{alpha, `file.backlinks.length`, "5"},
		{alpha, `file.backlinks.filter(value.asFile().hasTag("daily") && value.asFile().date >= today() - "7d").map(value.asFile().basename)`, "[2026-12-05]"},
		{alpha, `[1, 2, 3].reduce(acc + value, 0)`, "6"},
		{alpha, `[3, 1, 2].sort().reverse().join("-")`, "3-2-1"},
		{alpha, `[1, [2, 3]].flat().length`, "3"},
		{alpha, `if(status == "active", "yes", "no")`, "yes"},
		{alpha, `"a,b,c".split(",", 2)`, "[a, b]"},
		{alpha, `"Hello".replace(/l/g, "L")`, "HeLLo"},
		{alpha, `/al.ha/i.matches(file.basename)`, "true"},
		{alpha, `"x".isType("string") && (1).isType("number")`, "true"},
		{alpha, `max(1, 5, 3) - min(4, 2)`, "3"},
		{alpha, `number("2.5") * 2`, "5"},
		{alpha, `(date("2026-12-10") - date("2026-12-01")) > duration("1w")`, "true"},
		{alpha, `date("2024-12-01") + "1M" + "4h" + "3m"`, "2025-01-01 04:03"},
		{alpha, `this`, "null"},
		{alpha, `note["status"]`, "active"},
		{alpha, `file.properties.status`, "active"},
		{"Projects/Beta.md", `file.hasTag("not-a-tag")`, "false"},
		{"Projects/Beta.md", `file.links.length`, "1"}, // [[NotALink]] is in a code block
		{"Projects/Beta.md", `due.isType("date")`, "true"},
		{"Projects/Gamma.md", `file.hasLink(link("Alpha"))`, "true"},
		{"Projects/Gamma.md", `file.hasLink(link("Home"))`, "true"}, // markdown link ../Home.md
		{"Projects/Gamma.md", `file.hasTag("project")`, "true"},     // tags as a plain string
		{"Bad.md", `file.properties.isEmpty()`, "true"},
		{"Projects/Ёжик.md", `up == link("Alpha")`, "true"},
		{"", `today()`, "2026-12-06"},
	}
	for _, c := range cases {
		got := query.Format(eval(t, s, c.note, c.expr))
		if got != c.want {
			t.Errorf("%s: %s = %s, want %s", c.note, c.expr, got, c.want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for expr, want := range map[string]string{
		`file.hasTagg("x")`: "unknown method .hasTagg()",
		`fooBar(1)`:         "unknown function fooBar()",
		`image("x.png")`:    "only renders views",
		`formula.price > 1`: "formula.* is not supported",
		`status == `:        "unexpected end",
		`"unterminated`:     "unterminated string",
		`(1 + 2`:            `expected ")"`,
		`a ? b : c`:         "unexpected character",
		strings.Repeat("(", 100) + "1" + strings.Repeat(")", 100): "nested too deeply",
	} {
		_, err := query.Parse(expr)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%q) error = %v, want containing %q", expr, err, want)
		}
	}
}

func TestFilterShapes(t *testing.T) {
	s := snapshot(t)
	count := func(where any) int {
		f, err := query.CompileFilter(where)
		if err != nil {
			t.Fatal(err)
		}
		env := &query.Env{S: s, Now: now}
		c := 0
		for _, n := range s.Notes {
			env.Cur = n
			ok, err := f.Match(env)
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				c++
			}
		}
		return c
	}
	projects := map[string]any{"and": []any{`file.hasTag("project")`, `!file.inFolder("Templates")`}}
	if got := count(projects); got != 3 {
		t.Errorf("and: %d, want 3", got)
	}
	notDone := map[string]any{"and": []any{`file.hasTag("project")`, map[string]any{"not": []any{`status == "done"`, `file.inFolder("Templates")`}}}}
	if got := count(notDone); got != 2 {
		t.Errorf("not: %d, want 2 (none of the items true)", got)
	}
	if got := count([]any{`file.hasTag("daily")`}); got != 2 {
		t.Errorf("list as and: %d, want 2", got)
	}
	if _, err := query.CompileFilter(map[string]any{"xor": []any{"true"}}); err == nil {
		t.Error("unknown key accepted")
	}
}

func TestBudget(t *testing.T) {
	s := snapshot(t)
	n, err := query.Parse(`file.backlinks.map(file.backlinks.map(file.backlinks.map(file.backlinks.map(file.backlinks.map(file.backlinks.map(file.backlinks.map(file.backlinks.map(1))))))))`)
	if err != nil {
		t.Fatal(err)
	}
	env := &query.Env{S: s, Now: now, Cur: s.Note("Projects/Alpha.md")}
	if _, err := env.Eval(n); err == nil || !strings.Contains(err.Error(), "too expensive") {
		t.Errorf("want budget error, got %v", err)
	}
}

func FuzzParse(f *testing.F) {
	for _, seed := range []string{`file.hasTag("x") && status == "y"`, `[1,2].map(value*2)`, `/a\/b/i.matches("x")`, `date("2026-01-01") - "1d"`, `!(-x)`, `a["b"][0].c()`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		_, _ = query.Parse(src) // must not panic
	})
}
