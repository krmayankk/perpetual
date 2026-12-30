# perpetual

An always-on harness for software engineering agents. Give it goals and the checks that define done. It plans,
builds, verifies and keeps going until each goal is proven, stopped or needs your answer.

**Status: early.** The Go core hands tasks between a planner, two workers and a verifier, and shows all of it on a
live page. The demo team follows a script. What it builds is real, and so are the checks. With Claude Code as the
team it has finished two real goals so far. This is the larger one, the Python library Beautiful Soup rewritten in Go:

[![Five rows of boxes joined by arrows, from "Goal set" to "Achieved"](docs/images/soup-run.png)](docs/images/soup-run.png)

The Team view of that run, folded into five rows: 10 steps in 6 and a half hours, about 3 of them with an agent at work,
for $46.71 at list prices. Red arrows are what went wrong: an agent that was lost, a check that took too long, a budget
that ran out, and the three times it stopped to ask a person.

- How it works, in pictures you can step through: "How it works" on the live page, or open
  [`docs/architecture/index.html`](docs/architecture/index.html) in a browser
- [`PLAN.md`](PLAN.md): the design, its rules and the order of work
- [`docs/GAP.md`](docs/GAP.md): what exists today against that design
- [`docs/UX.md`](docs/UX.md): what is still awkward to use
- [`PRIOR_ART.md`](PRIOR_ART.md): what we learned from pstack, Gas Town and others
- [`docs/adr/`](docs/adr/): decisions, and what we turned down

## Try it, free

Needs Linux, Go and Docker. The first start builds the sandbox image, which takes a few minutes.

```bash
go run ./cmd/perpetual serve      # then open http://127.0.0.1:8421
```

Start a goal, read the plan, and press "Start building". Before or after that, say what should be different, such as "leave out brackets".
Whatever you ask for, the scripted team builds the same small calculator.
Its first try at negative numbers crashes, so you can see the verifier send it back.

| Where | Shows |
| --- | --- |
| **Chat** | Agree on the plan, and change it while it is built or after it is finished. Ask anything about a goal, such as "what is going on?" or "how do I use it?". The guide answers, and can run what was built. Or tell the agents what should be different: they hear it while they work, and answer |
| **Work** | A lane for you and each agent, with an arrow for every handover. Below it the steps in stages: how far each is, who is on it, and how the plan changed. Point at a step to follow it |
| **Result** | |
| Files | What was built and passed its checks |
| Terminal | A shell in your own copy of the project, or of a step that is not finished, with commands to try. `claude -p` works in it and counts towards the budget |
| Report | How it was built: time, cost, tokens, what went wrong and what is uncertain. Counted from the record. Publish from here |
| **Behind the scenes** | |
| Messages between agents | Who said what to whom, in plain words |
| Every event | As stored, and the event that caused it |
| State | The harness's own tables: tasks, leases, runs, inbox |

Whoever is working is shown above every view. Click an agent to see its commands and what they print, live, and to tell it something. Click anything else for its details. Put `(get stuck)` in a goal to see an agent stop and ask you something,
or `(try to escape)` to see one really try to get out of its sandbox.

### With Claude Code

This runs the real Claude Code as planner and workers, each in its sandbox, with a made-up model, so it costs nothing:

```bash
PERPETUAL_HOME=~/.perpetual-try go run ./cmd/perpetual serve --agents claude --provider fake --budget 20
```

With a real model, use other data, so that made-up dollars do not count, and sign in as yourself in one of two ways:

| | Your Claude subscription | An Anthropic API key |
| --- | --- | --- |
| Set | `CLAUDE_CODE_OAUTH_TOKEN`, from `claude setup-token` | `ANTHROPIC_API_KEY` |
| Uses | Your plan's limits | Paid credits |
| The agent can read it | Yes, so prefer a key for goals or code you do not trust | No |

If both are set, the subscription is used. `--budget` is the most that may ever be used with that data, in dollars at list
prices. You can raise it on the page while it runs. Everyone who runs this signs in with their own account.

### Letting a goal use the web

