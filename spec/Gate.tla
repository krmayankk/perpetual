------------------------------- MODULE Gate -------------------------------
(* The engine's gate: the one place that decides whether an action may start.

   What is modelled: several workers calling a paid model on behalf of runs,
   while the owner can hit the kill switch and the process can crash at any
   moment. perpetual/store.py implements `Reserve` as one SQLite transaction.

   Atomic = TRUE   check and record happen in one step (the real design)
   Atomic = FALSE  check first, record later (the obvious but wrong design);
                   TLC must find a violation, which proves the rules have teeth *)
EXTENDS Integers, FiniteSets

CONSTANTS Runs, Workers, Cap, MaxCost, Atomic

VARIABLES
  status,     \* run -> queued | running | done | stopped | interrupted
  checked,    \* runs whose success check has passed
  engaged,    \* is the global kill switch on?
  spent,      \* money known to be spent
  held,       \* worker -> money reserved for a call in flight
  lost,       \* money reserved by calls that never reported back
  job,        \* worker -> run it is working on, or "none"
  passed,     \* worker -> it looked at the rules and saw "allowed" (Atomic = FALSE)
  lateStart   \* history: did any call start for a run that was already stopped?

vars == <<status, checked, engaged, spent, held, lost, job, passed, lateStart>>

RECURSIVE Sum(_)
Sum(S) == IF S = {} THEN 0 ELSE LET w == CHOOSE x \in S : TRUE IN held[w] + Sum(S \ {w})
Committed == spent + lost + Sum(Workers)

Init ==
  /\ status = [r \in Runs |-> "queued"]
  /\ checked = {}
  /\ engaged = FALSE
  /\ spent = 0 /\ lost = 0
  /\ held = [w \in Workers |-> 0]
  /\ job = [w \in Workers |-> "none"]
  /\ passed = [w \in Workers |-> FALSE]
  /\ lateStart = FALSE

Start(w, r) ==
  /\ job[w] = "none" /\ status[r] = "queued" /\ ~engaged
  /\ status' = [status EXCEPT ![r] = "running"]
  /\ job' = [job EXCEPT ![w] = r]
  /\ UNCHANGED <<checked, engaged, spent, held, lost, passed, lateStart>>

\* Reserve the most the call could cost, before making it.
Allowed(w) == status[job[w]] = "running" /\ Committed + MaxCost <= Cap

Hold(w) ==
  /\ held' = [held EXCEPT ![w] = MaxCost]
  /\ lateStart' = (lateStart \/ status[job[w]] # "running")
  /\ UNCHANGED <<status, checked, engaged, spent, lost, job>>

Reserve(w) ==
  /\ Atomic /\ job[w] # "none" /\ held[w] = 0 /\ Allowed(w)
  /\ Hold(w) /\ UNCHANGED passed

Look(w) ==
  /\ ~Atomic /\ job[w] # "none" /\ held[w] = 0 /\ ~passed[w] /\ Allowed(w)
  /\ passed' = [passed EXCEPT ![w] = TRUE]
  /\ UNCHANGED <<status, checked, engaged, spent, held, lost, job, lateStart>>

Act(w) ==
  /\ ~Atomic /\ passed[w] /\ held[w] = 0
  /\ Hold(w) /\ passed' = [passed EXCEPT ![w] = FALSE]

Reply(w) ==
  /\ held[w] > 0
  /\ \E cost \in 0..held[w] : spent' = spent + cost
  /\ held' = [held EXCEPT ![w] = 0]
  /\ UNCHANGED <<status, checked, engaged, lost, job, passed, lateStart>>

CheckPasses(w) ==
  /\ job[w] # "none" /\ held[w] = 0 /\ status[job[w]] = "running"
  /\ checked' = checked \union {job[w]}
  /\ UNCHANGED <<status, engaged, spent, held, lost, job, passed, lateStart>>

Finish(w) ==
  /\ job[w] \in checked /\ held[w] = 0 /\ status[job[w]] = "running"
  /\ status' = [status EXCEPT ![job[w]] = "done"]
  /\ job' = [job EXCEPT ![w] = "none"]
  /\ passed' = [passed EXCEPT ![w] = FALSE]
  /\ UNCHANGED <<checked, engaged, spent, held, lost, lateStart>>

\* A worker notices its run was stopped and lets go. Money in flight stays counted.
Abandon(w) ==
  /\ job[w] # "none" /\ status[job[w]] # "running"
  /\ lost' = lost + held[w]
  /\ held' = [held EXCEPT ![w] = 0]
  /\ job' = [job EXCEPT ![w] = "none"]
  /\ passed' = [passed EXCEPT ![w] = FALSE]
  /\ UNCHANGED <<status, checked, engaged, spent, lateStart>>

Open(r) == status[r] \in {"queued", "running"}

KillRun(r) ==
  /\ Open(r) /\ status' = [status EXCEPT ![r] = "stopped"]
  /\ UNCHANGED <<checked, engaged, spent, held, lost, job, passed, lateStart>>

KillAll ==
  /\ ~engaged /\ engaged' = TRUE
  /\ status' = [r \in Runs |-> IF Open(r) THEN "stopped" ELSE status[r]]
  /\ UNCHANGED <<checked, spent, held, lost, job, passed, lateStart>>

Release ==
  /\ engaged /\ engaged' = FALSE
  /\ UNCHANGED <<status, checked, spent, held, lost, job, passed, lateStart>>

Crash ==
  /\ \E w \in Workers : job[w] # "none"
  /\ status' = [r \in Runs |-> IF status[r] = "running" THEN "interrupted" ELSE status[r]]
  /\ lost' = lost + Sum(Workers)
  /\ held' = [w \in Workers |-> 0]
  /\ job' = [w \in Workers |-> "none"]
  /\ passed' = [w \in Workers |-> FALSE]
  /\ UNCHANGED <<checked, engaged, spent, lateStart>>

Next ==
  \/ \E w \in Workers : \/ Reserve(w) \/ Look(w) \/ Act(w) \/ Reply(w)
                        \/ CheckPasses(w) \/ Finish(w) \/ Abandon(w)
                        \/ \E r \in Runs : Start(w, r)
  \/ \E r \in Runs : KillRun(r)
  \/ KillAll \/ Release \/ Crash

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* The rules *)
WithinCap        == Committed <= Cap
NothingStartsLate == ~lateStart
DoneMeansChecked == \A r \in Runs : status[r] = "done" => r \in checked
KillStopsAll     == engaged => \A r \in Runs : ~Open(r)
\* Ended runs never come back, whatever happens next.
EndedStaysEnded  == [][\A r \in Runs : ~Open(r) => status'[r] = status[r]]_vars
=============================================================================
