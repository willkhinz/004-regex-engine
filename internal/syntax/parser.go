package syntax

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"oxregex/internal/uni"
)

// SyntaxError describes a parse failure at a byte offset.
type SyntaxError struct {
	Pos int
	Msg string
}

func (e *SyntaxError) Error() string {
	return fmt.Sprintf("syntax error at offset %d: %s", e.Pos, e.Msg)
}

type parser struct {
	src       string
	pos       int
	nf        Flags // currently active flags
	numGroups int
	names     map[string]int
	sawFlags  Flags
}

// Parse parses a pattern string into an AST.
func Parse(pattern string) (*Ast, error) {
	p := &parser{src: pattern, names: map[string]int{}}
	root, err := p.parseAlternate(false)
	if err != nil {
		return nil, err
	}
	if p.pos < len(p.src) {
		return nil, &SyntaxError{p.pos, fmt.Sprintf("unexpected character %q", p.src[p.pos])}
	}
	return &Ast{Root: root, NumGroups: p.numGroups, Names: p.names, Flags: p.sawFlags}, nil
}

func (p *parser) peekByte() (byte, bool) {
	if p.pos < len(p.src) {
		return p.src[p.pos], true
	}
	return 0, false
}

func (p *parser) peekByteAt(off int) (byte, bool) {
	if p.pos+off < len(p.src) {
		return p.src[p.pos+off], true
	}
	return 0, false
}

func (p *parser) nextByte() byte {
	c := p.src[p.pos]
	p.pos++
	return c
}

func (p *parser) peekRune() (rune, int) {
	if p.pos >= len(p.src) {
		return 0, 0
	}
	return utf8.DecodeRuneInString(p.src[p.pos:])
}

func (p *parser) nextRune() rune {
	r, w := p.peekRune()
	p.pos += w
	return r
}

func (p *parser) errf(pos int, format string, args ...any) error {
	return &SyntaxError{pos, fmt.Sprintf(format, args...)}
}

// parseAlternate parses alternation of concats. When top is false it stops
// at ')' without consuming it.
func (p *parser) parseAlternate(top bool) (Node, error) {
	var subs []Node
	for {
		n, err := p.parseConcat(top)
		if err != nil {
			return nil, err
		}
		subs = append(subs, n)
		c, ok := p.peekByte()
		if !ok {
			break
		}
		if c == '|' {
			p.nextByte()
			continue
		}
		break // ')' or error handled by caller
	}
	if len(subs) == 1 {
		return subs[0], nil
	}
	return &Alternate{Subs: subs}, nil
}

// parseConcat parses a sequence of atoms with quantifiers, honoring the x
// flag. Stops at EOF, '|', or ')'.
func (p *parser) parseConcat(top bool) (Node, error) {
	var subs []Node
	for {
		p.skipExtended()
		c, ok := p.peekByte()
		if !ok || c == '|' || c == ')' {
			break
		}
		at, err := p.parseAtom()
		if err != nil {
			return nil, err
		}
		at, err = p.parseQuantifiers(at)
		if err != nil {
			return nil, err
		}
		subs = append(subs, at)
	}
	if len(subs) == 0 {
		return &Empty{}, nil
	}
	if len(subs) == 1 {
		return subs[0], nil
	}
	return &Concat{Subs: subs}, nil
}

func (p *parser) skipExtended() {
	if !p.nf.X {
		return
	}
	for {
		r, w := p.peekRune()
		if w == 0 {
			return
		}
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' {
			p.pos += w
			continue
		}
		if r == '#' {
			for {
				r2, w2 := p.peekRune()
				if w2 == 0 || r2 == '\n' {
					break
				}
				p.pos += w2
			}
			continue
		}
		return
	}
}

// parseQuantifiers applies *,+,?,{} plus lazy/possessive suffixes.
func (p *parser) parseQuantifiers(at Node) (Node, error) {
	applied := false
	for {
		p.skipExtended()
		c, ok := p.peekByte()
		if !ok {
			break
		}
		var min, max int
		switch c {
		case '*':
			p.nextByte()
			min, max = 0, -1
		case '+':
			p.nextByte()
			min, max = 1, -1
		case '?':
			p.nextByte()
			min, max = 0, 1
		case '{':
			save := p.pos
			p.nextByte()
			mn, mx, ok2 := p.parseBrace()
			if !ok2 {
				p.pos = save
				return at, nil // literal '{' handled later as normal atom
			}
			min, max = mn, mx
		default:
			return at, nil
		}
		if applied {
			return nil, p.errf(p.pos, "multiple repeat")
		}
		lazy := p.nf.U
		if nc, ok2 := p.peekByte(); ok2 {
			switch nc {
			case '?':
				p.nextByte()
				lazy = !lazy
			case '+':
				p.nextByte()
				applied = true
				at = &Repeat{Sub: at, Min: min, Max: max, Lazy: lazy, Possessive: true}
				continue
			}
		}
		at = &Repeat{Sub: at, Min: min, Max: max, Lazy: lazy}
		applied = true
	}
	return at, nil
}

