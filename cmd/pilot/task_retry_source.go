package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	"github.com/qf-studio/pilot/internal/gateway"
)

// taskRetryRegistry is the gateway.TaskRetrySource of polling mode (GH-7061):
// the GitHub SDK poller of each project adds its checker here, with the same
// store, client, repo and trigger label that its re-arm probes use.
type taskRetryRegistry struct {
	mu      sync.RWMutex
	targets map[string]terminalCompletionChecker // by project path
}

func newTaskRetryRegistry() *taskRetryRegistry {
	return &taskRetryRegistry{targets: make(map[string]terminalCompletionChecker)}
}

// add registers the checker of one project. A checker with no store or no
// GitHub client is skipped: it runs no re-arm probe.
func (r *taskRetryRegistry) add(projectPath string, c terminalCompletionChecker) {
	if r == nil || c.store == nil || c.ghClient == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.targets[projectPath] = c
}

// RetryTask implements gateway.TaskRetrySource. An empty projectPath takes
// the project of the newest row of the task, so a daemon with one project
// needs no project value. The gesture runs under ctx, the context of the
// request (GH-7067): a client that goes away stops the label calls.
func (r *taskRetryRegistry) RetryTask(ctx context.Context, taskID, projectPath string) (gateway.TaskRetryResult, []string, error) {
	r.mu.RLock()
	target, ok := r.targets[projectPath]
	var anyTarget terminalCompletionChecker
	for _, c := range r.targets {
		anyTarget = c
		break
	}
	r.mu.RUnlock()
	if anyTarget.store == nil {
		return gateway.TaskRetryNotRetriable + ": no GitHub poller", nil, nil
	}

	if !ok {
		// Every poller shares the store of the daemon: any checker can read
		// the row and name its project.
		exec, err := anyTarget.store.GetLatestExecutionByExactTaskID(taskID, projectPath)
		if errors.Is(err, sql.ErrNoRows) {
			return gateway.TaskRetryUnknownTask, nil, nil
		}
		if err != nil {
			return "", nil, fmt.Errorf("reading the last execution of %s: %w: %w", taskID, gateway.ErrTaskRetryStore, err)
		}
		r.mu.RLock()
		target, ok = r.targets[exec.ProjectPath]
		r.mu.RUnlock()
		if !ok {
			return gateway.TaskRetryNotRetriable + ": no GitHub poller for the project", nil, nil
		}
		projectPath = exec.ProjectPath
	}
	return target.applyRetryGesture(ctx, taskID, projectPath)
}

var _ gateway.TaskRetrySource = (*taskRetryRegistry)(nil)
