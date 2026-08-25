package prog

import (
	"fmt"
	"unicode/utf8"

	"oxregex/internal/syntax"
	"oxregex/internal/uni"
)

var _ = utf8.RuneLen

const (
	// MaxInsts bounds program size after {n,m} expansion.
	MaxInsts = 200000
	// MaxLooks bounds nested/sub lookaround programs.
	MaxLooks = 256
)

var markClassNode *syntax.Class

func init() {
	pr, err := uni.PropByName("M")
	if err != nil {
		panic("unicode M category missing")
	}
	markClassNode = &syntax.Class{Props: []*uni.Prop{pr}}
}

// graphemeAst lowers \X to plain nodes: (?:\r\n|.(?:\p{M}*)).
func graphemeAst() syntax.Node {
	return &syntax.Alternate{Subs: []syntax.Node{
		&syntax.Concat{Subs: []syntax.Node{&syntax.Lit{R: '\r'}, &syntax.Lit{R: '\n'}}},
		&syntax.Concat{Subs: []syntax.Node{
			&syntax.Any{DotAll: true},
			&syntax.Repeat{Sub: markClassNode, Min: 0, Max: -1},
		}},
	}}
}

// newlineSeqAst lowers \R to (?:\r\n|[\n\v\f\r\x85\u2028\u2029]).
func newlineSeqAst() syntax.Node {
	return &syntax.Alternate{Subs: []syntax.Node{
		&syntax.Concat{Subs: []syntax.Node{&syntax.Lit{R: '\r'}, &syntax.Lit{R: '\n'}}},
		&syntax.Class{Ranges: [][2]rune{
			{'\n', '\n'}, {'\v', '\r'}, {0x85, 0x85}, {0x2028, 0x2029},
		}},
	}}
}

type compiler struct {
	insts   []Inst
	ng      int
	names   map[string]int
	classes *classTable
	looks   []*Prog
	slotCtr *int32 // shared across root + lookaround subprograms
	feats   *Features
}

// classTable is shared across a program and all its lookaround subprograms
// so class indices stay globally valid.
type classTable struct{ list []ClassMatcher }

// Compile compiles an AST into a program. Capture slots occupy indices
// [0, 2*NumGroups+2); loop-guard slots follow.
func Compile(ast *syntax.Ast, feats *Features) (*Prog, error) {
	ct := &classTable{}
	base := int32(2*ast.NumGroups + 2)
	c := &compiler{ng: ast.NumGroups, names: ast.Names, slotCtr: &base, feats: feats, classes: ct}
	c.emit(Inst{Op: OSave, X1: 0})
	if err := c.compileNode(ast.Root); err != nil {
		return nil, err
	}
	c.emit(Inst{Op: OSave, X1: 1})
	c.emit(Inst{Op: OMatch})
	p := &Prog{
		Insts: c.insts, NumSlots: int(base), NumGroups: c.ng,
		Names: c.names, ClassTab: ct.list, LookProgs: c.looks,
		RefGroups: feats.RefGroups,
	}
	p.HasRefs = len(feats.RefGroups) > 0
	p.Tier = DecideTier(feats)
	markMemo(p)
	computeMeta(ast.Root, p)
	return p, nil
}

func (c *compiler) emit(i Inst) int32 {
	if len(c.insts) >= MaxInsts {
		panic(ErrTooLarge)
	}
	pc := int32(len(c.insts))
	c.insts = append(c.insts, i)
	return pc
}

func (c *compiler) here() int32 { return int32(len(c.insts)) }

func (c *compiler) newGuardSlot() int32 {
	s := *c.slotCtr
	*c.slotCtr++
	return s
}

func (c *compiler) addClass(cl *syntax.Class) int32 {
	m := ClassMatcher{Ranges: cl.Ranges, Props: cl.Props, Negate: cl.Negate, CI: cl.CI}
	c.classes.list = append(c.classes.list, m)
	return int32(len(c.classes.list) - 1)
}