// parseBrace parses "{n}", "{n,}", "{,m}", "{n,m}" after '{' consumed.
func (p *parser) parseBrace() (mn, mx int, ok bool) {
	readNum := func() (int, bool) {
		start := p.pos
		for {
			c, okc := p.peekByte()
			if !okc || c < '0' || c > '9' {
				break
			}
			p.nextByte()
		}
		if p.pos == start {
			return 0, false
		}
		v, err := strconv.Atoi(p.src[start:p.pos])
		if err != nil || v > 100000 {
			return 0, false
		}
		return v, true
	}
	c, _ := p.peekByte()
	if c == ',' {
		mn = 0
	} else {
		v, hasMin := readNum()
		if !hasMin {
			return 0, 0, false
		}
		mn = v
	}
	c, okc := p.peekByte()
	if !okc {
		return 0, 0, false
	}
	if c == '}' {
		p.nextByte()
		return mn, mn, true
	}
	if c != ',' {
		return 0, 0, false
	}
	p.nextByte()
	c, okc = p.peekByte()
	if !okc {
		return 0, 0, false
	}
	if c == '}' {
		p.nextByte()
		return mn, -1, true
	}
	mxv, hasMax := readNum()
	if !hasMax {
		return 0, 0, false
	}
	c, okc = p.peekByte()
	if !okc || c != '}' {
		return 0, 0, false
	}
	p.nextByte()
	if mxv < mn {
		return 0, 0, false
	}
	return mn, mxv, true
}

func (p *parser) parseAtom() (Node, error) {
	c, _ := p.peekByte()
	switch c {
	case '(':
		return p.parseGroup()
	case '[':
		return p.parseClass()
	case '.':
		p.nextByte()
		return &Any{DotAll: p.nf.S}, nil
	case '^':
		p.nextByte()
		return &Anchor{Kind: Bol, Multiline: p.nf.M}, nil
	case '$':
		p.nextByte()
		return &Anchor{Kind: Eol, Multiline: p.nf.M}, nil
	case '\\':
		return p.parseEscape(false)
	case '*', '+', '?':
		return nil, p.errf(p.pos, "nothing to repeat")
	default:
		r := p.nextRune()
		return &Lit{R: r, CI: p.nf.I}, nil
	}
}

// parseGroup handles every "(..." form; '(' already consumed by caller? No:
// called with '(' pending; we consume it.
func (p *parser) parseGroup() (Node, error) {
	openPos := p.pos
	p.nextByte() // '('

	if c, ok := p.peekByte(); ok && c == '?' {
		p.nextByte() // '?'
		nc, ok := p.peekByte()
		if !ok {
			return nil, p.errf(openPos, "unterminated group")
		}
		switch {
		case nc == ':':
			p.nextByte()
			sub, err := p.groupBody(openPos)
			if err != nil {
				return nil, err
			}
			return &Group{Idx: -1, Sub: sub}, nil
		case nc == '>':
			p.nextByte()
			sub, err := p.groupBody(openPos)
			if err != nil {
				return nil, err
			}
			return &Atomic{Sub: sub}, nil
		case nc == '=':
			p.nextByte()
			sub, err := p.groupBody(openPos)
			if err != nil {
				return nil, err
			}
			return &Look{Dir: Ahead, Sub: sub}, nil
		case nc == '!':
			p.nextByte()
			sub, err := p.groupBody(openPos)
			if err != nil {
				return nil, err
			}
			return &Look{Dir: Ahead, Neg: true, Sub: sub}, nil
		case nc == '#':
			for {
				c2, ok2 := p.peekByte()
				if !ok2 {
					return nil, p.errf(openPos, "unterminated comment")
				}
				p.nextByte()
				if c2 == ')' {
					return &Empty{}, nil
				}
			}
		case nc == '*':
			return nil, p.errf(p.pos, "(*VERB) constructs not supported")
		case nc == 'P':
			p.nextByte()
			c3, ok3 := p.peekByte()
			if !ok3 {
				return nil, p.errf(openPos, "unterminated group")
			}
			switch c3 {
			case '<':
				p.nextByte()
			case '=', '!':
				p.nextByte()
				sub, err := p.groupBody(openPos)
				if err != nil {
					return nil, err
				}
				return &Look{Dir: Behind, Neg: c3 == '!', Sub: sub}, nil
			default:
				return nil, p.errf(p.pos, `expected "<", "=" or "!" after (?P`)
			}
			name, err := p.readName('>', openPos)
			if err != nil {
				return nil, err
			}
			return p.namedGroup(name, openPos)
		case nc == '<':
			p.nextByte()
			c3, ok3 := p.peekByte()
			if !ok3 {
				return nil, p.errf(openPos, "unterminated group")
			}
			switch c3 {
			case '=', '!':
				p.nextByte()
				sub, err := p.groupBody(openPos)
				if err != nil {
					return nil, err
				}
				return &Look{Dir: Behind, Neg: c3 == '!', Sub: sub}, nil
			default:
				name, err := p.readName('>', openPos)
				if err != nil {
					return nil, err
				}
				return p.namedGroup(name, openPos)
			}
		case nc == '\'':
			p.nextByte()
			name, err := p.readName('\'', openPos)
			if err != nil {
				return nil, err
			}
			return p.namedGroup(name, openPos)
		case nc == '(':
			p.nextByte()
			return p.parseConditional(openPos)
		default:
			return p.parseFlagGroup(openPos)
		}
	}

	// plain capturing group
	idx := p.numGroups + 1
	p.numGroups++
	sub, err := p.groupBodyCapture(idx, openPos)
	if err != nil {
		return nil, err
	}
	return &Group{Idx: idx, Sub: sub}, nil
}

