----------------------- MODULE SidebarTitlePopover -----------------------
\* mise x github:mattzcarey/everystate@0.4.6 -- everystate SidebarTitlePopover.tla
\* To check the old behavior, replace Hide in Navigate with UNCHANGED <<pending, visible>>.
\* One mounted row, independent of which PR is selected. Each action ends
\* after Svelte flushes effects. Navigation need not cause leave or blur.
\* Cancelled timers cannot fire. Repositioning only changes geometry.
VARIABLES pending, visible, fresh
\* fresh records a hover or keyboard focus since the last dismissal.
Hide == /\ pending' = FALSE /\ visible' = FALSE
Init == /\ pending = FALSE /\ visible = FALSE /\ fresh = FALSE

Enter == /\ pending' = ~visible
         /\ UNCHANGED visible
         /\ fresh' = TRUE

Timeout == /\ pending
           /\ pending' = FALSE
           /\ visible' \in BOOLEAN  \* content may no longer be truncated
           /\ UNCHANGED fresh

KeyboardFocus == /\ pending' = FALSE
                 /\ visible' \in BOOLEAN
                 /\ fresh' = TRUE

Dismiss == /\ Hide /\ fresh' = FALSE
Navigate == /\ Hide /\ fresh' = FALSE

Next == Enter \/ Timeout \/ KeyboardFocus \/ Dismiss \/ Navigate
NoStalePopover == (pending \/ visible) => fresh
=========================================================================
