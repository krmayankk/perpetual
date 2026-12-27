# Gap report: what exists, and how far it is from the plan

2026-12-26, against the experiment in pull request 1: about 1,100 lines, mostly Python, with one agent, a scripted
model, a container sandbox and a live page. Its Claude adapter has only run against a local fake of the API.

## By milestone

| Milestone | State | Missing |
| --- | --- | --- |
| 0. Fake agent completes a goal in CI | Exit test passes | `SPEC.md` skeleton |
| 1. Crash-safe core | About half | Tasks, leases, inbox, outbox, resuming after a crash |
| 2. Independent proof | Sandbox only | Separate verifier, evidence, `replay`, a real agent |
| 3. Live view and steering | Basic page, messages, kill | Lanes, redirect, pause, trying the product |
| 4 to 8 | Not started | |

## By invariant

| Invariant | Today |
| --- | --- |
| I1 Atomic history | **Holds.** State is computed from the event table, so there is nothing to fall out of step |
| I2 One holder | Not built. One process, one worker |
| I3 Exactly-once effect | Not built. A repeated goal starts a second run |
| I4 No proof, no merge | Not built. There is no merge |
| I5 Separation | **Broken.** With no check given, the builder chooses the command that judges it, and it always runs in the builder's own sandbox |
| I6 Stop wins | Holds for one run: modelled, and tested on a running command and a hung model call |
| I7 Bounded spend | Holds per day only. The worst case is reserved before each call |
| I8 Crash safety | **Broken.** A restart ends the run in progress |
| I9 Attributable | Partly. Events name the run and model, with no bundle or evidence |
| I10 Neutral core | Holds. Only the model adapter imports a vendor |
| I11 Secrets stay out | Holds, and tested |
| I12 No deploy without a way back | Not built. There is no deploy |

## Keep, change, delete

| Part | Decision |
| --- | --- |
| `spec/Gate.tla` and `spec/check.sh` | **Keep.** Extend to leases and merging. The broken variant must still be caught |
| The gate: check and record in one transaction | **Keep the idea**, rewrite in Go |
| Worst-case budget reservation | **Keep the idea**, extend to runs, tasks and goals |
| `sandbox.py`, `sandbox.Dockerfile` | **Change.** Same flags, plus rootless and a cgroup stop. Workers get a clone and return a patch |
| `tests/` | **Change.** The cases become Go tests, especially the race test and the kill tests |
| `ui.html`, `server.py` | **Change.** Keep the event stream and the cross-site checks; redesign the page |
| `agent.py`, `model.py` | **Change.** They become the built-in loop for API keys, after the Claude Code adapter |
| State computed only from events | **Change.** Tasks and leases need ordinary tables with rejected illegal transitions, written with their event |
| `engine.py`, `store.py` | **Delete** once the Go core passes the same tests |
