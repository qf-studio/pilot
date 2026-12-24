package upgrade

import (
	"sync"
	"time"
)

// HotUpgradePhase is the in-memory phase of a self-upgrade (GH-7035). It is
// surfaced on /api/v1/status so an operator can see a pending upgrade, a drain
// and the runs that block it without reading the daemon log.
type HotUpgradePhase string

const (
	// HotUpgradePhaseIdle means no upgrade attempt runs.
	HotUpgradePhaseIdle HotUpgradePhase = "idle"
	// HotUpgradePhaseDraining is the first drain window: admission is paused
	// and the upgrade waits for the running set to empty.
	HotUpgradePhaseDraining HotUpgradePhase = "draining"
	// HotUpgradePhaseWaiting is the passive wait after a drain timeout:
	// admission is open again and the upgrade waits for a gap.
	HotUpgradePhaseWaiting HotUpgradePhase = "waiting"
	// HotUpgradePhaseInstalling means the running set is empty and the new
	// binary is being downloaded and installed.
	HotUpgradePhaseInstalling HotUpgradePhase = "installing"
	// HotUpgradePhaseAwaitingRestart means the new binary is installed on a
	// platform with no exec; the process runs the old binary until restarted.
	HotUpgradePhaseAwaitingRestart HotUpgradePhase = "awaiting_restart"
)

// HotUpgradeState is one snapshot of the self-upgrade state.
type HotUpgradeState struct {
	Phase HotUpgradePhase
	// DrainStartedAt is when the drain began; zero when no drain runs.
	DrainStartedAt time.Time
	// MaxWaitUntil is when OnMaxWait fires; zero when no drain runs. During
	// the first window it assumes the window runs its full TaskTimeout.
	MaxWaitUntil time.Time
	// BlockedBy holds the ids of what the drain waits for: the running tasks,
	// and clone-merge, which is no task id, while a merge in a project clone
	// runs (GH-7222).
	BlockedBy []string
}

// clone returns a copy whose BlockedBy is never nil and shares no memory with s.
func (s HotUpgradeState) clone() HotUpgradeState {
	ids := make([]string, len(s.BlockedBy))
	copy(ids, s.BlockedBy)
	s.BlockedBy = ids
	if s.Phase == "" {
		s.Phase = HotUpgradePhaseIdle
	}
	return s
}

// HotUpgradeStateHolder keeps the latest HotUpgradeState in memory. It is safe
// for concurrent use; the zero value reads as idle. The state is not persisted:
// an exec restart replaces the process and the new binary starts idle.
type HotUpgradeStateHolder struct {
	mu    sync.Mutex
	state HotUpgradeState
}

// NewHotUpgradeStateHolder returns a holder in the idle phase.
func NewHotUpgradeStateHolder() *HotUpgradeStateHolder {
	return &HotUpgradeStateHolder{state: HotUpgradeState{Phase: HotUpgradePhaseIdle}}
}

// Set records st as the current state. It fits HotUpgradeConfig.OnStateChange.
func (h *HotUpgradeStateHolder) Set(st HotUpgradeState) {
	st = st.clone()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state = st
}

// Snapshot returns a copy of the current state; BlockedBy is never nil.
func (h *HotUpgradeStateHolder) Snapshot() HotUpgradeState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.state.clone()
}