func (p *parser) namedGroup(name string, openPos int) (Node, error) {
	if _, dup := p.names[name]; dup {
		return nil, p.errf(openPos, "duplicate group name %q", name)
	}
	idx := p.numGroups + 1
	p.numGroups++
	p.names[name] = idx
	sub, err := p.groupBodyCapture(idx, openPos)
	if err != nil {
		return nil, err
	}
	return &Group{Idx: idx, Name: name, Sub: sub}, nil
}

// groupBody parses non-capturing contents with flag scoping, consuming ')'.
func (p *parser) groupBody(openPos int) (Node, error) {
	saved := p.nf
	sub, err := p.parseAlternate(false)
	if err != nil {
		return nil, err
	}
	p.nf = saved
	if err := p.expectClose(); err != nil {
		return nil, err
	}
	_ = openPos
	return sub, nil
}

func (p *parser) groupBodyCapture(idx, openPos int) (Node, error) {
	sub, err := p.groupBody(openPos)
	if err != nil {
		return nil, err
	}
	return sub, nil
}

func (p *parser) expectClose() error {
	c, ok := p.peekByte()
	if !ok || c != ')' {
		return p.errf(p.pos, "missing closing parenthesis")
	}
	p.nextByte()
	return nil
}

func (p *parser) readName(closer byte, openPos int) (string, error) {
	var sb strings.Builder
	for {
		c, ok := p.peekByte()
		if !ok {
			return "", p.errf(openPos, "unterminated group name")
		}
		if c == closer {
			p.nextByte()
			break
		}
		sb.WriteByte(c)
		p.nextByte()
	}
	n := sb.String()
	if n == "" {
		return "", p.errf(openPos, "empty group name")
	}
	return n, nil
}

// parseFlagGroup handles (?imsxU-imsxU) and (?imsxU:...)
func (p *parser) parseFlagGroup(openPos int) (Node, error) {
	on := true
	f := Flags{}
	clear := Flags{}
	seen := false
	for {
		c, ok := p.peekByte()
		if !ok {
			return nil, p.errf(openPos, "unterminated flag group")
		}
		switch c {
		case 'i':
			if on {
				f.I = true
			} else {
				clear.I = true
			}
		case 'm':
			if on {
				f.M = true
			} else {
				clear.M = true
			}
		case 's':
			if on {
				f.S = true
			} else {
				clear.S = true
			}
		case 'x':
			if on {
				f.X = true
			} else {
				clear.X = true
			}
		case 'U':
			if on {
				f.U = true
			} else {
				clear.U = true
			}
		case '-':
			if !on {
				return nil, p.errf(p.pos, "double flag negation")
			}
			on = false
		case ':', ')':
			goto done
		default:
			return nil, p.errf(p.pos, "unknown flag %q", string(rune(c)))
		}
		seen = true
		p.nextByte()
	}
done:
	if !seen {
		return nil, p.errf(openPos, "empty flag specification")
	}
	// validate no duplicates like ii
	apply := func(dst *Flags) {
		if f.I {
			dst.I = true
		}
		if clear.I {
			dst.I = false
		}
		if f.M {
			dst.M = true
		}
		if clear.M {
			dst.M = false
		}
		if f.S {
			dst.S = true
		}
		if clear.S {
			dst.S = false
		}
		if f.X {
			dst.X = true
		}
		if clear.X {
			dst.X = false
		}
		if f.U {
			dst.U = true
		}
		if clear.U {
			dst.U = false
		}
	}
	c, _ := p.peekByte()
	if c == ':' {
		p.nextByte()
		saved := p.nf
		apply(&p.nf)
		p.sawFlags.I = p.sawFlags.I || f.I
		p.sawFlags.M = p.sawFlags.M || f.M
		p.sawFlags.S = p.sawFlags.S || f.S
		p.sawFlags.U = p.sawFlags.U || f.U
		sub, err := p.parseAlternate(false)
		if err != nil {
			return nil, err
		}
		p.nf = saved
		if err := p.expectClose(); err != nil {
			return nil, err
		}
		return &Group{Idx: -1, Sub: sub}, nil
	}
	if c != ')' {
		return nil, p.errf(p.pos, "expected ':' or ')'")
	}
	p.nextByte()
	apply(&p.nf) // persists until end of enclosing group
	p.sawFlags.I = p.sawFlags.I || f.I
	p.sawFlags.M = p.sawFlags.M || f.M
	p.sawFlags.S = p.sawFlags.S || f.S
	p.sawFlags.U = p.sawFlags.U || f.U
	return &Empty{}, nil
}

