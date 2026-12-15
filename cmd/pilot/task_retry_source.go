package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/gateway"
)

// taskRetryRegistry is the gateway.TaskRetrySource of polling mode (GH-7061):
// the GitHub SDK poller of each project adds its checker here, with the same
// store, client, repo and trigger label that its re-arm probes use.
type taskRetryRegistry struct {
	mu sync.RWMutex
	// targets holds each checker of a project path (GH-7072): the default
	// repository and each project with no path of its own share the default
	// path, so one path can have more than one repository.
	targets map[string][]terminalCompletionChecker
}

func newTaskRetryRegistry() *taskRetryRegistry {
	return &taskRetryRegistry{targets: make(map[string][]terminalCompletionChecker)}
}

// add registers the checker of one repository of a project. A checker with
// no store or no GitHub client is skipped: it runs no re-arm probe. A second
// checker of the same repository under the same path replaces the first.
func (r *taskRetryRegistry) add(projectPath string, c terminalCompletionChecker) {
	if r == nil || c.store == nil || c.ghClient == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.targets[projectPath]
	for i, have := range list {
		if strings.EqualFold(have.repoOwner, c.repoOwner) && strings.EqualFold(have.repoName, c.repoName) {
			list[i] = c
			return
		}
	}
	r.targets[projectPath] = append(list, c)
}

// checkers returns a copy of the checkers of projectPath.
func (r *taskRetryRegistry) checkers(projectPath string) []terminalCompletionChecker {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]terminalCompletionChecker(nil), r.targets[projectPath]...)
}

// RetryTask implements gateway.TaskRetrySource. The gesture runs under ctx,
// the context of the request (GH-7067), bounded by taskRetryTimeout: a client
// that goes away stops the label calls.
//
// Decision: the registry never guesses between projects or repositories
// (GH-7072). Issue numbers repeat between repositories, and a gesture on the
// wrong issue changes its labels and can start a paid run. A project path
// that has no GitHub poller is "unknown project". With no project, the
// project of the rows of the task is used only when there is one; rows in
// more than one project give "project needed" with their list. A project
// path with more than one repository needs exactly one of them to hold an
// open issue of that number with a label of Pilot (pickRetryRepository),
// else "repository not clear".
func (r *taskRetryRegistry) RetryTask(ctx context.Context, taskID, projectPath string) (gateway.TaskRetryOutcome, error) {
	issueNum, ok := gateway.ParseGitHubTaskID(taskID)
	if !ok {
		return gateway.TaskRetryOutcome{Result: gateway.TaskRetryNotRetriable + ": not a GitHub task"}, nil
	}
	r.mu.RLock()
	var anyTarget terminalCompletionChecker
	for _, list := range r.targets {
		if len(list) > 0 {
			anyTarget = list[0]
			break
		}
	}
	r.mu.RUnlock()
	if anyTarget.store == nil {
		return gateway.TaskRetryOutcome{Result: gateway.TaskRetryNotRetriable + ": no GitHub poller"}, nil
	}

	if projectPath == "" {
		// Every poller shares the store of the daemon: any checker can read
		// the projects of the task.
		projects, err := anyTarget.store.ExecutionProjectsByExactTaskID(taskID)
		if err != nil {
			return gateway.TaskRetryOutcome{}, fmt.Errorf("reading the projects of %s: %w: %w", taskID, gateway.ErrTaskRetryStore, err)
		}
		switch len(projects) {
		case 0:
			return gateway.TaskRetryOutcome{Result: gateway.TaskRetryUnknownTask}, nil
		case 1:
			projectPath = projects[0]
		default:
			return gateway.TaskRetryOutcome{Result: gateway.TaskRetryProjectNeeded, Projects: projects}, nil
		}
		if len(r.checkers(projectPath)) == 0 {
			return gateway.TaskRetryOutcome{Result: gateway.TaskRetryNotRetriable + ": no GitHub poller for the project"}, nil
		}
	}
	checkers := r.checkers(projectPath)
	if len(checkers) == 0 {
		return gateway.TaskRetryOutcome{Result: gateway.TaskRetryUnknownProject}, nil
	}

	ctx, cancel := context.WithTimeout(ctx, taskRetryTimeout)
	defer cancel()

	target := checkers[0]
	if len(checkers) > 1 {
		picked, found, err := pickRetryRepository(ctx, checkers, issueNum)
		if err != nil {
			return gateway.TaskRetryOutcome{}, err
		}
		if !found {
			return gateway.TaskRetryOutcome{Result: gateway.TaskRetryRepositoryNotClear}, nil
		}
		target = picked
	}
	result, changes, err := target.applyRetryGesture(ctx, taskID, projectPath)
	return gateway.TaskRetryOutcome{Result: result, Changes: changes}, err
}

// pickRetryRepository returns the one checker whose repository holds an open
// issue of number with the trigger label of that checker or a hold label of
// Pilot (retryHoldLabels). found is false when zero or more than one
// repository match. An issue that GitHub does not find is no match; each
// other error of GitHub stops the pick.
func pickRetryRepository(ctx context.Context, checkers []terminalCompletionChecker, number int) (terminalCompletionChecker, bool, error) {
	var matches []terminalCompletionChecker
	for _, c := range checkers {
		issue, err := c.ghClient.GetIssue(ctx, c.repoOwner, c.repoName, number)
		if err != nil {
			var apiErr *github.APIError
			if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
				continue
			}
			return terminalCompletionChecker{}, false, fmt.Errorf("fetching issue #%d of %s/%s: %w", number, c.repoOwner, c.repoName, err)
		}
		if issue.State != "open" {
			continue
		}
		pilotLabeled := github.HasLabel(issue, c.triggerLabel)
		for _, l := range retryHoldLabels {
			pilotLabeled = pilotLabeled || github.HasLabel(issue, l)
		}
		if pilotLabeled {
			matches = append(matches, c)
		}
	}
	if len(matches) != 1 {
		return terminalCompletionChecker{}, false, nil
	}
	return matches[0], true, nil
}

var _ gateway.TaskRetrySource = (*taskRetryRegistry)(nil)
