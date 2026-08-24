// Package prog holds the compiled instruction representation and the
// static classification used to route patterns to engine tiers.
package prog

import (
	"fmt"

	"oxregex/internal/syntax"
	"oxregex/internal/uni"
)

type Op uint8

const (
	OChar Op = iota // literal rune (R, CI)
	OClass          // character class (ClassIdx)
	OAny            // dot (DotAll)
	OSave           // slots[X1] = pos
	OJmp            // pc = X1
	OSplit          // try X1 first, then X2
	OMatch
	OFail         // explicit failure (loop guard violation)
	OLoopGuard    // require pos > slots[X1]
	OAssert       // anchor; A = AnchorKind
	ORef          // backref group X1, CI
	OLook         // lookaround sub-program LookIdx; B=dir, Neg
	OAtomicBegin  // X1 = matching OAtomicEnd pc
	OAtomicEnd    // X1 = matching OAtomicBegin pc
	OCondG        // if slots[2*X1] >= 0 goto X2 else X3
	OCondLook     // evaluate look LookIdx/Neg; goto X2 if satisfied else X3
	OGrapheme     // simplified grapheme cluster
	ONewlineSeq   // \R
)

type Inst struct {
	Op      Op
	X1, X2  int32
	X3      int32
	R       rune
	CI      bool
	DotAll  bool
	A       syntax.AnchorKind
	Multi   bool
	Neg     bool
	Behind  bool
	LookIdx int32
	ClassIx int32
}

type Prog struct {
	ID        int32
	Insts     []Inst
	NumSlots  int   // capture slots 0..2*ng+1 plus loop-guard slots
	NumGroups int
	Names     map[string]int
	ClassTab  []ClassMatcher
	LookProgs []*Prog // sub-programs for lookarounds (forward matching)
	MemoAt    []bool  // pc is a memoization point
	RefGroups []int   // sorted capture groups referenced anywhere
	HasRefs   bool
	Tier      Tier
	FirstByte [256]bool // conservative first-byte filter; UseFilter=false disables
	UseFilter bool
	MinRunes  int
	Anchored  bool // begins with ^ (non-multiline) or \A
}

type Tier uint8

const (
	TierRegular Tier = iota // pure regular, no lookaround/atomic/backref/cond
	TierExtReg              // regular language w/ lookaround/atomic: memoized BT, O(m*n)
	TierBackref             // non-regular: memoized BT keyed on ref values, capped
)

func (t Tier) String() string {
	switch t {
	case TierRegular:
		return "regular"
	case TierExtReg:
		return "extended-regular"
	default:
		return "backreference"
	}
}

// ClassMatcher evaluates membership for a compiled class.
type ClassMatcher struct {
	Ranges [][2]rune
	Props  []*uni.Prop
	Negate bool
	CI     bool
}

func (c *ClassMatcher) Matches(r rune) bool {
	in := c.rawIn(r)
	if in == c.Negate {
		if !c.CI {
			return false
		}
		orbit := uni.FoldOrbit(r)
		for _, f := range orbit {
			if f != r && c.rawIn(f) != c.Negate {
				return true
			}
		}
		return false
	}
	if !c.CI {
		return true
	}
	for _, f := range uni.FoldOrbit(r) {
		if f != r && c.rawIn(f) != c.Negate {
			return true
		}
	}
	return false
}

func (c *ClassMatcher) rawIn(r rune) bool {
	for _, rg := range c.Ranges {
		if r >= rg[0] && r <= rg[1] {
			return true
		}
	}
	for _, p := range c.Props {
		if p.Fn(r) {
			return true
		}
	}
	return false
}

// Features is the result of the static classification walk.
type Features struct {
	HasBackref  bool
	HasCondPart bool // participation condition (?(1)... )
	HasLook     bool
	HasAtomic   bool // atomic groups or possessive quantifiers
	RefGroups   []int
	MaxExpand   int // worst-case {n,m} expansion count
}

var ErrTooLarge = fmt.Errorf("pattern expands beyond maximum program size")

// Classify statically inspects the AST.
func Classify(root syntax.Node) *Features {
	f := &Features{}
	refs := map[int]bool{}
	var walk func(n syntax.Node)
	walk = func(n syntax.Node) {
		switch t := n.(type) {
		case *syntax.Concat:
			for _, s := range t.Subs {
				walk(s)
			}
		case *syntax.Alternate:
			for _, s := range t.Subs {
				walk(s)
			}
		case *syntax.Repeat:
			f.MaxExpand += expandCost(t)
			walk(t.Sub)
			if t.Possessive {
				f.HasAtomic = true
			}
		case *syntax.Group:
			walk(t.Sub)
		case *syntax.Atomic:
			f.HasAtomic = true
			walk(t.Sub)
		case *syntax.Look:
			f.HasLook = true
			walk(t.Sub)
		case *syntax.Backref:
			f.HasBackref = true
			refs[t.Idx] = true
		case *syntax.Cond:
			if t.CondLook != nil {
				f.HasLook = true
				walk(t.CondLook.Sub)
			} else {
				f.HasCondPart = true
				refs[t.Num] = true
			}
			walk(t.Yes)
			walk(t.No)
		}
	}
	walk(root)
	for g := range refs {
		f.RefGroups = append(f.RefGroups, g)
	}
	sortInts(f.RefGroups)
	return f
}

func expandCost(r *syntax.Repeat) int {
	max := r.Max
	if max < 0 {
		max = 2
	}
	n := max - r.Min
	if n < 0 {
		n = 0
	}
	// rough: cost of body counted by caller recursion; add branching factor
	cost := 1 + n
	if rc, ok := r.Sub.(*syntax.Repeat); ok {
		cost += expandCost(rc)
	}
	return cost
}

func sortInts(a []int) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// DecideTier maps features to an execution tier.
func DecideTier(f *Features) Tier {
	switch {
	case f.HasBackref || f.HasCondPart:
		return TierBackref
	case f.HasLook || f.HasAtomic:
		return TierExtReg
	default:
		return TierRegular
	}
}