// groupBodyScoped is unused; flag-scoped bodies are parsed inline in
// parseFlagGroup so that flag restoration wraps the body exactly.
func (p *parser) groupBodyScoped(openPos int) (Node, error) {
	sub, err := p.parseAlternate(false)
	if err != nil {
		return nil, err
	}
	if err := p.expectClose(); err != nil {
		return nil, err
	}
	_ = openPos
	return sub, nil
}

var _ = (*parser).groupBodyScoped

// parseConditional handles (?(N)...), (?('name')...), (?(<name>)...),
// (?(?=..)..), (?(?<=..)..), (?(?!..)..), (?(?<!..)..).
// Called with the '(' of "?(" already consumed.
func (p *parser) parseConditional(openPos int) (Node, error) {
	c, ok := p.peekByte()
	if !ok {
		return nil, p.errf(openPos, "unterminated conditional")
	}
	switch {
	case c == '?':
		// assertion condition: (?(?=..)..), (?(?!..)..), (?(?<=..)..), (?(?<!..)..)
		p.nextByte()
		c3, ok3 := p.peekByte()
		if !ok3 {
			return nil, p.errf(p.pos, "unterminated conditional")
		}
		switch c3 {
		case '=', '!':
			p.nextByte()
			sub, err := p.groupBody(openPos)
			if err != nil {
				return nil, err
			}
			return p.conditionalTail(&Look{Dir: Ahead, Neg: c3 == '!', Sub: sub}, -1, "", openPos)
		case '<':
			c4, ok4 := p.peekByteAt(1)
			if !ok4 || (c4 != '=' && c4 != '!') {
				return nil, p.errf(p.pos, "bad conditional assertion")
			}
			p.nextByte() // '<'
			p.nextByte() // '=' or '!'
			sub, err := p.groupBody(openPos)
			if err != nil {
				return nil, err
			}
			return p.conditionalTail(&Look{Dir: Behind, Neg: c4 == '!', Sub: sub}, -1, "", openPos)
		default:
			return nil, p.errf(p.pos, "unsupported conditional condition")
		}
	case c >= '0' && c <= '9':
		start := p.pos
		for {
			c2, ok2 := p.peekByte()
			if !ok2 || c2 < '0' || c2 > '9' {
				break
			}
			p.nextByte()
		}
		body := p.src[start:p.pos]
		n, err := strconv.Atoi(body)
		if err != nil || n < 1 {
			return nil, p.errf(start, "bad conditional group number %q", body)
		}
		if err := p.expectClose(); err != nil {
			return nil, err
		}
		return p.conditionalTail(nil, n, "", openPos)
	case c == '\'':
		p.nextByte()
		name, err := p.readName('\'', openPos)
		if err != nil {
			return nil, err
		}
		if err := p.expectClose(); err != nil {
			return nil, err
		}
		return p.namedCond(name, openPos)
	case c == '<':
		c3, ok3 := p.peekByteAt(1)
		if !ok3 {
			return nil, p.errf(p.pos, "unterminated conditional")
		}
		if c3 == '=' || c3 == '!' {
			p.nextByte() // '<'
			p.nextByte() // = or !
			sub, err := p.groupBody(openPos)
			if err != nil {
				return nil, err
			}
			return p.conditionalTail(&Look{Dir: Behind, Neg: c3 == '!', Sub: sub}, -1, "", openPos)
		}
		p.nextByte()
		name, err := p.readName('>', openPos)
		if err != nil {
			return nil, err
		}
		if err := p.expectClose(); err != nil {
			return nil, err
		}
		return p.namedCond(name, openPos)
	case c == '=' || c == '!':
		p.nextByte()
		sub, err := p.groupBody(openPos)
		if err != nil {
			return nil, err
		}
		return p.conditionalTail(&Look{Dir: Ahead, Neg: c == '!', Sub: sub}, -1, "", openPos)
	default:
		if isNameByte(c) {
			start := p.pos
			for {
				c2, ok2 := p.peekByte()
				if !ok2 || !isNameByte(c2) {
					break
				}
				p.nextByte()
			}
			name := p.src[start:p.pos]
			if err := p.expectClose(); err != nil {
				return nil, err
			}
			return p.namedCond(name, openPos)
		}
		return nil, p.errf(p.pos, "unsupported conditional condition")
	}
}

