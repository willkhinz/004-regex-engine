// Package harness implements the verification tooling: a structured
// pattern/input generator, the differential fuzzer against the independent
// oracle, and the benchmark corpora.
package harness

import (
	"fmt"
	"math/rand"
	"strings"

	"oxregex/internal/syntax"
)

// GenConfig controls random pattern generation.
type GenConfig struct {
	MaxNodes    int
	MaxDepth    int
	BackrefProb float64
	LookProb    float64
	AtomicProb  float64
	CondProb    float64
	FlagProb    float64
	UnicodeProb float64
}

var defaultGen = GenConfig{
	MaxNodes: 26, MaxDepth: 5,
	BackrefProb: 0.10, LookProb: 0.12, AtomicProb: 0.06,
	CondProb: 0.05, FlagProb: 0.08, UnicodeProb: 0.10,
}

type patGen struct {
	r       *rand.Rand
	cfg     GenConfig
	nodes   int
	groups  int
	names   []string // named groups defined so far
	nameSet map[string]bool
	nextID  int
}

// GenPattern emits a random syntactically valid pattern string.
func GenPattern(r *rand.Rand, cfg *GenConfig) string {
	if cfg == nil {
		c := defaultGen
		cfg = &c
	}
	g := &patGen{r: r, cfg: *cfg, nameSet: map[string]bool{}}
	s := g.alternate(true)
	return s
}

func (g *patGen) alternate(top bool) string {
	var parts []string
	n := 1
	if g.r.Intn(4) == 0 {
		n = 2
	}
	if g.r.Intn(20) == 0 {
		n = 3
	}
	for i := 0; i < n; i++ {
		parts = append(parts, g.concat())
	}
	s := strings.Join(parts, "|")
	if top && g.r.Intn(15) == 0 {
		// leading global flags
		fl := []string{"(?i)", "(?s)", "(?m)", "(?U)", "(?is)", "(?im)"}
		s = fl[g.r.Intn(len(fl))] + s
	}
	return s
}

func (g *patGen) concat() string {
	var sb strings.Builder
	n := 1 + g.r.Intn(4)
	for i := 0; i < n && g.nodes < g.cfg.MaxNodes; i++ {
		sb.WriteString(g.atom())
	}
	if sb.Len() == 0 {
		sb.WriteString("a")
	}
	return sb.String()
}

var litAlphabet = []rune("abcxy01_ .")
var uniLiterals = []rune("éΩ中😀ßﬀ")

