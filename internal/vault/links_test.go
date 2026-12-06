package vault

import (
	"testing"
	"time"
)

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

func TestPlanMoveLinkFormats(t *testing.T) {
	cases := []struct {
		name     string // what is tested and the behaviour we expect
		format   string // .obsidian/app.json newLinkFormat
		from, to string
		want     string // new content of Src/Src.md
	}{
		{"shortest: a rename that makes the name ambiguous gets the path, the other link keeps resolving as before",
			"", "B/Other.md", "B/Note.md", "[[Note]] and [[B/Note]] and [[../A/Note]]\n"},
		{"shortest: a unique new name stays a bare name",
			"shortest", "B/Other.md", "C/Third.md", "[[Note]] and [[Third]] and [[../A/Note]]\n"},
		{"absolute: the full path without .md is written",
			"absolute", "B/Other.md", "C/Third.md", "[[Note]] and [[C/Third]] and [[../A/Note]]\n"},
		{"relative: the path relative to the linking note is written",
			"relative", "B/Other.md", "C/Third.md", "[[Note]] and [[../C/Third]] and [[../A/Note]]\n"},
		{"relative: a relative wikilink to the moved note is rewritten, as a bare name when that resolves in the same folder",
			"relative", "A/Note.md", "Src/Note.md", "[[Note]] and [[Other]] and [[Note]]\n"},
		{"links that still resolve to the same note are not touched, so the note is not written",
			"relative", "B/Other.md", "Src/Other.md", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var zero time.Time
			a := parseNote("A/Note.md", "A/Note.md", []byte("x"), 1, zero, zero)
			b := parseNote("B/Other.md", "B/Other.md", []byte("x"), 1, zero, zero)
			src := parseNote("Src/Src.md", "Src/Src.md", []byte("[[Note]] and [[Other]] and [[../A/Note]]\n"), 1, zero, zero)
			s := newSnapshot([]*Note{a, b, src}, &Options{LinkFormat: c.format}, nil)
			if got := s.PlanMove(c.from, c.to)["Src/Src.md"]; got != c.want {
				t.Errorf("Src/Src.md = %q, want %q", got, c.want)
			}
		})
	}
}
