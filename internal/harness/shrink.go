package harness

// Shrink greedily deletes chunks from pattern and input while preserving
// the mismatch, producing a minimal reproducing case.
func Shrink(pattern, input string) (string, string) {
	curP, curI := pattern, input
	if CompareCase(curP, curI) == nil {
		return curP, curI // not a failing case to begin with
	}
	for _, size := range []int{64, 32, 16, 8, 4, 2, 1} {
		curP = delPass(curP, size, func(p string) bool {
			return p != "" && CompareCase(p, curI) != nil
		})
		curI = delPass(curI, size, func(i string) bool {
			return CompareCase(curP, i) != nil
		})
	}
	return curP, curI
}

// delPass repeatedly removes `chunk` runes while `keep` stays true.
func delPass(s string, chunk int, keep func(string) bool) string {
	for {
		rs := []rune(s)
		if len(rs) <= 1 {
			return s
		}
		deleted := false
		for start := 0; start < len(rs); start += chunk {
			end := start + chunk
			if end > len(rs) {
				end = len(rs)
			}
			cand := string(rs[:start]) + string(rs[end:])
			if cand == s || !keep(cand) {
				continue
			}
			s = cand
			deleted = true
			break
		}
		if !deleted {
			return s
		}
	}
}
