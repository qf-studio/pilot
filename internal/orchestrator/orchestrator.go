package orchestrator

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	sdkcore "github.com/qf-studio/studio-sdk/sdk/core"

	"github.com/qf-studio/pilot/internal/adapters/asana"
	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/adapters/gitlab"
	"github.com/qf-studio/pilot/internal/adapters/jira"
	"github.com/qf-studio/pilot/internal/adapters/linear"
	"github.com/qf-studio/pilot/internal/adapters/plane"
	"github.com/qf-studio/pilot/internal/adapters/sdkshim"
	"github.com/qf-studio/pilot/internal/adapters/slack"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/memory"
)

// Config holds orchestrator configuration
type Config struct {
	Model         string
	MaxConcurrent int
	BackendConfig *executor.BackendConfig // GH-2286: pass executor config to runner
}

// Orchestrator coordinates ticket processing and task execution
type Orchestrator struct {
	config   *Config
	bridge   *Bridge
	runner   *executor.Runner
	monitor  *executor.Monitor
	notifier *slack.Notifier

	taskQueue                chan *Task
	running                  map[string]bool
	progressCallback         func(taskID, phase string, progress int, message string)
	completionCallback       func(taskID, prURL string, success bool, errMsg string)
	qualityCheckerFactory    executor.QualityCheckerFactory
	contractDependencyLookup executor.ContractDependencyLookup
	contractContentFetcher   executor.ContractContentFetcher
	mu                       sync.Mutex
	wg                       sync.WaitGroup
	ctx                      context.Context
	cancel                   context.CancelFunc
}

// Task represents a task to be processed
type Task struct {
	ID            string
	Ticket        *linear.Issue
	Document      *TaskDocument
	ProjectPath   string
	Branch        string
	Priority      float64
	SourceAdapter string // identifies the originating adapter (e.g. "jira", "asana")
}

