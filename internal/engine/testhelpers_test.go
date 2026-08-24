package engine

import (
	"oxregex/internal/oracle"
	"oxregex/internal/syntax"
)

func oracleNew(ast *syntax.Ast) *oracle.Oracle {
	return oracle.New(ast)
}
