package vault

import (
	"testing"
	"time"
)

var timeZero time.Time

func TestRelPath(t *testing.T) {
	cases := []struct{ dir, target, want string }{
		{"", "Home.md", "Home.md"},
		{"Projects", "Home.md", "../Home.md"},
		{"Archive/Old", "Home.md", "../../Home.md"},
		{"Projects", "Projects/Alpha.md", "Alpha.md"},
		{"Projects/Sub", "Projects/Alpha.md", "../Alpha.md"},
		{"", "Projects/Alpha.md", "Projects/Alpha.md"},
	}
	for _, c := range cases {
		if got := relPath(c.dir, c.target); got != c.want {
			t.Errorf("relPath(%q, %q) = %q, want %q", c.dir, c.target, got, c.want)
		}
	}
}

func TestScanLinks(t *testing.T) {
	content := "---\nup: \"[[Home]]\"\n---\n[[ A#h|x ]] `[[Code]]` [t](<B c.md#s>) [u](C%20d.md) [w](https://x.org)\n```\n[[Fenced]]\n```\n![[E]]\n"
	var got []string
	for _, sp := range scanLinks(content) {
		got = append(got, content[sp.start:sp.end]+"="+sp.target)
	}
	want := []string{"Home=Home", "A=A", "B c.md=B c.md", "C%20d.md=C d.md", "E=E"}
	if len(got) != len(want) {
		t.Fatalf("spans = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("span %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestPlanMoveAmbiguousName(t *testing.T) {
	a := parseNote("A/Note.md", "A/Note.md", []byte("x"), 1, timeZero, timeZero)
	b := parseNote("B/Other.md", "B/Other.md", []byte("x"), 1, timeZero, timeZero)
	src := parseNote("Src.md", "Src.md", []byte("[[Note]] and [[Other]]\n"), 1, timeZero, timeZero)
	opts := &Options{}
	s := newSnapshot([]*Note{a, b, src}, opts, nil)
	// Renaming Other to Note makes the bare name ambiguous: the link to the
	// renamed note gets its path, the other one keeps resolving as before.
	plan := s.PlanMove("B/Other.md", "B/Note.md")
	got := plan["Src.md"]
	if got != "[[Note]] and [[B/Note]]\n" {
		t.Errorf("plan = %q", got)
	}
	opts.LinkFormat = "absolute"
	if got := s.PlanMove("B/Other.md", "C/Third.md")["Src.md"]; got != "[[Note]] and [[C/Third]]\n" {
		t.Errorf("absolute plan = %q", got)
	}
}
