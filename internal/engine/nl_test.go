package engine

import (
	"fmt"
	"testing"

	"oxregex/internal/syntax"
)

func TestNestedLook(t *testing.T) {
	for _, pat := range []string{`(?=(?=a)a)b`, `(?:(?=a))(b)`, `(?(?=a)a|b)`, `x(?<=(?<=a))b`, `((?<=a))b`, `(?=a)(b)`} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					fmt.Printf("%-22q PANIC %v\n", pat, r)
				}
			}()
			re, err := Compile(pat, syntax.Flags{}, Options{})
			if err != nil {
				fmt.Printf("%-22q compile-err %v\n", pat, err)
				return
			}
			m, f, err := re.Find([]byte("ab"))
			fmt.Printf("%-22q found=%v m=%v err=%v\n", pat, f, m, err)
		}()
	}
}
