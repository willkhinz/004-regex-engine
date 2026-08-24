package syntax

import "oxregex/internal/uni"

// Node is a parsed regex AST node.
type Node interface{ node() }

type Empty struct{}

type Lit struct {
	R  rune
	CI bool
}

type Class struct {
	Ranges [][2]rune // inclusive ranges, sorted not guaranteed
	Negate bool
	Props  []*uni.Prop
	CI     bool
}

func (c *Class) Matches(r rune) bool {
	in := false
	for _, rg := range c.Ranges {
		if r >= rg[0] && r <= rg[1] {
			in = true
			break
		}
	}
	if !in {
		for _, p := range c.Props {
			if p.Fn(r) {
				in = true
				break
			}
		}
	}
	if in == c.Negate {
		return false
	}
	if !c.CI {
		return true
	}
	// Case-insensitive: accept if any fold-orbit member is in the class.
	for _, f := range uni.FoldOrbit(r) {
		if f == r {
			continue
		}
		for _, rg := range c.Ranges {
			if f >= rg[0] && f <= rg[1] {
				return true
			}
		}
		for _, p := range c.Props {
			if p.Fn(f) {
				return true
			}
		}
	}
	return false
}

type Any struct{ DotAll bool } // dot

type Concat struct{ Subs []Node }
type Alternate struct{ Subs []Node }

type Repeat struct {
	Sub       Node
	Min, Max  int // Max -1 = unbounded
	Lazy      bool
	Possessive bool
}

type Group struct {
	Idx  int    // capture index; -1 for non-capturing
	Name string // may be ""
	Sub  Node
}

type Atomic struct{ Sub Node }

type LookDir int

const (
	Ahead LookDir = iota
	Behind
)

type Look struct {
	Dir LookDir
	Neg bool
	Sub Node
}

type Backref struct {
	Idx  int
	Name string
	CI   bool
}

type AnchorKind int

const (
	Bol AnchorKind = iota // ^ (multiline-aware)
	Eol                    // $
	Bot                    // \A
	Eot                    // \z
	EotNL                  // \Z
	WordB                  // \b
	NotWordB               // \B
)

type Anchor struct {
	Kind      AnchorKind
	Multiline bool // meaningful for Bol/Eol; baked at parse time
}

type Grapheme struct{} // \X simplified grapheme cluster

type NewlineSeq struct{} // \R

// Cond is a conditional group (?(cond)yes|no).
// Num >= 0 means "group Num participated"; CondLook != nil means evaluate
// that zero-width look as the condition.
type Cond struct {
	Num      int // -1 if look-condition
	Name     string
	CondLook *Look
	Yes      Node
	No       Node // may be nil
}

func (*Empty) node()      {}
func (*Lit) node()        {}
func (*Class) node()      {}
func (*Any) node()        {}
func (*Concat) node()     {}
func (*Alternate) node()  {}
func (*Repeat) node()     {}
func (*Group) node()      {}
func (*Atomic) node()     {}
func (*Look) node()       {}
func (*Backref) node()    {}
func (*Anchor) node()     {}
func (*Grapheme) node()   {}
func (*NewlineSeq) node() {}
func (*Cond) node()       {}

// Ast is the root of a parsed pattern.
type Ast struct {
	Root     Node
	NumGroups int
	Names    map[string]int
	Flags    Flags // global flags seen anywhere (informational)
}

// Flags mirrors the inline flag set.
type Flags struct {
	I, M, S, X, U bool
}