// NewOrchestrator creates a new orchestrator
func NewOrchestrator(config *Config, notifier *slack.Notifier) (*Orchestrator, error) {
	bridge, err := NewBridge()
	if err != nil {
		return nil, fmt.Errorf("failed to create bridge: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())

	// GH-2286: use executor config instead of hardcoded defaults
	backendCfg := config.BackendConfig
	if backendCfg == nil {
		backendCfg = executor.DefaultBackendConfig()
	}
	runner, runnerErr := executor.NewRunnerWithConfig(backendCfg)
	if runnerErr != nil {
		cancel()
		return nil, fmt.Errorf("failed to create runner: %w", runnerErr)
	}
	// GH-4670: wire the default gh-CLI-backed post-run GitHub side-effect
	// audit. auditGithubSideEffects itself no-ops for non-GitHub tasks and
	// fails open on search errors, so this is safe to wire unconditionally.
	runner.SetGithubSideEffectSearcher(executor.NewGithubSideEffectSearcher())

	o := &Orchestrator{
		config:    config,
		bridge:    bridge,
		runner:    runner,
		monitor:   executor.NewMonitor(),
		notifier:  notifier,
		taskQueue: make(chan *Task, 100),
		running:   make(map[string]bool),
		ctx:       ctx,
		cancel:    cancel,
	}

	// Set up progress callback
	o.runner.OnProgress(o.handleProgress)

	return o, nil
}

// Start starts the orchestrator workers
func (o *Orchestrator) Start() {
	maxWorkers := o.config.MaxConcurrent
	if maxWorkers <= 0 {
		maxWorkers = 2
	}

	for i := 0; i < maxWorkers; i++ {
		o.wg.Add(1)
		go o.worker(i)
	}

	logging.WithComponent("orchestrator").Info("Orchestrator started", slog.Int("workers", maxWorkers))
}

// Stop stops the orchestrator
func (o *Orchestrator) Stop() {
	o.cancel()
	close(o.taskQueue)
	// Terminate all running subprocesses (GH-883)
	o.runner.CancelAll()
	o.wg.Wait()
	logging.WithComponent("orchestrator").Info("Orchestrator stopped")
}

// ProcessTicket processes a new ticket from Linear
func (o *Orchestrator) ProcessTicket(ctx context.Context, issue *linear.Issue, projectPath string) error {
	// Convert ticket to task document
	ticket := &TicketData{
		ID:          issue.ID,
		Identifier:  issue.Identifier,
		Title:       issue.Title,
		Description: issue.Description,
		Priority:    issue.Priority,
		Labels:      extractLabelNames(issue.Labels),
	}

	doc, err := o.bridge.PlanTicket(ctx, ticket)
	if err != nil {
		return fmt.Errorf("failed to plan ticket: %w", err)
	}

	// Save task document
	if err := o.saveTaskDocument(projectPath, doc); err != nil {
		logging.WithComponent("orchestrator").Warn("Failed to save task document", slog.Any("error", err))
	}

	// Create task
	task := &Task{
		ID:          doc.ID,
		Ticket:      issue,
		Document:    doc,
		ProjectPath: projectPath,
		Branch:      fmt.Sprintf("pilot/%s", issue.Identifier),
	}

	// Queue task
	o.QueueTask(task)

	return nil
}

// ProcessLinearIssueEvent processes a normalized SDK IssueEvent from the Linear polling path.
// ev.SequenceID is already prefixed (e.g. "APP-123") by the SDK adapter — used directly to avoid
// double-prefixing that would result from re-applying the identifier format.
func (o *Orchestrator) ProcessLinearIssueEvent(ctx context.Context, ev sdkcore.IssueEvent, projectPath string) error {
	ticket := &TicketData{
		ID:          ev.IssueID,
		Identifier:  ev.SequenceID,
		Title:       ev.Title,
		Description: ev.Body,
		Priority:    sdkshim.PriorityFromSDK(ev.Priority),
		Labels:      ev.Labels,
	}

	doc, err := o.bridge.PlanTicket(ctx, ticket)
	if err != nil {
		return fmt.Errorf("failed to plan ticket: %w", err)
	}

	if err := o.saveTaskDocument(projectPath, doc); err != nil {
		logging.WithComponent("orchestrator").Warn("Failed to save task document", slog.Any("error", err))
	}

	internalTask := &Task{
		ID:          doc.ID,
		Document:    doc,
		ProjectPath: projectPath,
		Branch:      fmt.Sprintf("pilot/%s", ev.SequenceID),
		Priority:    float64(sdkshim.PriorityFromSDK(ev.Priority)),
	}

	o.QueueTask(internalTask)

	return nil
}

// QueueTask adds a task to the processing queue
func (o *Orchestrator) QueueTask(task *Task) {
	o.monitor.Register(task.ID, task.Document.Title, "")

	select {
	case o.taskQueue <- task:
		logging.WithTask(task.ID).Info("Task queued")
	default:
		logging.WithTask(task.ID).Warn("Task queue full, dropping task")
	}
}

// worker processes tasks from the queue
func (o *Orchestrator) worker(id int) {
	defer o.wg.Done()

	for task := range o.taskQueue {
		select {
		case <-o.ctx.Done():
			return
		default:
			o.processTask(task)
		}
	}
}

// processTask processes a single task
func (o *Orchestrator) processTask(task *Task) {
	o.mu.Lock()
	if o.running[task.ID] {
		o.mu.Unlock()
		return
	}
	o.running[task.ID] = true
	o.mu.Unlock()

	defer func() {
		o.mu.Lock()
		delete(o.running, task.ID)
		o.mu.Unlock()
	}()

	logging.WithTask(task.ID).Info("Processing task", slog.String("title", task.Document.Title))
	o.monitor.Start(task.ID)

	// Notify Slack
	if o.notifier != nil {
		_ = o.notifier.TaskStarted(o.ctx, task.ID, task.Document.Title)
	}

	// Execute task
	// Priority resolution (GH-2386):
	// - Non-Linear adapters (GitHub/GitLab/Jira/Asana/Plane) set task.Priority directly.
	// - Linear adapter populates task.Ticket; prefer Ticket.Priority when present.
	// - task.Ticket is nil for all non-Linear adapters — must guard against deref (GH-2384).
	priority := int(task.Priority)
	if task.Ticket != nil {
		priority = task.Ticket.Priority
	}
	execTask := &executor.Task{
		ID:            task.ID,
		Title:         task.Document.Title,
		Description:   task.Document.Markdown,
		Priority:      priority,
		ProjectPath:   task.ProjectPath,
		Branch:        task.Branch,
		SourceAdapter: task.SourceAdapter,
	}

	result, err := o.runner.Execute(o.ctx, execTask)
	if err != nil {
		logging.WithTask(task.ID).Error("Task execution error", slog.Any("error", err))
		o.monitor.Fail(task.ID, err.Error())
		if o.notifier != nil {
			_ = o.notifier.TaskFailed(o.ctx, task.ID, task.Document.Title, err.Error())
		}
		o.fireCompletion(task.ID, "", false, err.Error())
		return
	}

	if !result.Success {
		logging.WithTask(task.ID).Error("Task failed", slog.String("error", result.Error))
		o.monitor.Fail(task.ID, result.Error)
		if o.notifier != nil {
			_ = o.notifier.TaskFailed(o.ctx, task.ID, task.Document.Title, result.Error)
		}
		o.fireCompletion(task.ID, "", false, result.Error)
		return
	}

	logging.WithTask(task.ID).Info("Task completed", slog.Duration("duration", result.Duration))
	o.monitor.Complete(task.ID, result.PRUrl)

	// Notify Slack
	if o.notifier != nil {
		_ = o.notifier.TaskCompleted(o.ctx, task.ID, task.Document.Title, result.PRUrl)
	}

	o.fireCompletion(task.ID, result.PRUrl, true, "")
}

// handleProgress handles progress updates from the executor
func (o *Orchestrator) handleProgress(taskID, phase string, progress int, message string) {
	o.monitor.UpdateProgress(taskID, phase, progress, message)

	// Optionally notify Slack on significant progress
	if progress > 0 && progress%25 == 0 && o.notifier != nil {
		_ = o.notifier.TaskProgress(o.ctx, taskID, phase, progress)
	}

	// Forward to external callback if registered
	o.mu.Lock()
	cb := o.progressCallback
	o.mu.Unlock()
	if cb != nil {
		cb(taskID, phase, progress, message)
	}
}

// fireCompletion calls the completion callback if registered
func (o *Orchestrator) fireCompletion(taskID, prURL string, success bool, errMsg string) {
	o.mu.Lock()
	cb := o.completionCallback
	o.mu.Unlock()
	if cb != nil {
		cb(taskID, prURL, success, errMsg)
	}
}

// OnProgress registers an external callback for task progress updates
func (o *Orchestrator) OnProgress(callback func(taskID, phase string, progress int, message string)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.progressCallback = callback
}

// OnCompletion registers an external callback for task completion events.
// The callback receives taskID, prURL (empty if failed), success flag, and error message (empty if success).
func (o *Orchestrator) OnCompletion(callback func(taskID, prURL string, success bool, errMsg string)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.completionCallback = callback
}

// OnToken registers a callback for token usage updates on the underlying runner.
func (o *Orchestrator) OnToken(name string, callback func(taskID string, inputTokens, outputTokens int64, modelName string)) {
	o.runner.AddTokenCallback(name, callback)
}

// saveTaskDocument saves a task document to the project
func (o *Orchestrator) saveTaskDocument(projectPath string, doc *TaskDocument) error {
	taskDir := filepath.Join(projectPath, ".agent", "tasks")
	if err := os.MkdirAll(taskDir, 0755); err != nil {
		return err
	}

	filename := filepath.Join(taskDir, fmt.Sprintf("%s.md", doc.ID))
	return os.WriteFile(filename, []byte(doc.Markdown), 0644)
}

// GetTaskStates returns current task states
func (o *Orchestrator) GetTaskStates() []*executor.TaskState {
	return o.monitor.GetAll()
}

// GetRunningTasks returns currently running tasks
func (o *Orchestrator) GetRunningTasks() []*executor.TaskState {
	return o.monitor.GetRunning()
}

// ReconcileWithStore corrects any orchestrator-tracked task whose executions
// row has already reached a terminal status while the in-memory monitor
// still shows it as running/queued/pending — a card whose Complete/Fail
// callback never fired (no-commit failure, externally closed PR) would
// otherwise be stuck displaying "running" forever. See
// executor.Monitor.ReconcileWithStore (GH-4490).
func (o *Orchestrator) ReconcileWithStore(store *memory.Store) error {
	return o.monitor.ReconcileWithStore(store)
}

// SetAlertProcessor sets the alert processor on the underlying runner for task lifecycle events.
// The processor interface is satisfied by alerts.Engine.
func (o *Orchestrator) SetAlertProcessor(processor executor.AlertEventProcessor) {
	o.runner.SetAlertProcessor(processor)
}

// SuppressProgressLogs disables slog output for progress updates.
// Use this when a visual progress display is active to prevent log spam.
func (o *Orchestrator) SuppressProgressLogs(suppress bool) {
	o.runner.SuppressProgressLogs(suppress)
}

// SetQualityCheckerFactory sets the factory for creating quality checkers.
// The factory is called for each task to create a task-specific quality checker.
// Quality gates run after task execution to validate code quality before PR creation.
func (o *Orchestrator) SetQualityCheckerFactory(factory executor.QualityCheckerFactory) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.qualityCheckerFactory = factory
	// Also set on the runner for direct execution
	o.runner.SetQualityCheckerFactory(factory)
}

// SetContractDependencyLookup sets the lookup used by the executor's
// Contract Evidence gate (GH-5009/GH-5013) to resolve a task's project's
// configured contract dependencies. Mirrors SetQualityCheckerFactory's
// bridging shape so main.go can wire it without an import cycle.
func (o *Orchestrator) SetContractDependencyLookup(lookup executor.ContractDependencyLookup) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.contractDependencyLookup = lookup
	// Also set on the runner for direct execution
	o.runner.SetContractDependencyLookup(lookup)
}

