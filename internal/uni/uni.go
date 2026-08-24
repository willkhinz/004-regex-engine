// Package uni provides case folding and Unicode property class support.
//
// All property predicates are backed by the Go standard library tables
// (golang.org's Unicode data), which serves as our reference data source.
package uni

import (
	"fmt"
	"strings"
	"unicode"
)

// catByLower maps lowercase category codes ("lu", "nd", ...) to tables.
var catByLower = func() map[string]*unicode.RangeTable {
	m := map[string]*unicode.RangeTable{}
	for code, table := range map[string]*unicode.RangeTable{
		"L": unicode.L, "LC": unicode.LC, "Lu": unicode.Lu, "Ll": unicode.Ll,
		"Lt": unicode.Lt, "Lm": unicode.Lm, "Lo": unicode.Lo,
		"M": unicode.M, "Mn": unicode.Mn, "Mc": unicode.Mc, "Me": unicode.Me,
		"N": unicode.N, "Nd": unicode.Nd, "Nl": unicode.Nl, "No": unicode.No,
		"P": unicode.P, "Pc": unicode.Pc, "Pd": unicode.Pd, "Ps": unicode.Ps,
		"Pe": unicode.Pe, "Pi": unicode.Pi, "Pf": unicode.Pf, "Po": unicode.Po,
		"S": unicode.S, "Sm": unicode.Sm, "Sc": unicode.Sc, "Sk": unicode.Sk, "So": unicode.So,
		"Z": unicode.Z, "Zs": unicode.Zs, "Zl": unicode.Zl, "Zp": unicode.Zp,
		"C": unicode.C, "Cc": unicode.Cc, "Cf": unicode.Cf, "Cs": unicode.Cs,
		"Co": unicode.Co, "Cn": unicode.Cn,
	} {
		m[strings.ToLower(code)] = table
	}
	return m
}()

// scriptsByLower maps lowercase script names to their canonical form.
var scriptsByLower = func() map[string]string {
	m := make(map[string]string, len(unicode.Scripts))
	for name := range unicode.Scripts {
		m[strings.ToLower(name)] = name
	}
	return m
}()

// PropM reports whether r is a combining mark (\p{M}).
func PropM(r rune) bool { return unicode.Is(unicode.M, r) }

// FoldOrbit returns the simple-case-fold orbit of r, including r itself.
func FoldOrbit(r rune) []rune {
	orbit := []rune{r}
	f := unicode.SimpleFold(r)
	for f != r {
		orbit = append(orbit, f)
		f = unicode.SimpleFold(f)
	}
	return orbit
}

// EqualCI reports whether a and b are equal under Unicode simple case folding.
func EqualCI(a, b rune) bool {
	if a == b {
		return true
	}
	for f := unicode.SimpleFold(a); f != a; f = unicode.SimpleFold(f) {
		if f == b {
			return true
		}
	}
	return false
}

// Prop is a compiled Unicode property predicate.
type Prop struct {
	Name string
	Fn   func(rune) bool
}

var propAliases = map[string]string{
	// general category aliases
	"letter": "L", "lowercase_letter": "Ll", "uppercase_letter": "Lu",
	"titlecase_letter": "Lt", "modifier_letter": "Lm", "other_letter": "Lo",
	"cased_letter": "LC", "mark": "M", "nonspacing_mark": "Mn",
	"spacing_mark": "Mc", "enclosing_mark": "Me", "number": "N",
	"decimal_number": "Nd", "digit": "Nd", "letter_number": "Nl",
	"other_number": "No", "punctuation": "P", "connector_punctuation": "Pc",
	"dash_punctuation": "Pd", "open_punctuation": "Ps", "close_punctuation": "Pe",
	"initial_punctuation": "Pi", "final_punctuation": "Pf",
	"other_punctuation": "Po", "symbol": "S", "math_symbol": "Sm",
	"currency_symbol": "Sc", "modifier_symbol": "Sk", "other_symbol": "So",
	"separator": "Z", "space_separator": "Zs", "line_separator": "Zl",
	"paragraph_separator": "Zp", "other": "C", "control": "Cc",
	"format": "Cf", "surrogate": "Cs", "private_use": "Co",
	"unassigned": "Cn",
	// common script aliases handled by unicode.IsScript directly.
}

// PropByName resolves a \p{...} name (case-insensitive, spaces/_/-
// insensitive) to a predicate backed by the Go unicode tables.
func PropByName(name string) (*Prop, error) {
	key := normalizePropName(name)
	if alias, ok := propAliases[key]; ok {
		key = alias
	}
	switch key {
	case "any":
		return &Prop{Name: "Any", Fn: func(rune) bool { return true }}, nil
	case "ascii":
		return &Prop{Name: "ASCII", Fn: func(r rune) bool { return r <= 0x7F }}, nil
	case "assigned":
		return &Prop{Name: "Assigned", Fn: func(r rune) bool { return !unicode.In(r, unicode.Cn) }}, nil
	case "word":
		// Perl-ish "word" property used by some engines for \p{Word};
		// we define it as letter+mark+digit+connector punctuation.
		return &Prop{Name: "Word", Fn: func(r rune) bool {
			return unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.Pc)
		}}, nil
	}
	if t, ok := catByLower[key]; ok {
		return &Prop{Name: key, Fn: func(r rune) bool { return unicode.Is(t, r) }}, nil
	}
	if canon, ok := scriptsByLower[key]; ok {
		t := unicode.Scripts[canon]
		return &Prop{Name: canon, Fn: func(r rune) bool { return unicode.Is(t, r) }}, nil
	}
	return nil, fmt.Errorf("unknown unicode property %q", name)
}



func normalizePropName(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c == '_' || c == '-' {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		out = append(out, c)
	}
	return string(out)
}
