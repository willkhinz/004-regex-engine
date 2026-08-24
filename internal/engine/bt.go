package engine

import (
	"errors"
	"unicode/utf8"

	"oxregex/internal/prog"
	"oxregex/internal/syntax"
	"oxregex/internal/uni"
)

var (
	ErrStepLimit = errors.New("match refused: step limit exceeded")
	ErrMemoCap   = errors.New("match refused: memoization memory ceiling exceeded")
)

type outcome uint8

const (
	oFail       outcome = iota
	oMatch
	oIncomplete
	oAbort
)

const unset = int32(-1)

type undoEnt struct {
	slot int32
	old  int32
}

type memoKey struct {
	pid, pc, pos int32
	h            uint64
}

type memoVal struct {
	vals []int32
}

type btVM struct {
	root *prog.Prog

	runes []rune
	n     int
	atEOF bool

	slots []int32
	undo  []undoEnt

	steps     int64
	stepLimit int64

	memo     map[memoKey]memoVal
	memoCap  int
	memoPeak int

	refGroups []int
	valsBuf   []int32

	abortErr error

	markProp *uni.Prop
}

func newBTVM(p *prog.Prog, stepLimit int64, memoCap int) *btVM {
	mp, err := uni.PropByName("M")
	if err != nil {
		panic("unicode M category missing")
	}
	nref := len(p.RefGroups)
	return &btVM{
		root:      p,
		slots:     make([]int32, p.NumSlots),
		refGroups: p.RefGroups,
		valsBuf:   make([]int32, 2*nref),
		memo:      make(map[memoKey]memoVal),
		memoCap:   memoCap,
		stepLimit: stepLimit,
		markProp:  mp,
	}
}

func (vm *btVM) setInput(runes []rune, atEOF bool) {
	vm.runes = runes
	vm.n = len(runes)
	vm.atEOF = atEOF
}

func (vm *btVM) resetState() {
	for i := range vm.slots {
		vm.slots[i] = -1
	}
	vm.undo = vm.undo[:0]
}

func (vm *btVM) set(slot int32, val int32) {
	vm.undo = append(vm.undo, undoEnt{slot, vm.slots[slot]})
	vm.slots[slot] = val
}

func (vm *btVM) restore(mark int) {
	for i := len(vm.undo) - 1; i >= mark; i-- {
		e := &vm.undo[i]
		vm.slots[e.slot] = e.old
	}
	vm.undo = vm.undo[:mark]
}

// needRune fetches rune at pos; ok=false means out of buffer; inc=true
// signals incompleteness (streaming) rather than hard failure.
func (vm *btVM) needRune(pos int32) (r rune, ok bool, inc bool) {
	if int(pos) < vm.n {
		return vm.runes[pos], true, false
	}
	if !vm.atEOF {
		return 0, false, true
	}
	return 0, false, false
}

