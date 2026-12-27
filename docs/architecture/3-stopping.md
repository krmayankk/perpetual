# 3. Stopping

Work stops early for two reasons: you say so, or an agent says so.

## You press stop

```mermaid
sequenceDiagram
    actor You
    participant S as Store
    participant P as Agent processes
    You->>S: stop
    Note over S: one transaction: cancel the runs,<br/>raise the fences, close the goals
    Note over S: from here nothing can start<br/>and no result counts
    S-->>You: recorded
    You->>P: end every process of those runs
```

**Record first, then end processes.** The other way round leaves a gap in which the controller sees a dead agent and
starts a new one.

`perpetual kill` does both steps itself, with only the database and the operating system. It works while the harness is
frozen, and is tested that way.

**Finding every process.** An agent may start programs of its own, and those can detach. So each agent's environment
carries a tag naming its run. Children inherit it, and a kill ends every process that has the tag. An agent that
wipes its own environment on purpose would escape. Its results are refused all the same, and the sandbox will close
the gap.

## An agent stops to ask

If claiming success were the only way out, a stuck agent would claim success. So every agent can also say that it is
stuck, what is in the way, and what it needs.

```mermaid
sequenceDiagram
    participant A as Agent
    participant C as Controller
    actor You
    A->>C: I'm stuck, and here is what I need
    Note over C: the task waits,<br/>every other task carries on
    C->>You: the question
    You->>C: your answer
    C->>A: the task again, with your answer in the brief
```

Stopping is not held against the task: its count of failures starts again at zero.

The same happens after three failed attempts. [The rules every agent gets](../../internal/store/rules.md) say when to
stop. They only ask. What enforces them has to be outside the agent.

Next: [crashes](4-crashes.md)