func (c *compiler) compileNode(n syntax.Node) error {
	switch t := n.(type) {
	case *syntax.Empty:
		return nil
	case *syntax.Lit:
		c.emit(Inst{Op: OChar, R: t.R, CI: t.CI})
		return nil
	case *syntax.Class:
		c.emit(Inst{Op: OClass, ClassIx: c.addClass(t)})
		return nil
	case *syntax.Any:
		c.emit(Inst{Op: OAny, DotAll: t.DotAll})
		return nil
	case *syntax.Anchor:
		c.emit(Inst{Op: OAssert, A: t.Kind, Multi: t.Multiline})
		return nil
	case *syntax.Backref:
		c.emit(Inst{Op: ORef, X1: int32(t.Idx), CI: t.CI})
		return nil
	case *syntax.Grapheme:
		// Desugared so every tier sees only single-rune instructions:
		// \X ≡ (?:\r\n|.(?:\p{M}*)) with dot matching any rune.
		return c.compileNode(graphemeAst())
	case *syntax.NewlineSeq:
		return c.compileNode(newlineSeqAst())
	case *syntax.Group:
		if t.Idx >= 0 {
			c.emit(Inst{Op: OSave, X1: int32(2 * t.Idx)})
			if err := c.compileNode(t.Sub); err != nil {
				return err
			}
			c.emit(Inst{Op: OSave, X1: int32(2*t.Idx + 1)})
			return nil
		}
		return c.compileNode(t.Sub)
	case *syntax.Atomic:
		b := c.emit(Inst{Op: OAtomicBegin})
		if err := c.compileNode(t.Sub); err != nil {
			return err
		}
		e := c.emit(Inst{Op: OAtomicEnd})
		c.insts[b].X1 = e
		c.insts[e].X1 = b
		return nil
	case *syntax.Look:
		sub, err := compileSubprog(t.Sub, c)
		if err != nil {
			return err
		}
		idx := int32(len(c.looks))
		c.looks = append(c.looks, sub)
		c.emit(Inst{Op: OLook, LookIdx: idx, Neg: t.Neg, Behind: t.Dir == syntax.Behind})
		return nil
	case *syntax.Concat:
		for _, s := range t.Subs {
			if err := c.compileNode(s); err != nil {
				return err
			}
		}
		return nil
	case *syntax.Alternate:
		var jmps []int32
		for i, s := range t.Subs {
			if i == len(t.Subs)-1 {
				if err := c.compileNode(s); err != nil {
					return err
				}
				break
			}
			sp := c.emit(Inst{Op: OSplit})
			body := c.here()
			if err := c.compileNode(s); err != nil {
				return err
			}
			jmps = append(jmps, c.emit(Inst{Op: OJmp}))
			next := c.here()
			c.insts[sp].X1 = body
			c.insts[sp].X2 = next
		}
		end := c.here()
		for _, j := range jmps {
			c.insts[j].X1 = end
		}
		return nil
	case *syntax.Repeat:
		return c.compileRepeat(t)
	case *syntax.Cond:
		return c.compileCond(t)
	}
	return fmt.Errorf("unhandled node %T", n)
}

func (c *compiler) compileCond(t *syntax.Cond) error {
	if t.CondLook != nil {
		sub, err := compileSubprog(t.CondLook.Sub, c)
		if err != nil {
			return err
		}
		idx := int32(len(c.looks))
		c.looks = append(c.looks, sub)
		sp := c.emit(Inst{Op: OCondLook, LookIdx: idx, Neg: t.CondLook.Neg})
		yesPC := c.here()
		if err := c.compileNode(t.Yes); err != nil {
			return err
		}
		j := c.emit(Inst{Op: OJmp})
		noPC := c.here()
		if err := c.compileNode(t.No); err != nil {
			return err
		}
		end := c.here()
		c.insts[j].X1 = end
		c.insts[sp].X2 = yesPC
		c.insts[sp].X3 = noPC
		return nil
	}
	sp := c.emit(Inst{Op: OCondG, X1: int32(t.Num)})
	yesPC := c.here()
	if err := c.compileNode(t.Yes); err != nil {
		return err
	}
	j := c.emit(Inst{Op: OJmp})
	noPC := c.here()
	if err := c.compileNode(t.No); err != nil {
		return err
	}
	end := c.here()
	c.insts[j].X1 = end
	c.insts[sp].X2 = yesPC
	c.insts[sp].X3 = noPC
	return nil
}

func compileSubprog(n syntax.Node, parent *compiler) (*Prog, error) {
	if len(parent.looks) >= MaxLooks {
		return nil, ErrTooLarge
	}
	sub := &compiler{ng: parent.ng, names: parent.names, slotCtr: parent.slotCtr,
		classes: parent.classes, looks: nil, feats: parent.feats}
	if err := sub.compileNode(n); err != nil {
		return nil, err
	}
	sub.emit(Inst{Op: OMatch})
	sp := &Prog{
		Insts: sub.insts, NumSlots: int(*parent.slotCtr), NumGroups: sub.ng,
		Names: sub.names, ClassTab: parent.classes.list, LookProgs: sub.looks,
		RefGroups: parent.feats.RefGroups,
		HasRefs:   len(parent.feats.RefGroups) > 0, Tier: DecideTier(parent.feats),
	}
	markMemo(sp)
	computeMeta(n, sp)
	return sp, nil
}

