# prompts/v1

The versioned prompt set from harness spec Appendix B, embedded by
`prompts/prompts.go`: `system.txt` (B.1), `run-<source>.txt` (B.2), `wrapup.txt`
(B.4; `<budget>` is replaced by code). The files are the spec's text, verbatim.
The set is hashed over every file; each `context_assembled` and `llm_turn`
record carries the set's version and the hash of parts 1a-1d.