func isNameByte(b byte) bool {
	return b == '_' || isWordByte(b)
}

func (p *parser) namedCond(name string, openPos int) (Node, error) {
	idx, ok := p.names[name]
	if !ok {
		return nil, p.errf(openPos, "conditional references unknown group %q", name)
	}
	return p.conditionalTail(nil, idx, name, openPos)
}

func (p *parser) conditionalTail(condLook *Look, num int, name string, openPos int) (Node, error) {
	yes, err := p.parseConcat(false)
	if err != nil {
		return nil, err
	}
	var no Node = &Empty{}
	c, ok := p.peekByte()
	if ok && c == '|' {
		p.nextByte()
		no, err = p.parseAlternate(false)
		if err != nil {
			return nil, err
		}
	}
	if err := p.expectClose(); err != nil {
		return nil, err
	}
	cd := &Cond{Num: -1, CondLook: condLook, Yes: yes, No: no}
	if condLook != nil {
		return cd, nil
	}
	if name != "" {
		idx, ok := p.names[name]
		if !ok {
			return nil, p.errf(openPos, "conditional references unknown group %q", name)
		}
		cd.Num = idx
		cd.Name = name
		return cd, nil
	}
	if num > p.numGroups {
		return nil, p.errf(openPos, "conditional references non-existent group %d", num)
	}
	cd.Num = num
	return cd, nil
}

// ---------- escapes ----------

func (p *parser) parseEscape(inClass bool) (Node, error) {
	escPos := p.pos
	p.nextByte() // '\\'
	c, ok := p.peekByte()
	if !ok {
		return nil, p.errf(escPos, "trailing backslash")
	}
	p.nextByte()

	switch c {
	case 'd', 'D', 'w', 'W', 's', 'S', 'h', 'H', 'v', 'V':
		return shorthandClass(c), nil
	case 'p', 'P':
		pr, err := p.parseProp(c == 'P')
		if err != nil {
			return nil, err
		}
		return &Class{Props: []*uni.Prop{pr}}, nil
	}

	if inClass {
		r, err := p.escapeLiteral(c, escPos)
		if err != nil {
			return nil, err
		}
		return &Lit{R: r}, nil
	}

	switch c {
	case 'a':
		return p.lit(0x07), nil
	case 'e':
		return p.lit(0x1B), nil
	case 'f':
		return p.lit('\f'), nil
	case 'n':
		return p.lit('\n'), nil
	case 'r':
		return p.lit('\r'), nil
	case 't':
		return p.lit('\t'), nil
	case '0':
		return p.lit(0), nil
	case 'o':
		return p.parseOctal(escPos)
	case 'x':
		r, err := p.parseHexRune(escPos)
		if err != nil {
			return nil, err
		}
		return p.lit(r), nil
	case 'u':
		v := 0
		for i := 0; i < 4; i++ {
			c2, ok2 := p.peekByte()
			if !ok2 {
				return nil, p.errf(escPos, "invalid \\u escape")
			}
			d := hexVal(c2)
			if d < 0 {
				return nil, p.errf(escPos, "invalid \\u escape")
			}
			v = v*16 + d
			p.nextByte()
		}
		if v >= 0xD800 && v <= 0xDFFF {
			return p.lit(0xFFFD), nil
		}
		return p.lit(rune(v)), nil
	case 'b':
		return &Anchor{Kind: WordB}, nil
	case 'B':
		return &Anchor{Kind: NotWordB}, nil
	case 'A':
		return &Anchor{Kind: Bot}, nil
	case 'z':
		return &Anchor{Kind: Eot}, nil
	case 'Z':
		return &Anchor{Kind: EotNL}, nil
	case 'X':
		return &Grapheme{}, nil
	case 'R':
		return &NewlineSeq{}, nil
	case 'G':
		return nil, p.errf(escPos, "\\G not supported")
	case 'K':
		return nil, p.errf(escPos, "\\K not supported")
	case 'Q':
		return p.parseQuoted(escPos)
	case 'k':
		return p.parseNamedRef(escPos)
	case 'g':
		return p.parseGRef(escPos)
	}

	if c >= '1' && c <= '9' {
		num := int(c - '0')
		for {
			c2, ok2 := p.peekByte()
			if !ok2 || c2 < '0' || c2 > '9' {
				break
			}
			next := num*10 + int(c2-'0')
			if next > p.numGroups {
				break
			}
			num = next
			p.nextByte()
		}
		if num > p.numGroups || num == 0 {
			return nil, p.errf(escPos, "reference to non-existent subpattern")
		}
		return &Backref{Idx: num, CI: p.nf.I}, nil
	}

	if c < 0x80 && !isWordByte(c) {
		return p.lit(rune(c)), nil
	}
	return nil, p.errf(escPos, "unrecognized escape \\%c", c)
}

