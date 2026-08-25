package engine

import (
	"fmt"
	"testing"

	"oxregex/internal/syntax"
)

func TestTrace(t *testing.T) {
	for _, pat := range []string{`(?=a)b`, `(?=a)(b)`, `a(?=b)`} {
		re, err := Compile(pat, syntax.Flags{}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		m, f, e := re.Find([]byte("ab"))
		fmt.Printf("%-12q found=%v m=%v err=%v\n", pat, f, m, e)
	}
}
