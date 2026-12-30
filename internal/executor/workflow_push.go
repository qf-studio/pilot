package executor

import (
	"regexp"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
)

// WorkflowPushError is GitHub's refusal of a push that adds or changes a file in
// .github/workflows with a token that has no permission for workflows (GH-7326).
// It satisfies IsPushRefused: the same token and the same commits are refused on
// every attempt, so nothing retries the push and the task ends as needs_human.
type WorkflowPushError struct {
	File string // path of the workflow file, "" when git's output names none
}

func (e *WorkflowPushError) Error() string {
	msg := pushRefusedMarker + ": GitHub does not let this token create or change the workflow file"
	if e.File != "" {
		msg += " " + e.File
	}
	return msg
}

// Is makes errors.Is(err, ErrPushRefused) true for a *WorkflowPushError.
func (e *WorkflowPushError) Is(target error) bool { return target == secretpatterns.ErrPushRefused }

var (
	// workflowRefusalRe matches GitHub's text for a GitHub App, a personal access
	// token and an OAuth app. Both parts must be on one line, in this order; the
	// group is the rest of the line.
	workflowRefusalRe = regexp.MustCompile(`(?i)refusing to allow [^\r\n]*to create or update workflow\b([^\r\n]*)`)
	// workflowRefusalFileRe takes the path out of that rest, with GitHub's
	// backticks around it or without them, up to "without ... permission" (or
	// "scope").
	workflowRefusalFileRe = regexp.MustCompile("(?i)^ (?:`(\\.github/workflows/[^`]+)`|(\\.github/workflows/.+?)(?: without |[ )]*$))")
)

// newWorkflowPushError makes the error from the output of a failed git push, nil
// when the output is not GitHub's refusal of a workflow file.
func newWorkflowPushError(output []byte) *WorkflowPushError {
	line := workflowRefusalRe.FindSubmatch(output)
	if line == nil {
		return nil
	}
	refused := &WorkflowPushError{}
	if file := workflowRefusalFileRe.FindSubmatch(line[1]); file != nil {
		refused.File = secretpatterns.PrintablePath(string(file[1]) + string(file[2]))
	}
	return refused
}
