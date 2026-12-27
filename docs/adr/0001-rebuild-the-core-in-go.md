# 1. Rebuild the core in Go

**Decided** 2026-12-26.

**Context.** The first experiment is in Python and its tests pass. The plan prefers Go unless existing code is
already sound. Leases, tasks and crash recovery change the store and engine enough to rewrite both anyway.

**Decision.** Write the core in Go now, while there are about 1,100 lines to replace. Keep the Python version
until the Go core passes the same tests, then delete it.

**Rejected: stay in Python.** Faster for the next two pull requests. But every user would need a Python
environment to run a daemon, and the switch only gets more expensive.

**Cost.** One pull request that mostly catches up with what already works.
