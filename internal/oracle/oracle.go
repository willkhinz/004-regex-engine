// Package oracle implements an independent, deliberately simple AST-walking
// backtracking matcher. It shares only the parser with the production
// engine; compilation, VM design, and memoization are all exercised
// differentially against this implementation.
//
// Semantic conventions mirrored by both implementations (documented in
// README):
//   - leftmost-first (Perl) disambiguation
//   - loop break-on-empty keeps captures of the empty iteration
//   - positive lookaround keeps interior captures; negative discards them
//   - lookbehind tries depths shortest-first; captures come from the first
//     successful depth
//   - backreference to an unset group fails
//   - $ matches at end or just before a final newline; \z strictly at end
//   - case-insensitive comparison uses Unicode simple fold orbits
package oracle

import (
	"oxregex/internal/syntax"
	"oxregex/internal/uni"
)

type cont func(endPos int32) bool

const unset = int32(-1)

type Oracle struct {
	ast      *syntax.Ast
	numSlots int
}

func New(ast *syntax.Ast) *Oracle {
	return &Oracle{ast: ast, numSlots: 2*ast.NumGroups + 2}
}

type ostate struct {
	o     *Oracle
	runes []rune
	n     int
	slots []int32
}

// Find returns rune-index spans of the leftmost-first match, or nil.
func (o *Oracle) Find(runes []rune) []int32 {
	st := &ostate{o: o, runes: runes, n: len(runes), slots: make([]int32, o.numSlots)}
	for s := int32(0); s <= int32(len(runes)); s++ {
		for i := range st.slots {
			st.slots[i] = -1
		}
		end := int32(-1)
		if st.match(o.ast.Root, s, func(e int32) bool { end = e; return true }) {
			out := make([]int32, 2*(o.ast.NumGroups+1))
			out[0], out[1] = s, end
			for g := 1; g <= o.ast.NumGroups; g++ {
				out[2*g] = st.slots[2*g]
				out[2*g+1] = st.slots[2*g+1]
			}
			return out
		}
	}
	return nil
}

// FindAll mirrors non-overlapping scan with empty-match advance-by-one.
func (o *Oracle) FindAll(runes []rune, limit int) [][]int32 {
	var out [][]int32
	st := &ostate{o: o, runes: runes, n: len(runes), slots: make([]int32, o.numSlots)}
	s := int32(0)
	for limit <= 0 || len(out) < limit {
		if s > int32(st.n) {
			break
		}
		for i := range st.slots {
			st.slots[i] = -1
		}
		end := int32(-1)
		if st.match(o.ast.Root, s, func(e int32) bool { end = e; return true }) {
			sp := make([]int32, 2*(o.ast.NumGroups+1))
			sp[0], sp[1] = s, end
			for g := 1; g <= o.ast.NumGroups; g++ {
				sp[2*g] = st.slots[2*g]
				sp[2*g+1] = st.slots[2*g+1]
			}
			out = append(out, sp)
			if end == s {
				s++
			} else {
				s = end
			}
			continue
		}
		s++
	}
	return out
}

func (st *ostate) runeAt(pos int32) (rune, bool) {
	if pos >= 0 && int(pos) < st.n {
		return st.runes[pos], true
	}
	return 0, false
}

