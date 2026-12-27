# 3. No chief-of-staff agent

**Decided** 2026-12-26.

**Context.** Someone has to hand out work, enforce budgets, merge and stop things. Several systems give this to
an agent. Cursor reported that a central integrator became a bottleneck.

**Decision.** That job belongs to the controller, which is ordinary code. Judgement stays with agents: a planner
splits goals into tasks. A person can talk to the harness in plain language; a small model turns the message into
typed commands and has no other power. `kill` never passes through a model.

**Rejected: a model in charge.** It can forget a task or be argued past a rule, and nothing could be proved about it.

**Reopen if** milestone 6 shows a model-led team doing better at equal spend. Budgets and stop stay in code regardless.
