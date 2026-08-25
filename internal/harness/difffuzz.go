package harness

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"

	"oxregex/internal/engine"
	"oxregex/internal/oracle"
	"oxregex/internal/syntax"
)

// Mismatch describes one differential failure.
type Mismatch struct {
	Pattern  string `json:"pattern"`
	Input    string `json:"input"`
	Seed     uint64 `json:"seed"`
	Kind     string `json:"kind"`
	Engine   string `json:"engine_summary"`
	Oracle   string `json:"oracle_summary"`
	ErrText  string `json:"err,omitempty"`
	TierName string `json:"tier,omitempty"`
}

func summarizeMatch(m *engine.Match, in []byte) string {
	if m == nil {
		return "nil"
	}
	s := fmt.Sprintf("[b%d,%d)", m.Start, m.End)
	for i, g := range m.Groups {
		if g == nil {
			s += fmt.Sprintf(" g%d=nil", i)
		} else {
			s += fmt.Sprintf(" g%d=[%q]", i, in[g[0]:g[1]])
		}
	}
	return s
}

func oracleSpansToBytes(sp []int32, runes []rune) []int32 {
	offs := make([]int32, len(runes)+1)
	var x int32
	for i, r := range runes {
		offs[i] = x
		x += int32(len(string(r)))
	}
	offs[len(runes)] = x
	out := make([]int32, len(sp))
	for i := 0; i+1 < len(sp)+1 && i < len(sp); i++ {
		if sp[i] < 0 {
			out[i] = -1
		} else if int(sp[i]) < len(offs) {
			out[i] = offs[sp[i]]
		}
	}
	return out
}

// CompareCase runs one pattern/input pair through the engine and the oracle
// and returns a mismatch description or nil.
func CompareCase(pattern, input string) *Mismatch {
	ast, err := syntax.Parse(pattern)
	if err != nil {
		return &Mismatch{Pattern: pattern, Input: input, Kind: "parse", ErrText: err.Error()}
	}
	re, err := engine.Compile(pattern, syntax.Flags{}, engine.Options{})
	if err != nil {
		return &Mismatch{Pattern: pattern, Input: input, Kind: "compile", ErrText: err.Error()}
	}
	runes := []rune(input)
	b := []byte(input)

	m, found, err := re.Find(b)
	if err != nil {
		return &Mismatch{Pattern: pattern, Input: input, Kind: "engine-error",
			ErrText: err.Error(), TierName: re.Tier.String()}
	}
	orc := oracle.New(ast)
	sp := orc.Find(runes)

	if (sp != nil) != found {
		return &Mismatch{Pattern: pattern, Input: input, Kind: "found-disagree",
			Engine:   fmt.Sprint(found), Oracle: fmt.Sprint(sp != nil),
			TierName: re.Tier.String()}
	}
	if sp == nil && !found {
		return nil // both agree: no match
	}
	// compare spans + every group
	ob := oracleSpansToBytes(sp, runes)
	if ob[0] != int32(m.Start) || ob[1] != int32(m.End) {
		return &Mismatch{Pattern: pattern, Input: input, Kind: "span",
			Engine: summarizeMatch(m, b), Oracle: fmt.Sprintf("b%d,%d", ob[0], ob[1]),
			TierName: re.Tier.String()}
	}
	ng := ast.NumGroups
	for g := 1; g <= ng; g++ {
		os_, oe := ob[2*g], ob[2*g+1]
		eg := m.Groups[g]
		switch {
		case os_ < 0 && eg == nil:
			// both unset ✓
		case os_ >= 0 && eg != nil:
			if os_ != int32(eg[0]) || oe != int32(eg[1]) {
				return &Mismatch{Pattern: pattern, Input: input,
					Kind: fmt.Sprintf("group-%d", g),
					Engine: summarizeMatch(m, b),
					Oracle: fmt.Sprintf("g%d=b%d,%d %q", g, os_, oe,
						string([]rune(input)[sp[2*g]:sp[2*g+1]])),
					TierName: re.Tier.String()}
			}
		default:
			return &Mismatch{Pattern: pattern, Input: input,
				Kind: fmt.Sprintf("group-%d-setness", g),
				Engine: summarizeMatch(m, b),
				Oracle: fmt.Sprintf("g%d=%d,%d", g, os_, oe),
				TierName: re.Tier.String()}
		}
	}
	return nil
}

// DiffFuzz runs n random cases; returns mismatches (capped) and stats.
type FuzzStats struct {
	Cases      uint64
	Mismatches uint64
	Skipped    uint64
	Refusals   uint64
}

func DiffFuzz(n uint64, seed uint64, jobs int, dumpDir string, maxDumps int) (*FuzzStats, []Mismatch, error) {
	if jobs <= 0 {
		jobs = runtime.NumCPU()
	}
	var st FuzzStats
	var mu sync.Mutex
	var fails []Mismatch
	var dumped atomic.Int64

	var done atomic.Uint64
	stop := make(chan struct{})
	var wg sync.WaitGroup

	for w := 0; w < jobs; w++ {
		wg.Add(1)
		go func(wid int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(seed) + int64(wid)*1000003))
			for {
				select {
				case <-stop:
					return
				default:
				}
				if done.Load() >= n {
					return
				}
				pat := GenPattern(r, nil)
				in := GenInput(r)
				atomic.AddUint64(&st.Cases, 1)
				done.Add(1)
				mm := CompareCase(pat, in)
				if mm != nil {
					mm.Seed = seed
					atomic.AddUint64(&st.Mismatches, 1)
					mu.Lock()
					if len(fails) < 1000 {
						fails = append(fails, *mm)
					}
					mu.Unlock()
					if dumped.Load() < int64(maxDumps) {
						if dumped.Add(1) <= int64(maxDumps) {
							DumpCase(dumpDir, mm)
						}
					}
					if atomic.LoadUint64(&st.Mismatches) >= 50 {
						close(stop)
						return
					}
				}
				if mm != nil && mm.Kind == "refused" {
					atomic.AddUint64(&st.Refusals, 1)
				}
			}
		}(w)
	}
	wg.Wait()

	return &st, fails, nil
}

// DumpCase writes a failing case to disk for reproduction.
func DumpCase(dir string, m *Mismatch) {
	if dir == "" {
		return
	}
	_ = os.MkdirAll(dir, 0o755)
	name := filepath.Join(dir, fmt.Sprintf("case_%s_%d.json", sanitize(m.Pattern), m.Seed))
	f, err := os.Create(name)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "pattern: %q\ninput: %q\nkind: %s\nengine: %s\noracle: %s\nerr: %s\ntier: %s\n",
		m.Pattern, m.Input, m.Kind, m.Engine, m.Oracle, m.ErrText, m.TierName)
}

func sanitize(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return "case"
	}
	return string(out[:min(20, len(out))])
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