func (p *parser) lit(r rune) *Lit {
	return &Lit{R: r, CI: p.nf.I}
}

func (p *parser) parseQuoted(escPos int) (Node, error) {
	var subs []Node
	for {
		r, w := p.peekRune()
		if w == 0 {
			return nil, p.errf(escPos, "unterminated \\Q")
		}
		if r == '\\' && p.pos+1 < len(p.src) && p.src[p.pos+1] == 'E' {
			p.pos += 2
			break
		}
		p.pos += w
		subs = append(subs, &Lit{R: r})
	}
	if len(subs) == 0 {
		return &Empty{}, nil
	}
	return &Concat{Subs: subs}, nil
}

func (p *parser) parseNamedRef(escPos int) (Node, error) {
	c, ok := p.peekByte()
	if !ok || (c != '<' && c != '\'') {
		return nil, p.errf(escPos, "malformed \\k reference")
	}
	p.nextByte()
	closer := byte('>')
	if c == '\'' {
		closer = '\''
	}
	name, err := p.readName(closer, escPos)
	if err != nil {
		return nil, err
	}
	idx, ok := p.names[name]
	if !ok {
		return nil, p.errf(escPos, "reference to non-existent named group %q", name)
	}
	return &Backref{Idx: idx, Name: name, CI: p.nf.I}, nil
}

func (p *parser) parseGRef(escPos int) (Node, error) {
	c, ok := p.peekByte()
	if !ok {
		return nil, p.errf(escPos, "malformed \\g")
	}
	var body string
	if c == '{' {
		p.nextByte()
		start := p.pos
		for {
			c3, ok3 := p.peekByte()
			if !ok3 {
				return nil, p.errf(escPos, "unterminated \\g{")
			}
			if c3 == '}' {
				break
			}
			p.nextByte()
		}
		body = p.src[start:p.pos]
		p.nextByte()
	} else if c >= '0' && c <= '9' {
		start := p.pos
		for {
			c3, ok3 := p.peekByte()
			if !ok3 || c3 < '0' || c3 > '9' {
				break
			}
			p.nextByte()
		}
		body = p.src[start:p.pos]
	} else {
		return nil, p.errf(escPos, "malformed \\g")
	}
	if strings.HasPrefix(body, "-") || strings.HasPrefix(body, "+") {
		return nil, p.errf(escPos, "relative \\g references not supported")
	}
	if v, err := strconv.Atoi(body); err == nil {
		if v < 1 || v > p.numGroups {
			return nil, p.errf(escPos, "reference to non-existent subpattern")
		}
		return &Backref{Idx: v, CI: p.nf.I}, nil
	}
	idx, ok := p.names[body]
	if !ok {
		return nil, p.errf(escPos, "reference to non-existent named group %q", body)
	}
	return &Backref{Idx: idx, Name: body, CI: p.nf.I}, nil
}

func (p *parser) parseOctal(escPos int) (Node, error) {
	c, ok := p.peekByte()
	if !ok || c != '{' {
		return nil, p.errf(escPos, "\\o requires braces")
	}
	p.nextByte()
	start := p.pos
	for {
		c3, ok3 := p.peekByte()
		if !ok3 {
			return nil, p.errf(escPos, "unterminated \\o{")
		}
		if c3 == '}' {
			break
		}
		p.nextByte()
	}
	body := p.src[start:p.pos]
	p.nextByte()
	v, err := strconv.ParseUint(body, 8, 32)
	if err != nil || v > 0x10FFFF {
		return nil, p.errf(escPos, "invalid octal escape \\o{%s}", body)
	}
	return p.lit(rune(v)), nil
}

func (p *parser) parseHexRune(escPos int) (rune, error) {
	c, ok := p.peekByte()
	if !ok {
		return 0, p.errf(escPos, "invalid \\x escape")
	}
	if c == '{' {
		p.nextByte()
		start := p.pos
		for {
			c3, ok3 := p.peekByte()
			if !ok3 {
				return 0, p.errf(escPos, "unterminated \\x{")
			}
			if c3 == '}' {
				break
			}
			p.nextByte()
		}
		body := p.src[start:p.pos]
		p.nextByte()
		v, err := strconv.ParseUint(body, 16, 32)
		if err != nil || v > 0x10FFFF {
			return 0, p.errf(escPos, "invalid hex escape \\x{%s}", body)
		}
		return rune(v), nil
	}
	v := 0
	n := 0
	for n < 2 {
		c2, ok2 := p.peekByte()
		if !ok2 {
			break
		}
		d := hexVal(c2)
		if d < 0 {
			break
		}
		v = v*16 + d
		p.nextByte()
		n++
	}
	if n == 0 {
		return 0, p.errf(escPos, "invalid \\x escape")
	}
	return rune(v), nil
}