// SetNavigatorEnabledLookup sets the per-project Navigator opt-in lookup used
// by the executor's Navigator copy-back (GH-5710).
func (o *Orchestrator) SetNavigatorEnabledLookup(lookup executor.NavigatorEnabledLookup) {
	o.runner.SetNavigatorEnabledLookup(lookup)
}

// SetAgentTokenRepoLookup sets the lookup of the repository a run_as_user run
// gets a read token for (TASK-651).
func (o *Orchestrator) SetAgentTokenRepoLookup(lookup executor.AgentTokenRepoLookup) {
	o.runner.SetAgentTokenRepoLookup(lookup)
}

// AgentTokenRepoLookup returns the repository lookup of the read token its
// runner asks, nil when none: the wiring tests of the callers call it.
func (o *Orchestrator) AgentTokenRepoLookup() executor.AgentTokenRepoLookup {
	return o.runner.AgentTokenRepoLookup()
}

// SetContractContentFetcher sets the fetcher used by the executor's
// Contract Evidence gate (GH-5009/GH-5011/GH-5022) to independently verify
// a citation's producer source. Mirrors SetContractDependencyLookup's
// bridging shape so main.go can wire it without an import cycle.
func (o *Orchestrator) SetContractContentFetcher(fetcher executor.ContractContentFetcher) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.contractContentFetcher = fetcher
	// Also set on the runner for direct execution
	o.runner.SetContractContentFetcher(fetcher)
}