func (c *compiler) compileRepeat(r *syntax.Repeat) error {
	wrapAtomic := r.Possessive
	if wrapAtomic {
		b := c.emit(Inst{Op: OAtomicBegin})
		defer func() {
			e := c.emit(Inst{Op: OAtomicEnd})
			c.insts[b].X1 = e
			c.insts[e].X1 = b
		}()
	}

	// mandatory copies
	for i := 0; i < r.Min && i < 100000; i++ {
		if err := c.compileNode(r.Sub); err != nil {
			return err
		}
	}
	if r.Max == -1 {
		slot := c.newGuardSlot()
		head := c.emit(Inst{Op: OSave, X1: slot})
		sp := c.emit(Inst{Op: OSplit})
		body := c.here()
		if err := c.compileNode(r.Sub); err != nil {
			return err
		}
		guard := c.emit(Inst{Op: OLoopGuard, X1: slot})
		back := c.emit(Inst{Op: OJmp})
		exit := c.here()
		c.insts[back].X1 = head
		c.insts[guard].X2 = exit // break-on-empty: keep captures
		if r.Lazy {
			c.insts[sp].X1 = exit
			c.insts[sp].X2 = body
		} else {
			c.insts[sp].X1 = body
			c.insts[sp].X2 = exit
		}
		return nil
	}

	k := r.Max - r.Min
	if k <= 0 {
		return nil
	}
	c.emitBounded(r.Sub, k, r.Lazy)
	return nil
}

// emitBounded emits an optionally-repeated sub k times nested to the right.
func (c *compiler) emitBounded(sub syntax.Node, k int, lazy bool) error {
	if k == 0 {
		return nil
	}
	sp := c.emit(Inst{Op: OSplit})
	body := c.here()
	if err := c.compileNode(sub); err != nil {
		return err
	}
	if err := c.emitBounded(sub, k-1, lazy); err != nil {
		return err
	}
	exit := c.here()
	if lazy {
		c.insts[sp].X1 = exit
		c.insts[sp].X2 = body
	} else {
		c.insts[sp].X1 = body
		c.insts[sp].X2 = exit
	}
	return nil
}

// markMemo designates memoization points: split instructions, both split
// targets, and backward-jump targets (loop heads).
func markMemo(p *Prog) {
	p.MemoAt = make([]bool, len(p.Insts))
	for i := range p.Insts {
		in := &p.Insts[i]
		switch in.Op {
		case OSplit:
			p.MemoAt[i] = true
			if in.X1 >= 0 && int(in.X1) < len(p.MemoAt) {
				p.MemoAt[in.X1] = true
			}
			if in.X2 >= 0 && int(in.X2) < len(p.MemoAt) {
				p.MemoAt[in.X2] = true
			}
		case OJmp:
			if in.X1 >= 0 && in.X1 < int32(i) {
				p.MemoAt[in.X1] = true
			}
		}
	}
	for _, lp := range p.LookProgs {
		markMemo(lp)
	}
}

// ---------- static metadata: first-byte filter, min length, anchoring -----

func computeMeta(root syntax.Node, p *Prog) {
	p.Anchored = isAnchored(root)
	minLen := minLength(root)
	if minLen < 0 {
		minLen = 0
	}
	p.MinRunes = minLen
	ok := minLen >= 1 // a nullable pattern can empty-match anywhere: no filter
	set := map[rune]bool{}
	firstRunes(root, set, &ok, 0)
	if ok && len(set) > 0 && len(set) <= 1024 {
		for r := range set {
			var buf [4]byte
			n := utf8.EncodeRune(buf[:], r)
			for i := 0; i < n; i++ {
				p.FirstByte[buf[i]] = true
			}
		}
		p.UseFilter = true
	}
}

func isAnchored(n syntax.Node) bool {
	switch t := n.(type) {
	case *syntax.Anchor:
		return t.Kind == syntax.Bot || (t.Kind == syntax.Bol && !t.Multiline)
	case *syntax.Concat:
		for _, s := range t.Subs {
			switch s.(type) {
			case *syntax.Empty:
				continue
			default:
				return isAnchored(s)
			}
		}
	}
	return false
}

