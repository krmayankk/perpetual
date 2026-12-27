# 1. The engine loop

The controller is a loop that asks two questions, twenty times a second: **is anything running that should not be,
and is anyone free who could be working?**

```mermaid
flowchart TD
    start([Start]) --> clean["Clean up after the last time:<br/>end leftover processes,<br/>put their tasks back"]
    clean --> look["Read who should be running"]
    look --> stale{"Is a process running that<br/>was stopped, or lost its task?"}
    stale -- yes --> stop[End it]
    stale -- no --> free
    stop --> free{"Is an agent free, and is<br/>there a task for its role?"}
    free -- yes --> give["Give it the task and<br/>start its process"]
    free -- no --> wait
    give --> wait[Wait 50 ms]
    wait --> look
```

It remembers almost nothing between rounds. Everything it needs to know is in the database, which is why it can be
killed and restarted at any point.

## One run of one agent

Each started process gets its own small loop beside the main one:

```mermaid
sequenceDiagram
    participant C as Controller
    participant S as Store
    participant A as Agent process
    C->>S: next task for a worker?
    S-->>C: task 3, run 7, fence 2
    C->>A: start the process
    C->>S: run 7 is this process. Still wanted?
    S-->>C: yes
    C->>A: the brief
    loop until it has a result
        A->>C: progress
        C->>S: record it, if run 7 still holds task 3
    end
    A->>C: handoff
    C->>S: record it, free the task, end the run: all or nothing
    C->>A: end the process and anything it started
```

The order matters in one place. The process starts first and waits. It gets its brief only after the store confirms
that the run is still wanted, so a kill that lands in between leaves a process that was never told to do anything.

## Who gets which task

| Role | Picks up | Once it has |
| --- | --- | --- |
| Planner | A new goal | Split it into tasks, each with a way to prove it |
| Worker | A task whose prerequisites are all verified | Built it and handed it over |
| Verifier | A task that was handed over | Accepted it, or sent it back with the reason |

Goals take turns: the one with the fewest runs in progress goes first.

**In the code:** `Run`, `step` and `work` in [`controller.go`](../../internal/controller/controller.go), and `Next` in
[`store.go`](../../internal/store/store.go).

Next: [the life of a task](2-task-life.md)
