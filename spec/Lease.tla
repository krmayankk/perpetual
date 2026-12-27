------------------------------ MODULE Lease ------------------------------
(* Who may work on a task, and whose results count.

   An agent is a process. It can outlive its lease: the controller may think it
   is gone while it is only slow, and hand the task to someone else. Then two
   processes believe they hold the same task. The fence decides whose result
   counts. internal/store implements every step below as one transaction.

   Fenced = TRUE   a result is accepted only with the current fence (the design)
   Fenced = FALSE  a result is accepted if the task looks right (must be caught) *)
EXTENDS Integers, FiniteSets

CONSTANTS Tasks, MaxRuns, Fenced

VARIABLES
  state,     \* task -> ready | leased | submitted | verifying | verified | abandoned
  fence,     \* task -> number that only ever grows
  holder,    \* task -> run holding the lease, 0 if none
  procs,     \* agent processes still alive, whether or not we know it
  runs,      \* how many runs have started
  halted,    \* is the kill switch on?
  staleWin,  \* history: was a result from a former holder ever accepted?
  lateStart  \* history: did a run ever start while halted?

vars == <<state, fence, holder, procs, runs, halted, staleWin, lateStart>>
Ended == {"verified", "abandoned"}

Init ==
  /\ state = [t \in Tasks |-> "ready"]
  /\ fence = [t \in Tasks |-> 0]
  /\ holder = [t \in Tasks |-> 0]
  /\ procs = {} /\ runs = 0 /\ halted = FALSE
  /\ staleWin = FALSE /\ lateStart = FALSE

Grant(t) ==
  /\ ~halted /\ runs < MaxRuns /\ state[t] \in {"ready", "submitted"}
  /\ runs' = runs + 1
  /\ state' = [state EXCEPT ![t] = IF @ = "ready" THEN "leased" ELSE "verifying"]
  /\ fence' = [fence EXCEPT ![t] = @ + 1]
  /\ holder' = [holder EXCEPT ![t] = runs + 1]
  /\ procs' = procs \union {[run |-> runs + 1, task |-> t, fence |-> fence[t] + 1,
                             role |-> IF state[t] = "ready" THEN "worker" ELSE "verifier"]}
  /\ lateStart' = (lateStart \/ halted)
  /\ UNCHANGED <<halted, staleWin>>

\* The lease runs out, or the controller restarts. The process may still be alive.
Expire(t) ==
  /\ holder[t] # 0
  /\ holder' = [holder EXCEPT ![t] = 0]
  /\ state' = [state EXCEPT ![t] = IF @ = "leased" THEN "ready" ELSE "submitted"]
  /\ UNCHANGED <<fence, procs, runs, halted, staleWin, lateStart>>

Accepted(p) ==
  /\ state[p.task] = (IF p.role = "worker" THEN "leased" ELSE "verifying")
  /\ Fenced => (holder[p.task] = p.run /\ fence[p.task] = p.fence)

Result(p) ==
  /\ procs' = procs \ {p}
  /\ IF Accepted(p)
     THEN /\ \E next \in (IF p.role = "worker" THEN {"submitted"} ELSE {"verified", "ready"}) :
               state' = [state EXCEPT ![p.task] = next]
          /\ holder' = [holder EXCEPT ![p.task] = 0]
          /\ staleWin' = (staleWin \/ holder[p.task] # p.run)
     ELSE UNCHANGED <<state, holder, staleWin>>
  /\ UNCHANGED <<fence, runs, halted, lateStart>>

\* An agent dies without a word.
Die(p) ==
  /\ procs' = procs \ {p}
  /\ UNCHANGED <<state, fence, holder, runs, halted, staleWin, lateStart>>

Kill ==
  /\ ~halted /\ halted' = TRUE
  /\ state' = [t \in Tasks |-> IF state[t] \in Ended THEN state[t] ELSE "abandoned"]
  /\ holder' = [t \in Tasks |-> 0]
  /\ fence' = [t \in Tasks |-> IF holder[t] # 0 THEN fence[t] + 1 ELSE fence[t]]
  /\ UNCHANGED <<procs, runs, staleWin, lateStart>>

Release == halted /\ halted' = FALSE
           /\ UNCHANGED <<state, fence, holder, procs, runs, staleWin, lateStart>>

Next == \/ \E t \in Tasks : Grant(t) \/ Expire(t)
        \/ \E p \in procs : Result(p) \/ Die(p)
        \/ Kill \/ Release

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* The rules *)
StaleNeverWins    == ~staleWin                                         \* I2
HeldMeansWorking  == \A t \in Tasks : (holder[t] # 0) <=> (state[t] \in {"leased", "verifying"})
KillLeavesNoHolder == halted => \A t \in Tasks : holder[t] = 0         \* I6
NothingStartsLate == ~lateStart                                        \* I6
FenceOnlyGrows    == [][\A t \in Tasks : fence'[t] >= fence[t]]_vars   \* I2
EndedStaysEnded   == [][\A t \in Tasks : state[t] \in Ended => state'[t] = state[t]]_vars
=============================================================================