func minLength(n syntax.Node) int {
	switch t := n.(type) {
	case *syntax.Empty:
		return 0
	case *syntax.Lit:
		return 1
	case *syntax.Class:
		return 1
	case *syntax.Any:
		return 1
	case *syntax.Grapheme:
		return 1
	case *syntax.NewlineSeq:
		return 1
	case *syntax.Anchor:
		return 0
	case *syntax.Backref:
		return 0
	case *syntax.Group:
		return minLength(t.Sub)
	case *syntax.Atomic:
		return minLength(t.Sub)
	case *syntax.Look:
		return 0
	case *syntax.Concat:
		s := 0
		for _, x := range t.Subs {
			s += minLength(x)
		}
		return s
	case *syntax.Alternate:
		m := -1
		for _, x := range t.Subs {
			v := minLength(x)
			if m < 0 || v < m {
				m = v
			}
		}
		return m
	case *syntax.Repeat:
		sm := minLength(t.Sub)
		if sm < 0 {
			sm = 0
		}
		return sm * t.Min
	case *syntax.Cond:
		a := minLength(t.Yes)
		b := minLength(t.No)
		if a < b {
			return a
		}
		return b
	}
	return 0
}

const maxEnumRunes = 4096

// firstRunes collects possible first runes. Sets ok=false when the set is
// not tractably computable. depth guards pathological recursion.
func firstRunes(n syntax.Node, set map[rune]bool, ok *bool, depth int) {
	if !*ok || depth > 24 || len(set) > maxEnumRunes {
		*ok = false
		return
	}
	switch t := n.(type) {
	case *syntax.Empty, *syntax.Anchor:
		// zero-width: contribute nothing, remain nullable
	case *syntax.Look:
		// zero-width but constrains following chars; conservatively disable
		*ok = false
	case *syntax.Backref:
		*ok = false
	case *syntax.Lit:
		addFold(set, t.R, t.CI, ok)
	case *syntax.Class:
		enumClass(t, set, ok)
	case *syntax.Any:
		*ok = false
	case *syntax.Grapheme, *syntax.NewlineSeq:
		*ok = false
	case *syntax.Group:
		firstRunes(t.Sub, set, ok, depth+1)
	case *syntax.Atomic:
		firstRunes(t.Sub, set, ok, depth+1)
	case *syntax.Cond:
		firstRunes(t.Yes, set, ok, depth+1)
		firstRunes(t.No, set, ok, depth+1)
	case *syntax.Alternate:
		for _, s := range t.Subs {
			firstRunes(s, set, ok, depth+1)
		}
	case *syntax.Concat:
		for _, s := range t.Subs {
			if nullable(s) {
				firstRunes(s, set, ok, depth+1)
				if !*ok {
					return
				}
				continue
			}
			firstRunes(s, set, ok, depth+1)
			return
		}
	case *syntax.Repeat:
		firstRunes(t.Sub, set, ok, depth+1)
		if nullable(t.Sub) {
			*ok = false
		}
	}
	if len(set) > maxEnumRunes {
		*ok = false
	}
}

func nullable(n syntax.Node) bool {
	switch t := n.(type) {
	case *syntax.Empty, *syntax.Anchor, *syntax.Look:
		return true
	case *syntax.Backref:
		return false
	case *syntax.Group:
		return nullable(t.Sub)
	case *syntax.Atomic:
		return nullable(t.Sub)
	case *syntax.Concat:
		for _, s := range t.Subs {
			if !nullable(s) {
				return false
			}
		}
		return true
	case *syntax.Alternate:
		for _, s := range t.Subs {
			if nullable(s) {
				return true
			}
		}
		return false
	case *syntax.Repeat:
		return t.Min == 0 || nullable(t.Sub)
	case *syntax.Cond:
		return nullable(t.Yes) || nullable(t.No)
	}
	return false
}

func addFold(set map[rune]bool, r rune, ci bool, ok *bool) {
	set[r] = true
	if ci {
		for _, f := range uni.FoldOrbit(r) {
			set[f] = true
		}
	}
	if len(set) > maxEnumRunes {
		*ok = false
	}
}

func enumClass(c *syntax.Class, set map[rune]bool, ok *bool) {
	count := 0
	add := func(r rune) {
		set[r] = true
		count++
		if c.CI {
			for _, f := range uni.FoldOrbit(r) {
				set[f] = true
			}
		}
	}
	for _, rg := range c.Ranges {
		span := int64(rg[1]) - int64(rg[0]) + 1
		if span > 512 {
			*ok = false
			return
		}
		for r := rg[0]; r <= rg[1]; r++ {
			add(r)
			if len(set) > maxEnumRunes {
				*ok = false
				return
			}
		}
	}
	for _, pr := range c.Props {
		_ = pr
		*ok = false
		return
	}
	_ = count
}
