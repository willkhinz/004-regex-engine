# Build: a regex engine with linear-time guarantees that still supports backreferences and lookaround

Implement a regular expression engine that supports the full practical feature set — capture groups, lazy/possessive quantifiers, lookahead, lookbehind, backreferences, unicode properties, case folding — while guaranteeing worst-case time bounds that a backtracking engine cannot, and producing byte-identical match results to a backtracking oracle.

## Why this is brutal
- Backreferences make the language non-regular; you cannot simply compile to an NFA. Achieving a real complexity bound requires a hybrid: automata for the regular core, bounded memoized backtracking for the non-regular parts, with a proof of which is which.
- Leftmost-first (Perl) semantics and leftmost-longest (POSIX) semantics disagree on capture assignment. Matching an oracle exactly means implementing the precise disambiguation rule, including for nested and repeated groups, and this is where nearly every engine has bugs.
- Lookbehind requires reverse matching with the same capture semantics. Unbounded lookbehind is harder still.
- Memoized backtracking must bound memory or it trades time blowup for space blowup.
- Unicode case folding, grapheme boundaries, and script properties are a correctness minefield that tests never cover by accident.

## Requirements
1. Parser and full feature support as listed above, including named groups, conditionals if you can, and unicode property classes.
2. A hybrid engine: Thompson/Pike VM or DFA for regular subexpressions, memoized backtracking for non-regular ones, with an explicit static classification pass and a stated complexity bound for each class.
3. Exact Perl-compatible leftmost-first capture semantics. Also provide a POSIX leftmost-longest mode and demonstrate where they differ.
4. Guaranteed bounds: no input may cause superlinear blowup for the regular subset. Prove it empirically with adversarial inputs.
5. Streaming/partial matching over input arriving in chunks, with identical results to whole-input matching.
6. Unicode correctness: case-insensitive matching under full folding, `\p{...}` classes, and correct handling of surrogate/grapheme edge cases.
7. Competitive performance: within 2x of a mature engine on a standard benchmark corpus, reported per-pattern.

## Harness and tests
- **Differential oracle, the centerpiece:** generate 2,000,000 random patterns and random inputs. Compare against a reference backtracking engine for match/no-match, span, and *every capture group's* value, including unset groups. Any mismatch fails.
- **Catastrophic backtracking corpus:** the classic exponential patterns. Report time; it must stay linear-ish for the regular subset.
- **Backreference complexity:** patterns that are genuinely non-regular. Report measured complexity and your bound; state where you refuse.
- **Capture semantics torture:** nested repeated groups where the last-iteration rule matters. These are the cases real engines get wrong.
- **Streaming equivalence:** the same pattern fed in 1-byte chunks must match identically.
- **Unicode suite:** case folding, combining marks, and property classes against reference data tables.
- **Memory bound:** assert memoization memory stays under a configured ceiling on adversarial input.

## Deliverable
A complete, buildable implementation plus the verification harness as a runnable CLI. Use git and commit incrementally so progress is inspectable. Write a README stating: the architecture and why you chose it, the invariants you rely on, your measured results against ground truth or the reference implementation, and an explicit limits section — what this cannot do, and why. Any number in the README you did not actually measure must be labeled unmeasured. Never report a metric you did not compute.

Scope note: this is a multi-day-sized problem for a human team. Do not deliver a sketch, a skeleton, a subset, or a "production-ready foundation". Build the real thing, run the harness, fix what it finds, and iterate until the numbers are genuinely good.

DO NOT ASK ME ANY QUESTIONS. MAKE ASSUMPTIONS. DO NOT STOP UNTIL YOU ARE CONVICTED OF THE PERFECTION OF YOUR WORK