// extractLabelNames extracts label names from Linear labels
func extractLabelNames(labels []linear.Label) []string {
	names := make([]string, len(labels))
	for i, label := range labels {
		names[i] = label.Name
	}
	return names
}

// ProcessGithubTicket processes a new ticket from GitHub Issues
func (o *Orchestrator) ProcessGithubTicket(ctx context.Context, task *github.TaskInfo, projectPath string) error {
	// Convert GitHub task to task document via bridge
	ticket := &TicketData{
		ID:          task.ID,
		Identifier:  task.ID, // GH-42 format
		Title:       task.Title,
		Description: task.Description,
		Priority:    int(task.Priority),
		Labels:      task.Labels,
	}

	doc, err := o.bridge.PlanTicket(ctx, ticket)
	if err != nil {
		return fmt.Errorf("failed to plan ticket: %w", err)
	}

	// Save task document
	if err := o.saveTaskDocument(projectPath, doc); err != nil {
		logging.WithComponent("orchestrator").Warn("Failed to save task document", slog.Any("error", err))
	}

	// Create internal task
	internalTask := &Task{
		ID:          doc.ID,
		Document:    doc,
		ProjectPath: projectPath,
		Branch:      fmt.Sprintf("pilot/%s", task.ID),
		Priority:    float64(task.Priority),
	}

	// Queue task
	o.QueueTask(internalTask)

	return nil
}

// ProcessGitlabTicket processes a new ticket from GitLab Issues
func (o *Orchestrator) ProcessGitlabTicket(ctx context.Context, task *gitlab.TaskInfo, projectPath string) error {
	// Convert GitLab task to task document via bridge
	ticket := &TicketData{
		ID:          task.ID,
		Identifier:  task.ID, // GL-42 format
		Title:       task.Title,
		Description: task.Description,
		Priority:    int(task.Priority),
		Labels:      task.Labels,
	}

	doc, err := o.bridge.PlanTicket(ctx, ticket)
	if err != nil {
		return fmt.Errorf("failed to plan ticket: %w", err)
	}

	// Save task document
	if err := o.saveTaskDocument(projectPath, doc); err != nil {
		logging.WithComponent("orchestrator").Warn("Failed to save task document", slog.Any("error", err))
	}

	// Create internal task
	internalTask := &Task{
		ID:          doc.ID,
		Document:    doc,
		ProjectPath: projectPath,
		Branch:      fmt.Sprintf("pilot/%s", task.ID),
		Priority:    float64(task.Priority),
	}

	// Queue task
	o.QueueTask(internalTask)

	return nil
}

