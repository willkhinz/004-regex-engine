package engine

import (
	"oxregex/internal/prog"
)

// pikeVM implements POSIX leftmost-longest matching for TierRegular
// programs via unordered NFA simulation. Overall-match selection uses the
// classic longest-end / earliest-start rule; capture assignment merges the
// best (longest-earlier-group) assignment per NFA state, the standard
// practical approximation of the POSIX submatch rule.
//
// Perl leftmost-first matching does NOT go through this VM: every tier uses
// the backtracking VM, whose exploration order is by construction the
// priority order, and whose memoization preserves the O(m*n) bound on the
// regular subset. See README.
type pikeVM struct {
	prog  *prog.Prog
	posix bool
}

func newPikeVM(p *prog.Prog, posix bool) *pikeVM {
	return &pikeVM{prog: p, posix: posix}
}

// posixBetter reports whether caps a dominates b under the POSIX rule
// that earlier subexpressions prefer longer spans.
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

type pset struct {
	alive []bool // per inst
	caps  [][]int32
	cnt   int
}

type cand struct {
	start, end int32
	caps       []int32
}

func (vm *pikeVM) assertOK(in *prog.Inst, runes []rune, n, pos int32) bool {
	atEnd := int(pos) >= int(n)
	switch in.A {
	case 0: // Bol
		if pos == 0 {
			return true
		}
		if in.Multi {
			return runes[pos-1] == '\n'
		}
		return false
	case 1: // Eol ($)
		if atEnd {
			return true
		}
		if in.Multi {
			return runes[pos] == '\n'
		}
		return runes[pos] == '\n' && int(pos)+1 == int(n)
	case 2: // Bot \A
		return pos == 0
	case 3: // Eot \z
		return atEnd
	case 4: // EotNL \Z
		return atEnd || (runes[pos] == '\n' && int(pos)+1 == int(n))
	default: // \b \B
		havePrev := pos > 0
		haveNext := int(pos) < int(n)
		var pw, nw bool
		if havePrev {
			pw = isWordRune(runes[pos-1])
		}
		if haveNext {
			nw = isWordRune(runes[pos])
		}
		boundary := havePrev != haveNext && pw != nw
		if in.A == 5 {
			return boundary
		}
		return !boundary
	}
}

// scan finds the leftmost-longest candidate whose match starts at or after
// minStart.
func (vm *pikeVM) scan(runes []rune, minStart int32) *cand {
	p := vm.prog
	insts := p.Insts
	n := int32(len(runes))
	var cur, nxt pset
	cur.alive = make([]bool, len(insts))
	nxt.alive = make([]bool, len(insts))
	cur.caps = make([][]int32, len(insts))
	nxt.caps = make([][]int32, len(insts))
	var best *cand

	freshCaps := func() []int32 {
		c := make([]int32, 2*(p.NumGroups+1))
		for i := range c {
			c[i] = -1
		}
		return c
	}

	addEps := func(ps *pset, pc int32, caps []int32, pos int32) {
		stack := []struct {
			pc   int32
			caps []int32
		}{{pc, caps}}
		for len(stack) > 0 {
			e := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			pc := e.pc
			if ps.alive[pc] {
				if vm.posix && posixBetter(e.caps, ps.caps[pc]) {
					ps.caps[pc] = e.caps
				}
				continue
			}
			ps.alive[pc] = true
			ps.cnt++
			if vm.posix {
				cc := append([]int32(nil), e.caps...)
				ps.caps[pc] = cc
			}
			in := &insts[pc]
			switch in.Op {
			case prog.OSave:
				nc := append([]int32(nil), e.caps...)
				nc[in.X1] = pos
				stack = append(stack, struct {
					pc   int32
					caps []int32
				}{pc + 1, nc})
			case prog.OJmp:
				stack = append(stack, struct {
					pc   int32
					caps []int32
				}{in.X1, e.caps})
			case prog.OSplit:
				stack = append(stack, struct {
					pc   int32
					caps []int32
				}{in.X1, e.caps})
				stack = append(stack, struct {
					pc   int32
					caps []int32
				}{in.X2, e.caps})
			case prog.OAssert:
				if vm.assertOK(in, runes, n, pos) {
					stack = append(stack, struct {
						pc   int32
						caps []int32
					}{pc + 1, e.caps})
				}
			case prog.OLoopGuard:
				if pos > e.caps[in.X1] {
					stack = append(stack, struct {
						pc   int32
						caps []int32
					}{pc + 1, e.caps})
				} else {
					stack = append(stack, struct {
						pc   int32
						caps []int32
					}{in.X2, e.caps})
				}
			case prog.OFail:
				// dead
			case prog.OMatch:
				c := cand{start: e.caps[0], end: pos, caps: e.caps}
				if best == nil || c.end > best.end ||
					(c.end == best.end && c.start < best.start) ||
					(c.end == best.end && c.start == best.start && posixBetter(c.caps, best.caps)) {
					cc := c
					best = &cc
				}
			default:
				// consuming: stays resident in ps
			}
		}
	}

	for pos := int32(0); ; pos++ {
		if pos >= minStart && (best == nil || vm.posix) {
			addEps(&cur, 0, freshCaps(), pos)
		}
		if cur.cnt == 0 {
			if pos >= n || (!vm.posix && best != nil) {
				break
			}
			for i := range cur.alive {
				cur.alive[i] = false
			}
			continue
		}
		// harvest matches at this position, then step consumers
		for pc := range insts {
			if cur.alive[pc] && insts[pc].Op == prog.OMatch {
				caps := cur.caps[pc]
				c := cand{start: caps[0], end: pos, caps: caps}
				if best == nil || c.end > best.end ||
					(c.end == best.end && c.start < best.start) ||
					(c.end == best.end && c.start == best.start && posixBetter(c.caps, best.caps)) {
					cc := c
					best = &cc
				}
			}
		}
		if pos >= n || (!vm.posix && best != nil) {
			break
		}
		for i := range nxt.alive {
			nxt.alive[i] = false
			nxt.caps[i] = nil
		}
		nxt.cnt = 0
		r := runes[pos]
		for pc := range insts {
			if !cur.alive[pc] {
				continue
			}
			in := &insts[pc]
			ok := false
			switch in.Op {
			case prog.OChar:
				ok = r == in.R
			case prog.OClass:
				ok = p.ClassTab[in.ClassIx].Matches(r)
			case prog.OAny:
				ok = in.DotAll || r != '\n'
			}
			if ok {
				caps := cur.caps[pc]
				if caps == nil {
					caps = freshCaps()
				}
				addEps(&nxt, int32(pc)+1, caps, pos+1)
			}
		}
		cur, nxt = nxt, cur
	}
	return best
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