func (p *parser) escapeLiteral(c byte, escPos int) (rune, error) {
	switch c {
	case 'a':
		return 0x07, nil
	case 'e':
		return 0x1B, nil
	case 'f':
		return '\f', nil
	case 'n':
		return '\n', nil
	case 'r':
		return '\r', nil
	case 't':
		return '\t', nil
	case '0':
		return 0, nil
	case 'b':
		return 0x08, nil
	case 'x':
		return p.parseHexRune(escPos)
	case 'o':
		r, err := p.parseOctal(escPos)
		if err != nil {
			return 0, err
		}
		return r.(*Lit).R, nil
	case 'u':
		v := 0
		for i := 0; i < 4; i++ {
			c2, ok2 := p.peekByte()
			if !ok2 {
				return 0, p.errf(escPos, "invalid \\u escape")
			}
			d := hexVal(c2)
			if d < 0 {
				return 0, p.errf(escPos, "invalid \\u escape")
			}
			v = v*16 + d
			p.nextByte()
		}
		return rune(v), nil
	}
	if c < 0x80 && !isWordByte(c) {
		return rune(c), nil
	}
	return 0, p.errf(escPos, "unrecognized escape in class \\%c", c)
}

func (p *parser) parseProp(negate bool) (*uni.Prop, error) {
	c, ok := p.peekByte()
	if !ok {
		return nil, p.errf(p.pos, "expected property after \\p")
	}
	if c != '{' {
		p.nextByte()
		pr, err := uni.PropByName(string(rune(c)))
		if err != nil {
			return nil, p.errf(p.pos, "%v", err)
		}
		return maybeNegate(pr, negate), nil
	}
	p.nextByte()
	start := p.pos
	for {
		c2, ok2 := p.peekByte()
		if !ok2 {
			return nil, p.errf(start, "unterminated property name")
		}
		if c2 == '}' {
			break
		}
		p.nextByte()
	}
	body := p.src[start:p.pos]
	p.nextByte()
	name := body
	if strings.HasPrefix(name, "^") {
		name = name[1:]
		negate = !negate
	}
	pr, err := uni.PropByName(name)
	if err != nil {
		return nil, p.errf(start, "%v", err)
	}
	return maybeNegate(pr, negate), nil
}

func maybeNegate(pr *uni.Prop, neg bool) *uni.Prop {
	if !neg {
		return pr
	}
	base := pr
	return &uni.Prop{Name: "^" + base.Name, Fn: func(r rune) bool { return !base.Fn(r) }}
}

func isWordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func shorthandClass(c byte) *Class {
	mk := func(rs [][2]rune) *Class { return &Class{Ranges: rs} }
	neg := func(rs [][2]rune) *Class { return &Class{Ranges: rs, Negate: true} }
	switch c {
	case 'd':
		return mk([][2]rune{{'0', '9'}})
	case 'D':
		return neg([][2]rune{{'0', '9'}})
	case 'w':
		return mk([][2]rune{{'0', '9'}, {'A', 'Z'}, {'_', '_'}, {'a', 'z'}})
	case 'W':
		return neg([][2]rune{{'0', '9'}, {'A', 'Z'}, {'_', '_'}, {'a', 'z'}})
	case 's':
		return mk([][2]rune{{'\t', '\n'}, {'\v', '\r'}, {' ', ' '}})
	case 'S':
		return neg([][2]rune{{'\t', '\n'}, {'\v', '\r'}, {' ', ' '}})
	case 'h':
		return mk([][2]rune{{'\t', '\t'}, {' ', ' '}})
	case 'H':
		return neg([][2]rune{{'\t', '\t'}, {' ', ' '}})
	case 'v':
		return mk([][2]rune{{'\n', '\n'}, {'\v', '\r'}})
	case 'V':
		return neg([][2]rune{{'\n', '\n'}, {'\v', '\r'}})
	}
	panic("unreachable")
}

// ---------- classes ----------