// ProcessJiraTicket processes a new ticket from Jira
func (o *Orchestrator) ProcessJiraTicket(ctx context.Context, task *jira.TaskInfo, projectPath string) error {
	// Convert Jira task to task document via bridge
	ticket := &TicketData{
		ID:          task.ID,
		Identifier:  task.IssueKey, // PROJ-123 format
		Title:       task.Title,
		Description: task.Description,
		Priority:    int(task.Priority),
		Labels:      task.Labels,
	}

	doc, err := o.bridge.PlanTicket(ctx, ticket)
	if err != nil {
		return fmt.Errorf("failed to plan ticket: %w", err)
	}

	// Save task document
	if err := o.saveTaskDocument(projectPath, doc); err != nil {
		logging.WithComponent("orchestrator").Warn("Failed to save task document", slog.Any("error", err))
	}

	// Create internal task
	internalTask := &Task{
		ID:          doc.ID,
		Document:    doc,
		ProjectPath: projectPath,
		Branch:      fmt.Sprintf("pilot/%s", task.IssueKey),
		Priority:    float64(task.Priority),
	}

	// Queue task
	o.QueueTask(internalTask)

	return nil
}

// ProcessAsanaTicket processes a new ticket from Asana (GH-2044)
func (o *Orchestrator) ProcessAsanaTicket(ctx context.Context, task *asana.TaskInfo, projectPath string) error {
	ticket := &TicketData{
		ID:          task.ID,
		Identifier:  task.ID,
		Title:       task.Title,
		Description: task.Description,
		Priority:    int(task.Priority),
		Labels:      task.Labels,
		Project:     task.ProjectName,
	}

	doc, err := o.bridge.PlanTicket(ctx, ticket)
	if err != nil {
		return fmt.Errorf("failed to plan ticket: %w", err)
	}

	if err := o.saveTaskDocument(projectPath, doc); err != nil {
		logging.WithComponent("orchestrator").Warn("Failed to save task document", slog.Any("error", err))
	}

	internalTask := &Task{
		ID:          doc.ID,
		Document:    doc,
		ProjectPath: projectPath,
		Branch:      fmt.Sprintf("pilot/%s", task.ID),
		Priority:    float64(task.Priority),
	}

	o.QueueTask(internalTask)

	return nil
}

// ProcessAsanaIssueEvent processes a normalized SDK IssueEvent from the Asana polling path.
// ev.SequenceID is already "ASANA-<GID>" (prefixed by the SDK adapter) — used directly to avoid
// the ASANA-ASANA-N double-prefix that would result from re-applying a prefix.
func (o *Orchestrator) ProcessAsanaIssueEvent(ctx context.Context, ev sdkcore.IssueEvent, projectPath string) error {
	ticket := &TicketData{
		ID:          ev.IssueID,
		Identifier:  ev.SequenceID,
		Title:       ev.Title,
		Description: ev.Body,
		Priority:    sdkshim.PriorityFromSDK(ev.Priority),
		Labels:      ev.Labels,
	}

	doc, err := o.bridge.PlanTicket(ctx, ticket)
	if err != nil {
		return fmt.Errorf("failed to plan ticket: %w", err)
	}

	if err := o.saveTaskDocument(projectPath, doc); err != nil {
		logging.WithComponent("orchestrator").Warn("Failed to save task document", slog.Any("error", err))
	}

	internalTask := &Task{
		ID:          doc.ID,
		Document:    doc,
		ProjectPath: projectPath,
		Branch:      fmt.Sprintf("pilot/%s", ev.SequenceID),
		Priority:    float64(sdkshim.PriorityFromSDK(ev.Priority)),
	}

	o.QueueTask(internalTask)

	return nil
}

