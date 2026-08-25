package engine

import (
	"fmt"
	"testing"

	"oxregex/internal/syntax"
)

func TestEmptyScan(t *testing.T) {
	for _, pat := range []string{`x?`, `\x{263a}?`, `a`, `a?`} {
		re, _ := Compile(pat, syntax.Flags{}, Options{})
		m, f, e := re.Find([]byte("0y_y"))
		fmt.Printf("%-12q useFilter=%v found=%v m=%v err=%v\n", pat, re.Prog.UseFilter, f, m, e)
	}
}
