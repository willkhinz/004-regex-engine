package engine

import (
	"oxregex/internal/prog"
	"oxregex/internal/uni"
)

var markPropShared = func() *uni.Prop {
	pr, err := uni.PropByName("M")
	if err != nil {
		panic("unicode M category missing")
	}
	return pr
}()

// pikeVM simulates the pattern's NFA with a priority-ordered thread list,
// yielding Perl leftmost-first semantics. In POSIX mode it keeps the best
// capture assignment per NFA state (longest-earlier-group preference) and
// collects the leftmost-longest overall match.
//
// Programs routed here are TierRegular: no backrefs, looks, atomics, or
// participation conditionals; \X and \R are desugared at compile time, so
// every instruction consumes at most one rune.
type pikeVM struct {
	prog  *prog.Prog
	posix bool
}

func newPikeVM(p *prog.Prog, posix bool) *pikeVM {
	return &pikeVM{prog: p, posix: posix}
}

type thread struct {
	pc   int32
	caps []int32
}

type cand struct {
	start, end int32
	caps       []int32
}

// posixBetter reports whether caps a dominates b under the POSIX rule that
// earlier subexpressions prefer longer spans.
func posixBetter(a, b []int32) bool {
	for i := 0; i+1 < len(a); i += 2 {
		as, ae := a[i], a[i+1]
		bs, be := b[i], b[i+1]
		if as < 0 && bs >= 0 {
			return false
		}
		if bs < 0 && as >= 0 {
			return true
		}
		if la, lb := ae-as, be-bs; la != lb {
			return la > lb
		}
		if as != bs {
			return as < bs
		}
	}
	return false
}

type scanState struct {
	vm      *pikeVM
	runes   []rune
	n       int
	visited []bool
	kept    [][]int32 // per-pc best caps seen this position (posix merge)
	best    *cand
}

func (s *scanState) assertOK(in *prog.Inst, pos int32) bool {
	atEnd := int(pos) >= s.n
	mk := in.A
	switch mk {
	case 0: // Bol
		if pos == 0 {
			return true
		}
		if in.Multi {
			return s.runes[pos-1] == '\n'
		}
		return false
	case 1: // Eol ($)
		if atEnd {
			return true
		}
		if in.Multi {
			return s.runes[pos] == '\n'
		}
		return s.runes[pos] == '\n' && int(pos)+1 == s.n
	case 2: // Bot \A
		return pos == 0
	case 3: // Eot \z
		return atEnd
	case 4: // EotNL \Z
		return atEnd || (s.runes[pos] == '\n' && int(pos)+1 == s.n)
	case 5, 6: // \b \B
		havePrev := pos > 0
		haveNext := int(pos) < s.n
		var pw, nw bool
		if havePrev {
			pw = isWordRune(s.runes[pos-1])
		}
		if haveNext {
			nw = isWordRune(s.runes[pos])
		}
		boundary := havePrev != haveNext && pw != nw
		if mk == 5 {
			return boundary
		}
		return !boundary
	}
	return false
}