// ProcessPlaneTicket processes a new ticket from Plane (GH-2044)
func (o *Orchestrator) ProcessPlaneTicket(ctx context.Context, item *plane.WebhookWorkItemData, projectPath string) error {
	ticket := planeWebhookTicket(item)
	seqStr := ticket.Identifier

	doc, err := o.bridge.PlanTicket(ctx, ticket)
	if err != nil {
		return fmt.Errorf("failed to plan ticket: %w", err)
	}

	if err := o.saveTaskDocument(projectPath, doc); err != nil {
		logging.WithComponent("orchestrator").Warn("Failed to save task document", slog.Any("error", err))
	}

	internalTask := &Task{
		ID:          doc.ID,
		Document:    doc,
		ProjectPath: projectPath,
		Branch:      "pilot/" + seqStr,
		Priority:    float64(ticket.Priority),
	}

	o.QueueTask(internalTask)

	return nil
}

// planeWebhookTicket builds the ticket of a Plane webhook work item: the
// title, the description and the priority, as the poll path does.
func planeWebhookTicket(item *plane.WebhookWorkItemData) *TicketData {
	return &TicketData{
		ID:          item.ID,
		Identifier:  "PLANE-" + strconv.Itoa(item.SequenceID),
		Title:       item.Name,
		Description: item.DescriptionStripped,
		Priority:    planePriority(string(item.Priority)),
	}
}

// planePriority maps the text priority of a Plane webhook work item to the
// Pilot priority. Plane uses the same five words as the SDK (urgent, high,
// medium, low, none), so the poll path's table in sdkshim.PriorityFromSDK
// gives the same number for the same word. Case and spaces do not matter; any
// other text gives no priority.
func planePriority(p string) int {
	return sdkshim.PriorityFromSDK(strings.ToLower(strings.TrimSpace(p)))
}

// ProcessPlaneIssueEvent processes a normalized SDK IssueEvent from the Plane polling path.
// ev.SequenceID is already "PLANE-42" (prefixed by the SDK adapter) — used directly to avoid
// the PLANE-PLANE-N double-prefix that would result from re-applying fmt.Sprintf("PLANE-%d",...).
func (o *Orchestrator) ProcessPlaneIssueEvent(ctx context.Context, ev sdkcore.IssueEvent, projectPath string) error {
	ticket := &TicketData{
		ID:          ev.IssueID,
		Identifier:  ev.SequenceID,
		Title:       ev.Title,
		Description: ev.Body,
		Priority:    sdkshim.PriorityFromSDK(ev.Priority),
		Labels:      ev.Labels,
	}

	doc, err := o.bridge.PlanTicket(ctx, ticket)
	if err != nil {
		return fmt.Errorf("failed to plan ticket: %w", err)
	}

	if err := o.saveTaskDocument(projectPath, doc); err != nil {
		logging.WithComponent("orchestrator").Warn("Failed to save task document", slog.Any("error", err))
	}

	internalTask := &Task{
		ID:          doc.ID,
		Document:    doc,
		ProjectPath: projectPath,
		Branch:      fmt.Sprintf("pilot/%s", ev.SequenceID),
		Priority:    float64(sdkshim.PriorityFromSDK(ev.Priority)),
	}

	o.QueueTask(internalTask)

	return nil
}

// ProcessAzureDevOpsIssueEvent processes a normalized SDK IssueEvent from the AzureDevOps polling path.
// ev.SequenceID is already in "AZDO-42" form — used directly as Identifier to avoid double-prefixing.
func (o *Orchestrator) ProcessAzureDevOpsIssueEvent(ctx context.Context, ev sdkcore.IssueEvent, projectPath string) error {
	ticket := &TicketData{
		ID:          ev.IssueID,
		Identifier:  ev.SequenceID,
		Title:       ev.Title,
		Description: ev.Body,
		Priority:    sdkshim.PriorityFromSDK(ev.Priority),
		Labels:      ev.Labels,
	}

	doc, err := o.bridge.PlanTicket(ctx, ticket)
	if err != nil {
		return fmt.Errorf("failed to plan ticket: %w", err)
	}

	if err := o.saveTaskDocument(projectPath, doc); err != nil {
		logging.WithComponent("orchestrator").Warn("Failed to save task document", slog.Any("error", err))
	}

	internalTask := &Task{
		ID:          doc.ID,
		Document:    doc,
		ProjectPath: projectPath,
		Branch:      fmt.Sprintf("pilot/%s", ev.SequenceID),
		Priority:    float64(sdkshim.PriorityFromSDK(ev.Priority)),
	}

	o.QueueTask(internalTask)

	return nil
}