func (p *parser) parseClass() (Node, error) {
	openPos := p.pos
	p.nextByte() // '['
	cls := &Class{}
	c, ok := p.peekByte()
	if ok && c == '^' {
		cls.Negate = true
		p.nextByte()
	}
	first := true
	for {
		c, ok = p.peekByte()
		if !ok {
			return nil, p.errf(openPos, "unterminated character class")
		}
		if c == ']' && !first {
			p.nextByte()
			cls.CI = p.nf.I
			return cls, nil
		}
		first = false

		if c == '[' && p.pos+1 < len(p.src) && p.src[p.pos+1] == ':' {
			if end := strings.Index(p.src[p.pos+2:], ":]"); end >= 0 {
				name := p.src[p.pos+2 : p.pos+2+end]
				neg := strings.HasPrefix(name, "^")
				if neg {
					name = name[1:]
				}
				pr, err := posixClassName(name)
				if err != nil {
					return nil, p.errf(p.pos, "%v", err)
				}
				cls.Props = append(cls.Props, maybeNegate(pr, neg))
				p.pos += 2 + end + 2
				continue
			}
		}

		if c == '\\' {
			sub, err := p.parseEscape(true)
			if err != nil {
				return nil, err
			}
			switch t := sub.(type) {
			case *Class:
				if t.Negate && len(t.Props) == 0 {
					cls.Ranges = append(cls.Ranges, complement(t.Ranges)...)
				} else {
					cls.Ranges = append(cls.Ranges, t.Ranges...)
					cls.Props = append(cls.Props, t.Props...)
				}
			case *Lit:
				if err := p.classItemRange(cls, t.R); err != nil {
					return nil, err
				}
			}
			continue
		}

		r := p.nextRune()
		if err := p.classItemRange(cls, r); err != nil {
			return nil, err
		}
	}
}

func (p *parser) classItemRange(cls *Class, r rune) error {
	c, ok := p.peekByte()
	if ok && c == '-' {
		c2, ok2 := p.peekByteAt(1)
		if ok2 && c2 != ']' {
			p.nextByte() // '-'
			if c2 == '\\' {
				sub, err := p.parseEscape(true)
				if err != nil {
					return err
				}
				lit, isLit := sub.(*Lit)
				if !isLit {
					return p.errf(p.pos, "invalid range endpoint")
				}
				if lit.R < r {
					return p.errf(p.pos, "range out of order in character class")
				}
				cls.Ranges = append(cls.Ranges, [2]rune{r, lit.R})
				return nil
			}
			r2, w := p.peekRune()
			if w == 0 {
				return p.errf(p.pos, "unterminated character class")
			}
			p.pos += w
			if r2 < r {
				return p.errf(p.pos, "range out of order in character class")
			}
			cls.Ranges = append(cls.Ranges, [2]rune{r, r2})
			return nil
		}
	}
	cls.Ranges = append(cls.Ranges, [2]rune{r, r})
	return nil
}

func complement(rs [][2]rune) [][2]rune {
	const maxR = rune(0x10FFFF)
	sorted := append([][2]rune(nil), rs...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j][0] < sorted[j-1][0]; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	var out [][2]rune
	prev := rune(-1)
	for _, rg := range sorted {
		if rg[0] > prev+1 {
			out = append(out, [2]rune{prev + 1, rg[0] - 1})
		}
		if rg[1] > prev {
			prev = rg[1]
		}
	}
	if prev < maxR {
		out = append(out, [2]rune{prev + 1, maxR})
	}
	return out
}

func posixClassName(name string) (*uni.Prop, error) {
	key := normalizeLower(name)
	switch key {
	case "alnum":
		return uni.PropByName("Nd")
	case "alpha":
		return uni.PropByName("L")
	case "ascii":
		return uni.PropByName("ASCII")
	case "blank":
		return &uni.Prop{Name: "Blank", Fn: func(r rune) bool { return r == ' ' || r == '\t' }}, nil
	case "cntrl":
		return uni.PropByName("Cc")
	case "digit":
		return uni.PropByName("Nd")
	case "graph":
		return &uni.Prop{Name: "Graph", Fn: func(r rune) bool { return r > 0x20 && r < 0x7F }}, nil
	case "lower":
		return uni.PropByName("Ll")
	case "print":
		return &uni.Prop{Name: "Print", Fn: func(r rune) bool { return r >= 0x20 && r < 0x7F }}, nil
	case "punct":
		return &uni.Prop{Name: "Punct", Fn: func(r rune) bool {
			return (r >= '!' && r <= '/') || (r >= ':' && r <= '@') ||
				(r >= '[' && r <= '`') || (r >= '{' && r <= '~')
		}}, nil
	case "space":
		return &uni.Prop{Name: "Space", Fn: func(r rune) bool { return r == ' ' || (r >= '\t' && r <= '\r') }}, nil
	case "upper":
		return uni.PropByName("Lu")
	case "word":
		return &uni.Prop{Name: "Word", Fn: func(r rune) bool {
			return r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		}}, nil
	case "xdigit":
		return &uni.Prop{Name: "Xdigit", Fn: func(r rune) bool {
			return (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
		}}, nil
	}
	return nil, fmt.Errorf("unknown POSIX class [:%s:]", name)
}

func normalizeLower(s string) string {
	out := []byte(s)
	for i := range out {
		if out[i] >= 'A' && out[i] <= 'Z' {
			out[i] += 'a' - 'A'
		}
	}
	return string(out)
}