// expand epsilon-closes the given threads at position pos, returning the
// priority-ordered list of consuming/match states.
func (s *scanState) expand(list []thread, pos int32) []thread {
	p := s.vm.prog
	insts := p.Insts
	out := make([]thread, 0, len(list))
	for i := range s.visited {
		s.visited[i] = false
	}
	if s.vm.posix {
		for i := range s.kept {
			s.kept[i] = nil
		}
	}
	stack := make([]thread, len(list))
	for i, t := range list {
		stack[len(list)-1-i] = t
	}
	for len(stack) > 0 {
		t := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		pc := t.pc
		if pc < 0 || int(pc) >= len(insts) {
			continue
		}
		if s.visited[pc] {
			// POSIX one-shot merge: record improved caps for later
			// comparisons but do not re-explore (documented approximation).
			if s.vm.posix && posixBetter(t.caps, s.kept[pc]) {
				s.kept[pc] = t.caps
			}
			continue
		}
		s.visited[pc] = true
		if s.vm.posix {
			cc := append([]int32(nil), t.caps...)
			s.kept[pc] = cc
		}
		in := &insts[pc]
		switch in.Op {
		case prog.OSave:
			nc := append([]int32(nil), t.caps...)
			nc[in.X1] = pos
			stack = append(stack, thread{t.pc + 1, nc})
		case prog.OJmp:
			stack = append(stack, thread{in.X1, t.caps})
		case prog.OSplit:
			stack = append(stack, thread{in.X2, t.caps})
			stack = append(stack, thread{in.X1, t.caps})
		case prog.OAssert:
			if s.assertOK(in, pos) {
				stack = append(stack, thread{t.pc + 1, t.caps})
			}
		case prog.OMatch:
			if !s.vm.posix {
				if s.best == nil {
					cc := cand{start: t.caps[0], end: pos, caps: t.caps}
					s.best = &cc
					return out
				}
			} else {
				c := cand{start: t.caps[0], end: pos, caps: t.caps}
				if s.best == nil || c.end > s.best.end ||
					(c.end == s.best.end && (c.start < s.best.start ||
						(c.start == s.best.start && posixBetter(c.caps, s.best.caps)))) {
					cc := c
					s.best = &cc
				}
			}
		default:
			out = append(out, t)
		}
	}
	return out
}

// scan runs the simulation over runes, spawning unanchored starts from
// minStart onward.

func (vm *pikeVM) scan(runes []rune, minStart int32) *cand {
	p := vm.prog
	s := &scanState{
		vm:      vm,
		runes:   runes,
		n:       len(runes),
		visited: make([]bool, len(p.Insts)),
		kept:    make([][]int32, len(p.Insts)),
	}
	n := int32(len(runes))
	var clist []thread

	freshCaps := func() []int32 {
		c := make([]int32, 2*(p.NumGroups+1))
		for i := range c {
			c[i] = -1
		}
		return c
	}

	for pos := int32(0); ; pos++ {
		if vm.posix || s.best == nil {
			if pos >= minStart {
				clist = append(clist, thread{pc: 0, caps: freshCaps()})
			}
		}
		clist = s.expand(clist, pos)
		if vm.posix && s.best != nil && s.best.end >= n {
			break
		}
		if !vm.posix && s.best != nil {
			break
		}
		if pos >= n {
			break
		}
		insts := p.Insts
		next := clist[:0:0]
		for _, t := range clist {
			in := &insts[t.pc]
			ok := false
			r := runes[pos]
			switch in.Op {
			case prog.OChar:
				ok = r == in.R || (in.CI && uni.EqualCI(r, in.R))
			case prog.OClass:
				ok = p.ClassTab[in.ClassIx].Matches(r)
			case prog.OAny:
				ok = in.DotAll || r != '\n'
			default:
				panic("unexpected opcode in pike step")
			}
			if ok {
				next = append(next, thread{t.pc + 1, t.caps})
			}
		}
		clist = next
	}
	return s.best
}

func (vm *pikeVM) find(runes []rune) *runeSpans {
	c := vm.scan(runes, 0)
	if c == nil {
		return nil
	}
	rs := &runeSpans{s: c.start, e: c.end, groups: make([]int32, 2*(vm.prog.NumGroups+1))}
	copy(rs.groups, c.caps)
	return rs
}

func (vm *pikeVM) findAll(runes []rune, limit int) []*runeSpans {
	var out []*runeSpans
	minStart := int32(0)
	for limit <= 0 || len(out) < limit {
		c := vm.scan(runes, minStart)
		if c == nil {
			break
		}
		rs := &runeSpans{s: c.start, e: c.end, groups: make([]int32, 2*(vm.prog.NumGroups+1))}
		copy(rs.groups, c.caps)
		out = append(out, rs)
		if c.end == c.start {
			minStart = c.end + 1
		} else {
			minStart = c.end
		}
		if minStart > int32(len(runes)) {
			break
		}
	}
	return out
}
