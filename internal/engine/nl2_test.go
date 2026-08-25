package engine

import (
	"fmt"
	"testing"

	"oxregex/internal/prog"
	"oxregex/internal/syntax"
)

func TestDumpLook(t *testing.T) {
	pat := `(?=a)(b)`
	ast, _ := syntax.Parse(pat)
	feats := prog.Classify(ast.Root)
	p, err := prog.Compile(ast, feats)
	if err != nil {
		t.Fatal(err)
	}
	prog.AssignIDs(p)
	fmt.Println("root id", p.ID, "looks", len(p.LookProgs))
	var dump func(q *prog.Prog, d int)
	dump = func(q *prog.Prog, d int) {
		for i, in := range q.Insts {
			fmt.Printf("%*s%d: op=%v X1=%d X2=%d X3=%d R=%q look=%d\n", d*2, "", i, in.Op, in.X1, in.X2, in.X3, string(in.R), in.LookIdx)
		}
		for _, lp := range q.LookProgs {
			fmt.Printf("%*s-- look prog id=%d --\n", d*2, "", lp.ID)
			dump(lp, d+1)
		}
	}
	dump(p, 0)
}
