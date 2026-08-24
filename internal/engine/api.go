// Package engine provides the hybrid regex engine: a Pike VM for the pure
// regular core and a memoized, capped backtracking VM for lookaround,
// atomic groups, and backreferences.
package engine

import (
	"fmt"
	"unicode/utf8"

	"oxregex/internal/prog"
	"oxregex/internal/syntax"
)

// Options controls compilation and execution limits.
type Options struct {
	// POSIX selects leftmost-longest matching. Only supported for the
	// pure-regular tier; other tiers return ErrUnsupportedPOSIX.
	POSIX bool
	// StepLimit bounds backtracking work per Find call. 0 = default.
	StepLimit int64
	// MemoCap bounds memoization entries for the backtracking VM. 0 = default.
	MemoCap int
}

const (
	defaultStepLimit = int64(64) << 20
	defaultMemoCap   = 1 << 21 // ~2M entries ≈ tens of MB
)

var ErrUnsupportedPOSIX = fmt.Errorf("POSIX mode supports only patterns without backreferences, conditionals, lookaround, or atomic groups")

// Match holds byte-offset spans. Groups[0] is the whole match; Groups[i]
// is nil when group i did not participate.
type Match struct {
	Start  int
	End    int
	Groups [][]int
}

// Regex is a compiled pattern.
type Regex struct {
	Prog    *prog.Prog
	Ast     *syntax.Ast
	Tier    prog.Tier
	opts    Options
	stepLim int64
	memoCap int
	bt      *btVM
	posixVM *pikeVM

	lastInput []byte
}

// Compile parses and compiles pattern with top-level flags.
func Compile(pattern string, fl syntax.Flags, o Options) (*Regex, error) {
	if fl.I {
		pattern = "(?i)" + pattern
	}
	if fl.M {
		pattern = "(?m)" + pattern
	}
	if fl.S {
		pattern = "(?s)" + pattern
	}
	if fl.U {
		pattern = "(?U)" + pattern
	}
	ast, err := syntax.Parse(pattern)
	if err != nil {
		return nil, err
	}
	feats := prog.Classify(ast.Root)
	tier := prog.DecideTier(feats)
	if o.POSIX && tier != prog.TierRegular {
		return nil, ErrUnsupportedPOSIX
	}
	p, err := prog.Compile(ast, feats)
	if err != nil {
		return nil, err
	}
	prog.AssignIDs(p)
	re := &Regex{Prog: p, Ast: ast, Tier: tier, opts: o}
	re.stepLim = o.StepLimit
	if re.stepLim <= 0 {
		re.stepLim = defaultStepLimit
	}
	re.memoCap = o.MemoCap
	if re.memoCap <= 0 {
		re.memoCap = defaultMemoCap
	}
	if o.POSIX {
		re.posixVM = newPikeVM(p, true)
	} else {
		// All tiers match via the memoized backtracking VM: its exploration
		// order is by construction the Perl leftmost-first priority order,
		// and memoization keeps the regular subset O(m*n).
		re.bt = newBTVM(p, re.stepLim, re.memoCap)
	}
	return re, nil
}

func decodeRunes(b []byte) ([]rune, []int32) {
	rs := make([]rune, 0, len(b))
	offs := make([]int32, 0, len(b)+1)
	for i := 0; i < len(b); {
		r, w := utf8.DecodeRune(b[i:])
		rs = append(rs, r)
		offs = append(offs, int32(i))
		i += w
	}
	offs = append(offs, int32(len(b)))
	return rs, offs
}

func (re *Regex) spansToMatch(rs *runeSpans, runes []rune) *Match {
	offs := byteOffsets(runes)
	m := &Match{
		Start:  int(offs[rs.s]),
		End:    int(offs[rs.e]),
		Groups: make([][]int, re.Prog.NumGroups+1),
	}
	for g := 0; g <= re.Prog.NumGroups; g++ {
		s, e := rs.groups[2*g], rs.groups[2*g+1]
		if s < 0 || e < 0 {
			continue
		}
		m.Groups[g] = []int{int(offs[s]), int(offs[e])}
	}
	return m
}

// Find returns the leftmost match (leftmost-first by default,
// leftmost-longest in POSIX mode).
func (re *Regex) Find(b []byte) (*Match, bool, error) {
	re.lastInput = b
	runes, _ := decodeRunes(b)
	switch {
	case re.opts.POSIX:
		sp := re.posixVM.find(runes)
		if sp == nil {
			return nil, false, nil
		}
		m := re.spansFromRune(sp, runes)
		return m, true, nil
	default:
		vm := re.bt
		vm.setInput(runes, true)
		sp, err := vm.find(re.Prog.UseFilter, &re.Prog.FirstByte, re.Prog.MinRunes, re.Prog.NumGroups)
		if err != nil {
			return nil, false, err
		}
		if sp == nil {
			return nil, false, nil
		}
		return re.spansToMatch(sp, runes), true, nil
	}
}

// FindAll collects up to limit matches (limit<=0 = all).
func (re *Regex) FindAll(b []byte, limit int) ([]*Match, error) {
	re.lastInput = b
	runes, _ := decodeRunes(b)
	switch {
	case re.opts.POSIX:
		sps := re.posixVM.findAll(runes, limit)
		out := make([]*Match, 0, len(sps))
		for _, sp := range sps {
			out = append(out, re.spansFromRune(sp, runes))
		}
		return out, nil
	default:
		vm := re.bt
		vm.setInput(runes, true)
		sps, err := vm.findAll(limit, re.Prog.UseFilter, &re.Prog.FirstByte, re.Prog.MinRunes, re.Prog.NumGroups)
		out := make([]*Match, 0, len(sps))
		for _, sp := range sps {
			out = append(out, re.spansToMatch(sp, runes))
		}
		if err != nil {
			return out, err
		}
		return out, nil
	}
}

func (re *Regex) spansFromRune(sp *runeSpans, runes []rune) *Match {
	offs := byteOffsets(runes)
	m := &Match{Start: int(offs[sp.s]), End: int(offs[sp.e]),
		Groups: make([][]int, re.Prog.NumGroups+1)}
	for g := 0; g <= re.Prog.NumGroups; g++ {
		s, e := sp.groups[2*g], sp.groups[2*g+1]
		if s < 0 || e < 0 {
			continue
		}
		m.Groups[g] = []int{int(offs[s]), int(offs[e])}
	}
	return m
}

func byteOffsets(runes []rune) []int32 {
	offs := make([]int32, len(runes)+1)
	var x int32
	for i, r := range runes {
		offs[i] = x
		x += int32(utf8.RuneLen(r))
	}
	offs[len(runes)] = x
	return offs
}

