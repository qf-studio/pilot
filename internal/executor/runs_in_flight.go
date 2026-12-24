package executor

import "sync/atomic"

// runsInFlight is the count of the runs that this process has open and that a
// restart must not cut. The model runs (GH-7148): a ticket through
// Runner.Execute (one for a ticket with its nested sessions and its automatic
// bootstrap), a chat turn through Runner.ExecuteChatTurn, and a review of a
// merged pull request through PostMergeReviewer.Review. And each fast-forward
// merge of a project clone (fastForwardClone, GH-7216), which can outlive the
// chat turn or the ticket that started it. The fetch before it does not count,
// and short classifier and judge calls do not count.
var runsInFlight atomic.Int64

// RunsInFlight returns the number of model runs and clone merges that this
// process has open now; never below 0.
func RunsInFlight() int {
	return max(int(runsInFlight.Load()), 0)
}

// cloneMergesInFlight is the part of runsInFlight that is clone merges.
var cloneMergesInFlight atomic.Int64

// CloneMergesInFlight returns the number of fast-forward merges of a project
// clone that run now. The self-upgrade waits for them (GH-7216): a restart in
// the middle of one leaves the clone half updated.
func CloneMergesInFlight() int {
	return int(cloneMergesInFlight.Load())
}

// beginCloneMerge adds one merge to CloneMergesInFlight and RunsInFlight.
// Call it before git starts, and the returned function one time when git has
// ended.
func beginCloneMerge() (end func()) {
	cloneMergesInFlight.Add(1)
	endRun := beginRunInFlight()
	return func() {
		endRun()
		cloneMergesInFlight.Add(-1)
	}
}

// beginRunInFlight adds one run to RunsInFlight and returns the function that
// takes it off again. Call it at the entry of a run with a defer of the
// result, so a return or a panic of the run takes it off:
//
//	defer beginRunInFlight()()
//
// A merge of a clone calls beginCloneMerge instead.
//
// Decision: one counter at these entries, not the rows of the store
// (GH-7142): a chat turn and a chat question write no row, and the row of a
// dead process or of a `pilot task` run on the same store is no run that a
// restart of this daemon cuts.
func beginRunInFlight() (end func()) {
	runsInFlight.Add(1)
	var once atomic.Bool
	return func() {
		if once.CompareAndSwap(false, true) {
			runsInFlight.Add(-1)
		}
	}
}
