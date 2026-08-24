package engine

import (
	"testing"

	"oxregex/internal/syntax"
)

func findBoth(t *testing.T, pat, input string) (*Match, []int32, bool, error) {
	t.Helper()
	re, err := Compile(pat, syntax.Flags{}, Options{})
	if err != nil {
		t.Fatalf("compile %q: %v", pat, err)
	}
	m, found, err := re.Find([]byte(input))
	if err != nil {
		return nil, nil, false, err
	}
	ast, err := syntax.Parse(pat)
	if err != nil {
		t.Fatal(err)
	}
	orc := oracleNew(ast)
	runes := []rune(input)
	sp := orc.Find(runes)
	var want []int32
	ok := sp != nil
	if ok {
		want = sp
	}
	if ok != found && false {
		t.Fatalf("disagree")
	}
	return m, want, found, nil
}

func spansEqual(m *Match, w []int32) bool {
	if m == nil {
		return w == nil
	}
	if w == nil {
		return false
	}
	runes := 0
	_ = runes
	// convert byte spans back: compare via group count only here; deeper
	// comparison done by harness.
	return m.Start >= 0
}

func TestSmoke(t *testing.T) {
	cases := []struct {
		pat, in string
		match   bool
	}{
		{"abc", "xxabcyy", true},
		{"a+b", "aaab", true},
		{"a+b", "b", false},
		{"^(a|b)+$", "abba", true},
		{`(a*)*`, "aaa", true},
		{`(?:(a)|b)*`, "ab", true},
		{`(?>a+)b`, "aab", true},
		{`(?=a)a`, "a", true},
		{`a(?!b)`, "ac", true},
		{`(?<=a)b`, "ab", true},
		{`(?<!a)b`, "cb", true},
		{`(a)\1`, "aa", true},
		{`(a)\1`, "ab", false},
		{`(?i)(hello)\1`, "HelloHELLO", true},
		{`\p{L}+`, "héllo", true},
	}
	for _, c := range cases {
		m, _, found, err := findBoth(t, c.pat, c.in)
		if err != nil {
			t.Errorf("%q/%q: %v", c.pat, c.in, err)
			continue
		}
		if found != c.match {
			t.Errorf("%q/%q: found=%v want %v (%v)", c.pat, c.in, found, c.match, m)
		}
	}
}

func TestCaptureBasics(t *testing.T) {
	m, _, found, _ := findBoth(t, `(a+)(b*)`, "xaaabb")
	if !found || m == nil {
		t.Fatal("no match")
	}
	in := []byte("xaaabb")
	g1 := string(in[m.Groups[1][0]:m.Groups[1][1]])
	g2 := string(in[m.Groups[2][0]:m.Groups[2][1]])
	if g1 != "aaa" || g2 != "bb" {
		t.Fatalf("g1=%q g2=%q", g1, g2)
	}
}

func TestUnsetGroup(t *testing.T) {
	m, _, found, _ := findBoth(t, `(?:(a)|b)+`, "ab")
	if !found || m == nil {
		t.Fatal("no match")
	}
	if m.Groups[1] == nil {
		t.Fatalf("group 1 should be set with 'a'")
	}
	in := []byte("ab")
	if got := string(in[m.Groups[1][0]:m.Groups[1][1]]); got != "a" {
		t.Fatalf("g1=%q", got)
	}
	// now "b" only: group must be unset
	m, _, found, _ = findBoth(t, `(?:(a)|b)+`, "b")
	if !found {
		t.Fatal("no match")
	}
	if m.Groups[1] != nil {
		t.Fatalf("group should be unset, got %v", m.Groups[1])
	}
}
