package syntax

import (
	"testing"
)

func mustParse(t *testing.T, pat string) *Ast {
	t.Helper()
	a, err := Parse(pat)
	if err != nil {
		t.Fatalf("Parse(%q) error: %v", pat, err)
	}
	return a
}

func TestBasics(t *testing.T) {
	cases := []string{
		`abc`, `a|b|c`, `a*b+c?`, `a{2,4}`, `a{2}`, `a{2,}`, `a{,3}`,
		`(a(b(c)))`, `(?:ab)+`, `(?i)abc`, `(?i:abc)d`, `(?s).`, `(?m)^x$`,
		`[abc]`, `[^abc]`, `[a-z0-9_]`, `[]]`, `[a-]`, `[\d\w\s]`,
		`[[:alpha:][:digit:]]`, `[^\x00-\x1f]`,
		`\d+`, `\w*\S`, `\bfoo\b`, `\A\z`, `^$`, `\B`,
		`(?P<name>a)(?<other>b)(?='c'c)`, `(?P<n>x)\k<n>\k'n'`,
		`(a)\1\g{1}`,
		`(?>a+)b`, `a*+b`, `a++`, `(?:a|b)*+`,
		`(?=foo)bar`, `(?!foo)bar`, `(?<=foo)bar`, `(?<!foo)bar`,
		`\p{L}\p{Greek}\P{Nd}`, `\pN`,
		`\x41\x{1F600}\u00e9`, `\Qa+b*c\E!`, `\n\t\r\f\v\e\a\0`,
		`\o{101}`,
		`(a)(?(1)a|b)`, `(?<x>y)(?(x)a|b)`, `(?<x>y)(?('x')a)`,
		`(a)(?(?=a)b|c)`, `(a)(?(?<=a)b|c)`,
		`(?U)a+`, `a+?`,
		`é中😀`, `[\x{4e00}-\x{9fff}]`,
		`a#comment` , // x off: literal '#'
	}
	for _, c := range cases {
		mustParse(t, c)
	}
}

func TestErrors(t *testing.T) {
	bad := []string{
		`(`, `)`, `a)`, `[abc`, `a**`, `*a`, `+a`, `?a`,
		`\1`, `\k<x>`, `(?P<n>a)(?P<n>b)`, `\x{110000}`, `(?y)a`,
		`[z-a]`, `(?(1)a`, `\Qabc`, `(?(*)`,
	}
	for _, c := range bad {
		if _, err := Parse(c); err == nil {
			t.Errorf("Parse(%q): expected error", c)
		}
	}
}

func TestGroupNumbering(t *testing.T) {
	a := mustParse(t, `(a)(?P<b>b)(?:c)(?<d>d)`)
	if a.NumGroups != 3 {
		t.Fatalf("NumGroups=%d want 3", a.NumGroups)
	}
	if a.Names["b"] != 2 || a.Names["d"] != 3 {
		t.Fatalf("names: %v", a.Names)
	}
}

func TestFlagScoping(t *testing.T) {
	// (?i:ab)c — the 'c' must NOT be case-insensitive.
	a := mustParse(t, `(?i:ab)c`)
	cat := a.Root.(*Concat)
	lit := cat.Subs[1].(*Lit)
	if lit.CI {
		t.Fatalf("flag leaked out of scoped group")
	}
	// (?i)a(?-i)b — bare flag groups yield Empty atoms
	a = mustParse(t, `(?i)a(?-i)b`)
	cat = a.Root.(*Concat)
	if !cat.Subs[1].(*Lit).CI || cat.Subs[3].(*Lit).CI {
		t.Fatalf("negated flag handling wrong")
	}
	// flags inside group don't leak: (a(?i)b)c
	a = mustParse(t, `(a(?i)b)c`)
	cat = a.Root.(*Concat)
	if cat.Subs[1].(*Lit).CI {
		t.Fatalf("inner flag leaked to outer scope")
	}
}

func TestUTF8Literals(t *testing.T) {
	a := mustParse(t, "héllo中")
	cat := a.Root.(*Concat)
	if len(cat.Subs) != 6 {
		t.Fatalf("want 6 runes, got %d", len(cat.Subs))
	}
	if cat.Subs[1].(*Lit).R != 'é' || cat.Subs[5].(*Lit).R != '中' {
		t.Fatalf("bad rune decode")
	}
}
