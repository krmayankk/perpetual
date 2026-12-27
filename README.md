# perpetual

An always-on harness for software engineering agents. Give it goals and the checks that define done. It plans,
builds, verifies and keeps going until each goal is proven, stopped or out of budget.

**Status: early.** What runs today is an experiment in Python: one agent, one goal at a time, a kill switch, a
spending cap and a live page. It has only run with a scripted stand-in for the model. The core is about to be
rebuilt in Go to the design below.

- [`PLAN.md`](PLAN.md): the design, its rules and the order of work
- [`docs/GAP.md`](docs/GAP.md): what exists today against that design
- [`PRIOR_ART.md`](PRIOR_ART.md): what we learned from pstack, Gas Town and others
- [`docs/adr/`](docs/adr/): decisions, and what we turned down

The rest of this page describes the experiment.

## Try it, free

Needs Linux, Docker and Python 3.12.

```bash
python3 -m venv .venv && .venv/bin/pip install -e .
.venv/bin/perpetual serve --demo      # then open http://127.0.0.1:8420
```

The demo's model is a script that always builds the same calculator. The engine, sandbox, tests
and the bug it hits are real.

## Use it with Claude

```bash
ant auth login   # or set ANTHROPIC_API_KEY, ant CLI: https://platform.claude.com/docs/en/cli-sdks-libraries/cli/quickstart
.venv/bin/perpetual serve --cap 5     # at most $5 a day
```

## Stopping it

```bash
.venv/bin/perpetual kill              # or "Stop everything" on the page
.venv/bin/perpetual release           # allow new goals again
```

`kill` works even if the engine is stuck: it writes to the event record and removes the
containers itself. It stays on across restarts, and stopped runs never come back. A model call
already in flight is dropped, but may still be billed, so the budget counts it in full.

## How it works

```
 you ──goal──▶ engine ──asks──▶ builder (Claude) ──tool call──▶ sandbox (container)
                 ▲                                                   │
                 └────────────── result, recorded ───────────────────┘
```

1. **One table of events is the only state.** Goals, model calls, tool results and kills are rows
   that can be added but never changed. The page, the budget and the agent's own memory of the
   conversation are all computed from it.
2. **One gate lets actions start.** Checking the kill switch, checking the budget and recording
   the action happen in a single database transaction. Checking first and acting later would leave
   a gap where a kill or a second worker could slip in.
3. **The engine is ordinary code.** The agent decides what to build. It does not decide whether it
   may spend, whether it is finished, or whether it has been stopped.
4. **"Done" is a command that succeeds.** The engine runs it, not the agent. Yours is used if you
   gave one. Otherwise the agent chooses, which is weak evidence until a separate verifier exists.

### Why trust the gate

[`spec/Gate.tla`](spec/Gate.tla) describes the gate, with workers racing, kills and crashes at any
moment. The TLC model checker visits every state the model can reach (38,017 with three runs and
two workers) and confirms:

- spending, including calls still in flight, never passes the cap
- nothing starts for a run that has been stopped
- a run is only done if its check passed
- a run that has ended stays ended

It also checks the tempting design, look first and act later, and must find it broken. A model
proves the design and not the code, so `tests/test_store.py` races real database connections
against the same rules.

## Limits

- **The sandbox is a container, not a virtual machine.** It has no network, no keys, no extra
  privileges and a read-only system. A Linux kernel flaw could still let code out.
- **No network also means no package downloads.** The agent chooses among Python, Node, Go, C and C++.
- **The cap relies on the prices in `model.py`** and on a cautious estimate of each call's size.
  Set a spend limit in the Claude Console as well.
- **The page has no login.** It listens on this machine only and refuses requests from other sites.

## Checks

```bash
.venv/bin/python -m unittest discover -s tests    # needs Docker
./spec/check.sh                                   # needs Java
```