func (st *ostate) match(n syntax.Node, pos int32, k cont) bool {
	switch t := n.(type) {
	case *syntax.Empty:
		return k(pos)

	case *syntax.Lit:
		r, ok := st.runeAt(pos)
		if !ok {
			return false
		}
		if r != t.R && !(t.CI && uni.EqualCI(r, t.R)) {
			return false
		}
		return k(pos + 1)

	case *syntax.Class:
		r, ok := st.runeAt(pos)
		if !ok || !t.Matches(r) {
			return false
		}
		return k(pos + 1)

	case *syntax.Any:
		r, ok := st.runeAt(pos)
		if !ok {
			return false
		}
		if !t.DotAll && r == '\n' {
			return false
		}
		return k(pos + 1)

	case *syntax.Concat:
		seq := t.Subs
		var step func(i int, p int32) bool
		step = func(i int, p int32) bool {
			if i == len(seq) {
				return k(p)
			}
			return st.match(seq[i], p, func(np int32) bool { return step(i+1, np) })
		}
		return step(0, pos)

	case *syntax.Alternate:
		for _, s := range t.Subs {
			if st.match(s, pos, k) {
				return true
			}
		}
		return false

	case *syntax.Group:
		if t.Idx < 0 {
			return st.match(t.Sub, pos, k)
		}
		g := int32(t.Idx)
		savedS, savedE := st.slots[2*g], st.slots[2*g+1]
		ok := st.match(t.Sub, pos, func(q int32) bool {
			os, oe := st.slots[2*g], st.slots[2*g+1]
			st.slots[2*g], st.slots[2*g+1] = pos, q
			if k(q) {
				return true
			}
			st.slots[2*g], st.slots[2*g+1] = os, oe
			return false
		})
		if !ok {
			st.slots[2*g], st.slots[2*g+1] = savedS, savedE
		}
		return ok

	case *syntax.Atomic:
		end := int32(-1)
		st.match(t.Sub, pos, func(q int32) bool { end = q; return true })
		if end < 0 {
			return false
		}
		return k(end)

	case *syntax.Repeat:
		return st.repeat(t, pos, k)

	case *syntax.Look:
		saved := append([]int32(nil), st.slots...)
		if t.Dir == syntax.Behind {
			found := false
			for d := int32(0); d <= pos; d++ {
				start := pos - d
				matched := st.match(t.Sub, start, func(q int32) bool { return q == pos })
				if matched {
					found = true
					break
				}
			}
			if t.Neg {
				if found {
					copy(st.slots, saved)
					return false
				}
				return k(pos)
			}
			if !found {
				return false
			}
			return k(pos)
		}
		matched := st.match(t.Sub, pos, func(int32) bool { return true })
		if t.Neg {
			if matched {
				copy(st.slots, saved)
				return false
			}
			return k(pos)
		}
		if !matched {
			return false
		}
		return k(pos)

	case *syntax.Backref:
		g := int32(t.Idx)
		s, e := st.slots[2*g], st.slots[2*g+1]
		if s < 0 || e < 0 {
			return false
		}
		ln := int(e - s)
		if int(pos)+ln > st.n {
			return false
		}
		for i := 0; i < ln; i++ {
			a, b := st.runes[int(s)+i], st.runes[int(pos)+i]
			if a != b && !(t.CI && uni.EqualCI(a, b)) {
				return false
			}
		}
		return k(pos + int32(ln))

	case *syntax.Anchor:
		return st.anchor(t, pos) && k(pos)

	case *syntax.Grapheme:
		w, ok := st.graphemeWidth(pos)
		if !ok {
			return false
		}
		return k(pos + w)

	case *syntax.NewlineSeq:
		r, ok := st.runeAt(pos)
		if !ok {
			return false
		}
		if r == '\r' {
			if r2, ok2 := st.runeAt(pos + 1); ok2 && r2 == '\n' {
				return k(pos + 2)
			}
			return k(pos + 1)
		}
		if r == '\n' || r == '\v' || r == '\f' || r == 0x85 || r == 0x2028 || r == 0x2029 {
			return k(pos + 1)
		}
		return false

	case *syntax.Cond:
		var yes bool
		if t.CondLook != nil {
			lk := t.CondLook
			saved := append([]int32(nil), st.slots...)
			if lk.Dir == syntax.Behind {
				for d := int32(0); d <= pos; d++ {
					if st.match(lk.Sub, pos-d, func(q int32) bool { return q == pos }) {
						yes = true
						break
					}
				}
			} else {
				yes = st.match(lk.Sub, pos, func(int32) bool { return true })
			}
			if yes == lk.Neg {
				copy(st.slots, saved)
			}
		} else {
			yes = st.slots[2*t.Num] >= 0
		}
		if yes {
			return st.match(t.Yes, pos, k)
		}
		return st.match(t.No, pos, k)
	}
	panic("unhandled node")
}

func (st *ostate) anchor(t *syntax.Anchor, pos int32) bool {
	atEnd := int(pos) >= st.n
	switch t.Kind {
	case syntax.Bol:
		if pos == 0 {
			return true
		}
		if t.Multiline {
			return st.runes[pos-1] == '\n'
		}
		return false
	case syntax.Eol:
		if atEnd {
			return true
		}
		if t.Multiline {
			return st.runes[pos] == '\n'
		}
		if st.runes[pos] == '\n' && int(pos)+1 == st.n {
			return true
		}
		return false
	case syntax.Bot:
		return pos == 0
	case syntax.Eot:
		return atEnd
	case syntax.EotNL:
		return atEnd
	case syntax.WordB, syntax.NotWordB:
		havePrev := pos > 0
		haveNext := int(pos) < st.n
		var pw, nw bool
		if havePrev {
			pw = isWord(st.runes[pos-1])
		}
		if haveNext {
			nw = isWord(st.runes[pos])
		}
		boundary := havePrev != haveNext && pw != nw
		if t.Kind == syntax.WordB {
			return boundary
		}
		return !boundary
	}
	return false
}

func isWord(r rune) bool {
	return r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func (st *ostate) graphemeWidth(pos int32) (int32, bool) {
	if int(pos) >= st.n {
		return 0, false
	}
	r := st.runes[pos]
	if r == '\r' {
		if int(pos)+1 < st.n && st.runes[pos+1] == '\n' {
			return 2, true
		}
		return 1, true
	}
	w := int32(1)
	for int(pos+w) < st.n && uni.PropM(st.runes[pos+w]) {
		w++
	}
	return w, true
}

// repeat mirrors the compiler's lowering: min sequential copies, then
// either a guarded unbounded loop or a right-nested bounded chain.
func (st *ostate) repeat(t *syntax.Repeat, pos int32, k cont) bool {
	// mandatory copies
	p := pos
	for i := 0; i < t.Min; i++ {
		next := int32(-1)
		if !st.match(t.Sub, p, func(q int32) bool { next = q; return true }) {
			return false
		}
		p = next
	}

	rem := t.Max - t.Min
	if t.Max == -1 {
		// guarded star loop
		var star func(p int32) bool
		star = func(p int32) bool {
			bodyAttempt := func() bool {
				return st.match(t.Sub, p, func(q int32) bool {
					if q == p {
						return k(q) // break-on-empty keeps captures
					}
					return star(q)
				})
			}
			if t.Lazy {
				if k(p) {
					return true
				}
				return bodyAttempt()
			}
			if bodyAttempt() {
				return true
			}
			return k(p)
		}
		return star(p)
	}

	if rem <= 0 {
		return k(p)
	}
	var opt func(remaining int, p int32) bool
	opt = func(remaining int, p int32) bool {
		if remaining == 0 {
			return k(p)
		}
		bodyThenMore := func() bool {
			return st.match(t.Sub, p, func(q int32) bool { return opt(remaining-1, q) })
		}
		if t.Lazy {
			if k(p) {
				return true
			}
			return bodyThenMore()
		}
		if bodyThenMore() {
			return true
		}
		return k(p)
	}
	return opt(rem, p)
}
