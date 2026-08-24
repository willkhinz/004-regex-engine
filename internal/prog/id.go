package prog

import "sync/atomic"

var progIDCounter atomic.Int32

// AssignIDs gives every program (and nested look program) a unique id used
// in memoization keys.
func AssignIDs(p *Prog) {
	var walk func(*Prog)
	walk = func(q *Prog) {
		q.ID = progIDCounter.Add(1)
		for _, lp := range q.LookProgs {
			walk(lp)
		}
	}
	walk(p)
}