func (g *patGen) literal() string {
	var r rune
	if g.r.Float64() < g.cfg.UnicodeProb {
		r = uniLiterals[g.r.Intn(len(uniLiterals))]
	} else {
		r = litAlphabet[g.r.Intn(len(litAlphabet))]
	}
	switch r {
	case ' ', '.':
		if g.r.Intn(2) == 0 {
			return `\` + string(r)
		}
	}
	return string(r)
}

func (g *patGen) classItem() string {
	switch g.r.Intn(10) {
	case 0:
		return `\d`
	case 1:
		return `\w`
	case 2:
		return `\s`
	case 3:
		return `[a-c]`
	case 4:
		return `x-z`
	case 5:
		return `\p{L}`
	case 6:
		return `\P{Nd}`
	case 7:
		return `[:alpha:]`
	case 8:
		return `\x41`
	default:
		return string(litAlphabet[g.r.Intn(len(litAlphabet))])
	}
}

func (g *patGen) classAtom() string {
	n := 1 + g.r.Intn(3)
	var sb strings.Builder
	sb.WriteString("[")
	if g.r.Intn(5) == 0 {
		sb.WriteString("^")
	}
	for i := 0; i < n; i++ {
		sb.WriteString(g.classItem())
	}
	sb.WriteString("]")
	return sb.String()
}

func (g *patGen) quantifier() string {
	base := []string{"*", "+", "?", "{2}", "{1,3}", "{0,2}", "{2,}"}[g.r.Intn(7)]
	switch g.r.Intn(6) {
	case 0:
		return base + "?"
	case 1:
		return base + "+"
	}
	return base
}

func (g *patGen) groupName() string {
	for i := 0; i < 50; i++ {
		n := fmt.Sprintf("g%d", g.nextID)
		g.nextID++
		if !g.nameSet[n] {
			g.nameSet[n] = true
			g.names = append(g.names, n)
			return n
		}
	}
	return ""
}

func (g *patGen) atom() string {
	g.nodes++
	roll := g.r.Float64()
	switch {
	case roll < 0.30:
		it := g.literal()
		if g.r.Intn(2) == 0 {
			it += g.quantifier()
		}
		return it
	case roll < 0.42:
		c := g.classAtom()
		if g.r.Intn(2) == 0 {
			c += g.quantifier()
		}
		return c
	case roll < 0.48:
		d := "."
		if g.r.Intn(3) == 0 {
			d += g.quantifier()
		}
		return d
	case roll < 0.54:
		a := []string{"^", "$", `\b`, `\B`, `\A`, `\z`, `\Z`}[g.r.Intn(7)]
		return a
	case roll < g.cfg.LookProb + 0.54:
		k := g.r.Intn(4)
		body := g.groupBody()
		switch k {
		case 0:
			return `(?=` + body + `)`
		case 1:
			return `(?!` + body + `)`
		case 2:
			return `(?<=` + body + `)`
		default:
			return `(?<!` + body + `)`
		}
	case roll < g.cfg.BackrefProb + 0.66 && g.groups > 0:
		idx := 1 + g.r.Intn(g.groups)
		if g.r.Intn(2) == 0 {
			return `\` + fmt.Sprint(idx)
		}
		if len(g.names) > 0 && g.r.Intn(2) == 0 {
			n := g.names[g.r.Intn(len(g.names))]
			return `\k<` + n + `>`
		}
		return `\g{` + fmt.Sprint(idx) + `}`
	case roll < g.cfg.AtomicProb + g.cfg.BackrefProb + 0.66:
		return `(?>` + g.groupBody() + `)` + maybePossessive(g)
	case roll < g.cfg.CondProb + g.cfg.AtomicProb + g.cfg.BackrefProb + 0.66 && g.groups > 0:
		yes := g.concat()
		no := ""
		if g.r.Intn(2) == 0 {
			no = "|" + g.concat()
		}
		return `(?(?=` + g.groupBody() + `)` + yes + no + `)`
	case roll < 0.80:
		// capturing group (possibly named)
		g.groups++
		body := g.groupBody()
		if g.r.Intn(3) == 0 {
			n := g.groupName()
			if n == "" {
				return `(` + body + `)`
			}
			return `(?<` + n + `>` + body + `)`
		}
		inner := body
		if g.r.Intn(2) == 0 {
			inner += g.quantifier()
		}
		return `(` + inner + `)`
	case roll < 0.88:
		return `(?:` + g.groupBody() + `)` + g.quantifier()
	case roll < 0.94:
		esc := []string{`\d`, `\w`, `\s`, `\S`, `\b`, `\R`, `\X`, `\p{Lu}`, `\p{Greek}`, `\Qab.c\E`, `\x{263a}`}[g.r.Intn(11)]
		if g.r.Intn(2) == 0 {
			esc += g.quantifier()
		}
		return esc
	default:
		fl := []string{"(?i:", "(?s:", "(?m:", "(?-i:", "(?U:"}[g.r.Intn(5)]
		return fl + g.groupBody() + ")"
	}
}

func maybePossessive(g *patGen) string {
	_ = g
	return ""
}

func (g *patGen) groupBody() string {
	if g.nodes >= g.cfg.MaxNodes || g.depthExceeded() {
		return g.literal()
	}
	return g.alternate(false)
}

var depthCounter = struct {
	m map[*patGen]int
}{m: map[*patGen]int{}}

func (g *patGen) depthExceeded() bool {
	// cheap depth proxy: nodes already bounded; allow nesting via recursion
	// limit tracked through nodes.
	return g.nodes > g.cfg.MaxNodes-3
}

// GenInput produces a random subject string.
func GenInput(r *rand.Rand) string {
	alphabet := []rune{'a', 'b', 'c', 'x', 'y', '0', '1', ' ', '.', '\n', 'é', '中', 'A', '_'}
	n := r.Intn(15)
	if r.Intn(25) == 0 {
		n = r.Intn(60)
	}
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteRune(alphabet[r.Intn(len(alphabet))])
	}
	return sb.String()
}

// ParseOK is used by the generator's self-check in tests.
func ParseOK(p string) bool {
	_, err := syntax.Parse(p)
	return err == nil
}