Tick "May download public web pages" when you start a goal, and name the sites if you want to limit it. The planner can then
ask for pages before it plans, and the harness downloads them into the project's `research` folder. The agents themselves
stay offline. They do have a browser in the sandbox, to try out what they build.

### Keeping work here, or publishing it

Everything stays on this computer until you press "Publish to GitHub" in Files. It needs the `gh` command, signed in. You see
what would go first. The repository is private unless you choose otherwise, and newer work waits until you press Push.

## Staying safe

"Always on" does not mean "at any cost". Every agent gets [the same rules](internal/store/rules.md) with every task:
work only towards the goal, stay lawful and honest, treat limits as answers, never fake a check. If it cannot finish
that way, it says it is stuck. The task then waits for your answer, nothing is held against it, and other work
carries on.

Rules in a prompt only ask. Whether a real model follows them is not tested yet, because none has run. What enforces
them is outside the agent: the sandbox, the spending limit, a separate verifier and the kill
switch.

## Stopping it

"Stop everything" on the page, or:

```bash
go run ./cmd/perpetual kill       # add a goal number to stop only that goal
go run ./cmd/perpetual release    # let new goals in again
```

`kill` works on the database and the processes directly, so it does not need the harness to answer. It stays on
across restarts, and stopped goals never come back.

## How it works

```
 you ──goal──▶ controller ──brief──▶ planner ──plan──▶ controller
                   │  ▲
             brief │  │ handoff          each agent is a process: one brief in,
                   ▼  │                  reports out, one JSON object per line
                 worker
                                         a rejected task goes back to a worker
              controller ──brief──▶ verifier ──verdict──▶ controller
```

1. **The controller is ordinary code.** Agents never talk to each other and never touch the database. They report,
   and the controller decides whether the report counts.
2. **State and history change together.** Every change and the event explaining it are one SQLite transaction. The
   database itself refuses illegal state changes and edits to history.
3. **A task has one holder.** The holder has a lease that runs out unless renewed, and a number, the fence, that goes
   up each time the task changes hands. A result that arrives after the task was given to someone else has an old
   number, so it is refused.
4. **Kill records first, then ends processes.** Once recorded, nothing in scope can start or have a result accepted,
   even if a process is slow to die.

### Why trust it

[`spec/Lease.tla`](spec/Lease.tla) models tasks changing hands with frozen workers and kills at any moment. The TLC
model checker visits every state the model can reach (5,947 with two tasks) and must also find the version without
fences broken. A model proves the design and not the code, so the tests run the same rules against the real store:
random histories, many agents asking at once, agents that ignore signals, a kill while the harness is frozen, and
1,000 crashes at random moments.

## Limits

- **The sandbox is a container, not a virtual machine.** Each agent has no files or keys of yours, no extra rights, a
  read-only system, and no network except one door to its model. A flaw in the Linux kernel could still let code out. Docker runs as an administrator.
- **The model provider sees what an agent sends.** The door limits where data goes, not what is in it.
- **Web pages can mislead a planner.** It cannot be tricked into writing an address after it has read a page, but a page can
  still influence the plan.
- **Costs use list prices** written in the code on 2026-12-27. Your bill is the truth.
- **With a subscription, the agent holds your login.** It can send it only to the model. Work that contains it is thrown
  away, but a login in disguise would not be recognised.
- **New, and not tried with a real model yet:** talking about the plan, and messages to an agent at work. Both are tested with
  the real Claude Code and a made-up model. Planning and building have run with a real model.
- **Crash recovery is tested by killing processes,** not by cutting the power.
- **An agent that hangs keeps its task** until a time limit of 45 minutes. Then a new one takes over, and after three in a row you are asked.
- **The page has no login.** It listens on this machine only and refuses requests from other sites.

## Checks

```bash
go test ./...       # the page test needs Chrome
./spec/check.sh     # needs Java
```

## The first experiment, in Python

One agent, one goal at a time, with a container sandbox, a spending cap and a Claude adapter that has only run
against a fake of the API. It is deleted once the Go core can do the same.

```bash
python3 -m venv .venv && .venv/bin/pip install -e .
.venv/bin/perpetual serve --demo                  # free, then open http://127.0.0.1:8420
.venv/bin/python -m unittest discover -s tests    # needs Docker
```