func isWordRune(r rune) bool {
	return r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func (vm *btVM) evalAssertKind(k syntax.AnchorKind, multiline bool, pos int32) (ok bool, needMore bool) {
	atEnd := int(pos) >= vm.n
	switch k {
	case syntax.Bol:
		if pos == 0 {
			return true, false
		}
		if multiline {
			return vm.runes[pos-1] == '\n', false
		}
		return false, false
	case syntax.Eol:
		if atEnd {
			if !vm.atEOF {
				return false, true
			}
			return true, false
		}
		if multiline {
			return vm.runes[pos] == '\n', false
		}
		// Perl/PCRE $ also matches just before a final newline.
		if vm.runes[pos] == '\n' && int(pos)+1 == vm.n {
			if !vm.atEOF {
				return false, true
			}
			return true, false
		}
		return false, false
	case syntax.Bot:
		return pos == 0, false
	case syntax.Eot:
		if atEnd && !vm.atEOF {
			return false, true
		}
		return atEnd, false
	case syntax.EotNL:
		if atEnd {
			if !vm.atEOF {
				return false, true
			}
			return true, false
		}
		return false, false
	case syntax.WordB, syntax.NotWordB:
		havePrev := pos > 0
		haveNext := int(pos) < vm.n
		if !haveNext && !vm.atEOF {
			return false, true
		}
		var pw, nw bool
		if havePrev {
			pw = isWordRune(vm.runes[pos-1])
		}
		if haveNext {
			nw = isWordRune(vm.runes[pos])
		}
		boundary := havePrev != haveNext && pw != nw
		if k == syntax.WordB {
			return boundary, false
		}
		return !boundary, false
	}
	return false, false
}

func graphemeWidth(runes []rune, pos int32, n int, markProp *uni.Prop) (int32, bool) {
	if int(pos) >= n {
		return 0, false
	}
	r := runes[pos]
	if r == '\r' {
		if int(pos)+1 < n && runes[pos+1] == '\n' {
			return 2, true
		}
		return 1, true
	}
	w := int32(1)
	for int(pos+w) < n && markProp.Fn(runes[pos+w]) {
		w++
	}
	return w, true
}

// exec runs from (pc,pos) to a terminal outcome; returns end rune-position
// on success. Alternatives live on an explicit frame stack so atomic groups
// can commit their interiors.
func (vm *btVM) exec(progID int32, insts []prog.Inst, memoAt []bool, skipMemo int32, pc, pos int32) (outcome, int32) {
	type frame struct {
		pc, pos   int32
		umark     int32
		isBarrier bool
	}
	var fs []frame
	baseUndo := len(vm.undo)

	failPath := func() bool {
		for len(fs) > 0 {
			f := fs[len(fs)-1]
			fs = fs[:len(fs)-1]
			if f.isBarrier {
				continue // atomic interior: discard silently
			}
			vm.restore(int(f.umark))
			pc, pos = f.pc, f.pos
			return true
		}
		return false
	}

	for {
		vm.steps++
		if vm.steps > vm.stepLimit {
			vm.restore(baseUndo)
			vm.abortErr = ErrStepLimit
			return oAbort, 0
		}

		if memoAt != nil && pc != skipMemo && memoAt[pc] {
			key := vm.buildKey(progID, pc, pos)
			if v, ok := vm.memo[key]; ok && vm.valsMatch(v) {
				if !failPath() {
					vm.restore(baseUndo)
					return oFail, 0
				}
				continue
			}
			res, endPos := vm.exec(progID, insts, memoAt, pc, pc, pos)
			switch res {
			case oMatch:
				return oMatch, endPos
			case oIncomplete, oAbort:
				return res, endPos
			default: // oFail: cache and propagate
				if !vm.rememberFail(key) {
					return oAbort, 0
				}
				if !failPath() {
					vm.restore(baseUndo)
					return oFail, 0
				}
				continue
			}
		}

		in := &insts[pc]
		switch in.Op {
		case prog.OChar:
			r, ok, inc := vm.needRune(pos)
			switch {
			case inc:
				vm.restore(baseUndo)
				return oIncomplete, 0
			case ok && (r == in.R || (in.CI && uni.EqualCI(r, in.R))):
				pos++
				pc++
			default:
				if !failPath() {
					vm.restore(baseUndo)
					return oFail, 0
				}
			}
			continue

		case prog.OClass:
			r, ok, inc := vm.needRune(pos)
			switch {
			case inc:
				vm.restore(baseUndo)
				return oIncomplete, 0
			case ok && vm.root.ClassTab[in.ClassIx].Matches(r):
				pos++
				pc++
			default:
				if !failPath() {
					vm.restore(baseUndo)
					return oFail, 0
				}
			}
			continue

		case prog.OAny:
			r, ok, inc := vm.needRune(pos)
			switch {
			case inc:
				vm.restore(baseUndo)
				return oIncomplete, 0
			case ok && (in.DotAll || r != '\n'):
				pos++
				pc++
			default:
				if !failPath() {
					vm.restore(baseUndo)
					return oFail, 0
				}
			}
			continue

		case prog.OSave:
			vm.set(in.X1, pos)
			pc++
			continue

		case prog.OJmp:
			pc = in.X1
			continue

		case prog.OSplit:
			fs = append(fs, frame{pc: in.X2, pos: pos, umark: int32(len(vm.undo))})
			pc = in.X1
			continue

		case prog.OMatch:
			return oMatch, pos

		case prog.OFail:
			if !failPath() {
				vm.restore(baseUndo)
				return oFail, 0
			}
			continue

		case prog.OLoopGuard:
			if pos > vm.slots[in.X1] {
				pc++
			} else {
				pc = in.X2 // break-on-empty keeps captures of the empty iteration
			}
			continue

		case prog.OAssert:
			ok, needMore := vm.evalAssertKind(in.A, in.Multi, pos)
			if needMore {
				vm.restore(baseUndo)
				return oIncomplete, 0
			}
			if ok {
				pc++
			} else if !failPath() {
				vm.restore(baseUndo)
				return oFail, 0
			}
			continue

		case prog.ORef:
			g := in.X1
			s, e := vm.slots[2*g], vm.slots[2*g+1]
			if s < 0 || e < 0 {
				// backreference to unset group fails (Perl/PCRE semantics)
				if !failPath() {
					vm.restore(baseUndo)
					return oFail, 0
				}
				continue
			}
			ln := int(e - s)
			end := int(pos) + ln
			if end > vm.n {
				if !vm.atEOF {
					vm.restore(baseUndo)
					return oIncomplete, 0
				}
				if !failPath() {
					vm.restore(baseUndo)
					return oFail, 0
				}
				continue
			}
			match := true
			for i := 0; i < ln; i++ {
				a, b := vm.runes[int(s)+i], vm.runes[int(pos)+i]
				if a != b && !(in.CI && uni.EqualCI(a, b)) {
					match = false
					break
				}
			}
			if match {
				pos += int32(ln)
				pc++
			} else if !failPath() {
				vm.restore(baseUndo)
				return oFail, 0
			}
			continue

		case prog.OLook:
			mark := len(vm.undo)
			res := vm.execLook(in, pos)
			switch res {
			case oIncomplete:
				vm.restore(baseUndo)
				return oIncomplete, 0
			case oAbort:
				return oAbort, 0
			}
			satisfied := (res == oMatch) != in.Neg
			if res == oMatch && in.Neg {
				vm.restore(mark) // discard captures of the rejected inner match
			}
			if satisfied {
				pc++
			} else if !failPath() {
				vm.restore(baseUndo)
				return oFail, 0
			}
			continue

		case prog.OCondLook:
			lk := &prog.Inst{Op: prog.OLook, LookIdx: in.LookIdx, Neg: in.Neg, Behind: false}
			mark := len(vm.undo)
			res := vm.execLook(lk, pos)
			switch res {
			case oIncomplete:
				vm.restore(baseUndo)
				return oIncomplete, 0
			case oAbort:
				return oAbort, 0
			}
			satisfied := (res == oMatch) != in.Neg
			if res == oMatch && in.Neg {
				vm.restore(mark)
			}
			if satisfied {
				pc = in.X2
			} else {
				pc = in.X3
			}
			continue

		case prog.OAtomicBegin:
			fs = append(fs, frame{pc: in.X1, isBarrier: true})
			pc++
			continue

		case prog.OAtomicEnd:
			for len(fs) > 0 {
				f := fs[len(fs)-1]
				fs = fs[:len(fs)-1]
				if f.isBarrier {
					break
				}
			}
			pc++
			continue

		case prog.OCondG:
			if vm.slots[2*in.X1] >= 0 {
				pc = in.X2
			} else {
				pc = in.X3
			}
			continue

		case prog.OGrapheme:
			if int(pos) >= vm.n {
				if !vm.atEOF {
					vm.restore(baseUndo)
					return oIncomplete, 0
				}
				if !failPath() {
					vm.restore(baseUndo)
					return oFail, 0
				}
				continue
			}
			w2, _ := graphemeWidth(vm.runes, pos, vm.n, vm.markProp)
			pos += w2
			pc++
			continue

		case prog.ONewlineSeq:
			r, ok, inc := vm.needRune(pos)
			if inc {
				vm.restore(baseUndo)
				return oIncomplete, 0
			}
			consumed := int32(0)
			if ok && false {
				_ = r
			}
			if ok {
				if r == '\r' {
					if r2, ok2, _ := vm.needRune(pos + 1); ok2 && r2 == '\n' {
						consumed = 2
					} else {
						consumed = 1
					}
				} else if r == '\n' || r == '\v' || r == '\f' || r == 0x85 || r == 0x2028 || r == 0x2029 {
					consumed = 1
				}
			}
			if consumed == 0 {
				if !failPath() {
					vm.restore(baseUndo)
					return oFail, 0
				}
				continue
			}
			pos += consumed
			pc++
			continue

		default:
			if !failPath() {
				vm.restore(baseUndo)
				return oFail, 0
			}
			continue
		}
	}
}

// execLook evaluates a lookaround anchored at pos.
// Forward: sub-program runs forward; any end position counts; captures are
// kept on success (Perl semantics).
// Behind: depths d=0,1,..,(pos-textStart) tried shortest-first; success
// requires consuming exactly d runes ending exactly at pos; captures come
// from the first (shortest) successful depth.
func (vm *btVM) execLook(in *prog.Inst, pos int32) outcome {
	sub := vm.root.LookProgs[in.LookIdx]
	if !in.Behind {
		res, _ := vm.exec(sub.ID, sub.Insts, sub.MemoAt, -1, 0, pos)
		return res
	}
	for d := int32(0); d <= pos; d++ {
		start := pos - d
		mark := len(vm.undo)
		res, end := vm.exec(sub.ID, sub.Insts, sub.MemoAt, -1, 0, start)
		switch res {
		case oMatch:
			if end == pos {
				return oMatch // keep captures
			}
			vm.restore(mark) // wrong depth; discard and try deeper
		case oIncomplete, oAbort:
			return res
		}
	}
	return oFail
}

// ---------- memoization ----------

const fnvPrime = uint64(1099511628211)

func (vm *btVM) buildKey(pid, pc, pos int32) memoKey {
	if len(vm.refGroups) == 0 {
		return memoKey{pid, pc, pos, 0}
	}
	h := uint64(14695981039346656037)
	i := 0
	for _, g := range vm.refGroups {
		s, e := vm.slots[2*g], vm.slots[2*g+1]
		vm.valsBuf[i] = s
		vm.valsBuf[i+1] = e
		i += 2
		h = (h ^ uint64(uint32(s))) * fnvPrime
		h = (h ^ uint64(uint32(e))) * fnvPrime
	}
	return memoKey{pid, pc, pos, h}
}

func (vm *btVM) valsMatch(v memoVal) bool {
	if len(vm.refGroups) == 0 {
		return true
	}
	for i := range v.vals {
		if v.vals[i] != vm.valsBuf[i] {
			return false
		}
	}
	return true
}

// rememberFail caches a failing state; returns false when the memo ceiling
// was hit (caller must abort).
func (vm *btVM) rememberFail(key memoKey) bool {
	if vm.memoCap > 0 && len(vm.memo) >= vm.memoCap {
		vm.abortErr = ErrMemoCap
		return false
	}
	var mv memoVal
	if len(vm.refGroups) > 0 {
		mv.vals = make([]int32, len(vm.valsBuf))
		copy(mv.vals, vm.valsBuf)
	}
	vm.memo[key] = mv
	if len(vm.memo) > vm.memoPeak {
		vm.memoPeak = len(vm.memo)
	}
	return true
}

// ---------- driver ----------

// runeSpans holds match spans in rune indices; index 0 is the whole match;
// a group is unset when both entries are -1.
type runeSpans struct {
	s, e   int32
	groups []int32 // 2*(ng+1)
}

func (vm *btVM) extract(resStart, resEnd int32) *runeSpans {
	rs := &runeSpans{s: resStart, e: resEnd, groups: make([]int32, 2*(vm.root.NumGroups+1))}
	rs.groups[0], rs.groups[1] = resStart, resEnd
	for g := 1; g <= vm.root.NumGroups; g++ {
		rs.groups[2*g] = vm.slots[2*g]
		rs.groups[2*g+1] = vm.slots[2*g+1]
	}
	return rs
}

// find scans for the leftmost-first match. Input already set via setInput
// with atEOF=true.
func (vm *btVM) find(useFilter bool, filter *[256]bool, minRunes, ng int) (*runeSpans, error) {
	for s := int32(0); s <= int32(vm.n); s++ {
		if minRunes > 0 && int(vm.n)-int(s) < minRunes {
			break
		}
		if useFilter && int(s) < vm.n {
			var buf [4]byte
			utf8.EncodeRune(buf[:], vm.runes[s])
			if !filter[buf[0]] {
				continue
			}
		}
		vm.resetState()
		res, end := vm.exec(vm.root.ID, vm.root.Insts, vm.root.MemoAt, -1, 0, s)
		switch res {
		case oMatch:
			return vm.extract(s, end), nil
		case oAbort:
			return nil, vm.abortErr
		case oIncomplete:
			return nil, errors.New("internal: incomplete in batch mode")
		}
	}
	return nil, nil
}

// findAll collects all non-overlapping matches.
func (vm *btVM) findAll(limit int, useFilter bool, filter *[256]bool, minRunes, ng int) ([]*runeSpans, error) {
	var out []*runeSpans
	s := int32(0)
	for limit <= 0 || len(out) < limit {
		if s > int32(vm.n) {
			break
		}
		if minRunes > 0 && int(vm.n)-int(s) < minRunes {
			break
		}
		if useFilter && int(s) < vm.n {
			var buf [4]byte
			utf8.EncodeRune(buf[:], vm.runes[s])
			if !filter[buf[0]] {
				s++
				continue
			}
		}
		vm.resetState()
		res, end := vm.exec(vm.root.ID, vm.root.Insts, vm.root.MemoAt, -1, 0, s)
		switch res {
		case oMatch:
			out = append(out, vm.extract(s, end))
			if end == s {
				s++
			} else {
				s = end
			}
		case oAbort:
			return out, vm.abortErr
		case oIncomplete:
			return out, errors.New("internal: incomplete in batch mode")
		default:
			break
		}
		if res == oFail {
			s++
		}
	}
	return out, nil
}
