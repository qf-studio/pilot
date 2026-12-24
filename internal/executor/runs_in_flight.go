package executor

import "sync/atomic"

// runsInFlight is the count of the model runs that this process has open
// (GH-7148): a ticket through Runner.Execute (one for a ticket with its nested
// sessions and its automatic bootstrap), a chat turn through
// Runner.ExecuteChatTurn, and a review of a merged pull request through
// PostMergeReviewer.Review. Short classifier and judge calls do not count.
var runsInFlight atomic.Int64

// RunsInFlight returns the number of model runs that this process has open
// now; never below 0.
func RunsInFlight() int {
	return max(int(runsInFlight.Load()), 0)
}

// cloneMergesInFlight is the count of the merges in a project clone that this
// process runs now (GH-7222): fastForwardClone, for a chat turn and for
// syncMainBranch.
var cloneMergesInFlight atomic.Int64

// CloneMergesInFlight returns the number of merges in a project clone that run
// now; never below 0. The self-upgrade waits for them: a merge can outlive its
// chat turn, and a restart in the middle of one leaves half-written files.
func CloneMergesInFlight() int {
	return max(int(cloneMergesInFlight.Load()), 0)
}

// beginRunInFlight adds one run to RunsInFlight and returns the function that
// takes it off again. Call it at the entry of a run with a defer of the
// result, so a return or a panic of the run takes it off:
//
//	defer beginRunInFlight()()
//
// Decision: one counter at the three entries, not the rows of the store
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
