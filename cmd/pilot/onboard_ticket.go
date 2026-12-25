// Package main provides the onboard ticket source setup stage.
// GH-1240: Ticket source setup for pilot onboard command.
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qf-studio/pilot/internal/adapters/asana"
	"github.com/qf-studio/pilot/internal/adapters/azuredevops"
	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/adapters/gitlab"
	"github.com/qf-studio/pilot/internal/adapters/jira"
	"github.com/qf-studio/pilot/internal/adapters/linear"
	"github.com/qf-studio/pilot/internal/adapters/plane"
	"github.com/qf-studio/pilot/internal/adapters/redact"
	"github.com/qf-studio/pilot/internal/config"
)

// TicketSource represents an available ticket source adapter
type TicketSource struct {
	Name        string
	Description string
	SetupFunc   func(*OnboardState) error
	IsEnabled   func(*config.Config) bool
}

// getTicketSourcesForPersona returns available ticket sources based on persona
func getTicketSourcesForPersona(persona Persona) []TicketSource {
	allSources := []TicketSource{
		{
			Name:        "GitHub Issues",
			Description: "Track issues in GitHub repositories",
			SetupFunc:   onboardGitHubTickets,
			IsEnabled:   func(cfg *config.Config) bool { return cfg.Adapters.GitHub != nil && cfg.Adapters.GitHub.Enabled },
		},
		{
			Name:        "Linear",
			Description: "Modern issue tracking for software teams",
			SetupFunc:   onboardLinearTickets,
			IsEnabled:   func(cfg *config.Config) bool { return cfg.Adapters.Linear != nil && cfg.Adapters.Linear.Enabled },
		},
		{
			Name:        "Jira",
			Description: "Atlassian's project management tool",
			SetupFunc:   onboardJiraTickets,
			IsEnabled:   func(cfg *config.Config) bool { return cfg.Adapters.Jira != nil && cfg.Adapters.Jira.Enabled },
		},
		{
			Name:        "GitLab Issues",
			Description: "Track issues in GitLab projects",
			SetupFunc:   onboardGitLabTickets,
			IsEnabled:   func(cfg *config.Config) bool { return cfg.Adapters.GitLab != nil && cfg.Adapters.GitLab.Enabled },
		},
		{
			Name:        "Azure DevOps",
			Description: "Microsoft's DevOps work items",
			SetupFunc:   onboardAzureDevOpsTickets,
			IsEnabled: func(cfg *config.Config) bool {
				return cfg.Adapters.AzureDevOps != nil && cfg.Adapters.AzureDevOps.Enabled
			},
		},
		{
			Name:        "Asana",
			Description: "Task and project management",
			SetupFunc:   onboardAsanaTickets,
			IsEnabled:   func(cfg *config.Config) bool { return cfg.Adapters.Asana != nil && cfg.Adapters.Asana.Enabled },
		},
		// GH-6755: Plane stays last so the Solo and Team slices do not change.
		{
			Name:        "Plane",
			Description: "Open-source project tracking (cloud or self-hosted)",
			SetupFunc:   onboardPlaneTickets,
			IsEnabled:   func(cfg *config.Config) bool { return cfg.Adapters.Plane != nil && cfg.Adapters.Plane.Enabled },
		},
	}

	switch persona {
	case PersonaSolo:
		// Solo: GitHub only
		return allSources[:1]
	case PersonaTeam:
		// Team: GitHub, Linear, Jira
		return allSources[:3]
	case PersonaEnterprise:
		// Enterprise: All sources
		return allSources
	default:
		return allSources[:3]
	}
}

// onboardTicketSetup runs the ticket source setup stage
func onboardTicketSetup(state *OnboardState) error {
	sources := getTicketSourcesForPersona(state.Persona)

	// Show already configured sources
	configuredSources := []string{}
	for _, src := range sources {
		if src.IsEnabled(state.Config) {
			configuredSources = append(configuredSources, src.Name)
		}
	}

	if len(configuredSources) > 0 {
		fmt.Println()
		fmt.Println("Already configured:")
		for _, name := range configuredSources {
			fmt.Printf("  ✓ %s\n", name)
		}
		fmt.Println()
	}

	// For Solo persona with GitHub already configured, skip
	if state.Persona == PersonaSolo {
		if state.Config.Adapters.GitHub != nil && state.Config.Adapters.GitHub.Enabled {
			fmt.Println("  GitHub Issues already configured")
			return nil
		}
		// Solo goes straight to GitHub setup
		return onboardGitHubTickets(state)
	}

	// For Team/Enterprise, show selection menu
	for {
		availableSources := []TicketSource{}
		for _, src := range sources {
			if !src.IsEnabled(state.Config) {
				availableSources = append(availableSources, src)
			}
		}

		if len(availableSources) == 0 {
			fmt.Println("  All ticket sources configured")
			break
		}

		fmt.Println()
		fmt.Println("Where do your tickets live?")
		fmt.Println()
		for i, src := range availableSources {
			fmt.Printf("  %d  %s\n", i+1, src.Name)
		}
		fmt.Println()

		fmt.Print("▸ ")
		choice := readOnboardLine(state.Reader)
		if choice == "" {
			break
		}

		// Parse choice
		idx := 0
		if _, err := fmt.Sscanf(choice, "%d", &idx); err != nil || idx < 1 || idx > len(availableSources) {
			fmt.Println("  Invalid selection")
			continue
		}

		// Run setup for selected source
		selected := availableSources[idx-1]
		if err := selected.SetupFunc(state); err != nil {
			return err
		}

		// Ask if they want to add another
		fmt.Println()
		fmt.Print("Add another ticket source? [y/N]: ")
		if !readOnboardYesNo(state.Reader, false) {
			break
		}
	}

	return nil
}

// onboardGitHubTickets sets up GitHub Issues as a ticket source
func onboardGitHubTickets(state *OnboardState) error {
	fmt.Println()
	fmt.Println("GitHub Issues Setup")
	fmt.Println("─────────────────────────")

	restore := snapshotTicketSource(&state.Config.Adapters.GitHub, func(c *github.Config) {
		c.Polling = clonePtr(c.Polling)
	})

	// Initialize config if needed
	if state.Config.Adapters.GitHub == nil {
		state.Config.Adapters.GitHub = github.DefaultConfig()
	}

	// Check for token from environment first
	token := os.Getenv("GITHUB_TOKEN")
	if token != "" {
		fmt.Println("  Found $GITHUB_TOKEN in environment")
		fmt.Print("  Use this token? [Y/n]: ")
		if readOnboardYesNo(state.Reader, true) {
			state.Config.Adapters.GitHub.Token = token
		} else {
			token = ""
		}
	}

	// Prompt for token if not set
	if token == "" {
		fmt.Println()
		fmt.Println("  Create a token at: https://github.com/settings/tokens")
		fmt.Println("  Required scopes: repo")
		fmt.Print("  GitHub token: ")
		token = readOnboardLine(state.Reader)
		if token == "" {
			fmt.Println("  ○ Skipped - no token provided")
			restore()
			return nil
		}
		state.Config.Adapters.GitHub.Token = token
	}

	// Validate connection
	untested := ""
	fmt.Print("  Validating... ")
	if err := validateGitHubConn(token); err != nil {
		fmt.Printf("✗ %v\n", err)
		switch handleValidationFailure(state, "GitHub") {
		case validationRetry:
			restore()
			return onboardGitHubTickets(state)
		case validationSkip:
			restore()
			return nil
		}
		untested = onboardUntestedNote
	} else {
		fmt.Println("✓ Connected")
	}

	// Pre-fill repo from project config if available
	defaultRepo := ""
	if len(state.Config.Projects) > 0 && state.Config.Projects[0].GitHub != nil {
		gh := state.Config.Projects[0].GitHub
		if gh.Owner != "" && gh.Repo != "" {
			defaultRepo = gh.Owner + "/" + gh.Repo
		}
	}

	// Prompt for repo
	if defaultRepo != "" {
		fmt.Printf("  Repository [%s]: ", defaultRepo)
	} else {
		fmt.Print("  Repository (owner/repo): ")
	}
	repo := readOnboardLine(state.Reader)
	if repo == "" {
		repo = defaultRepo
	}
	if repo != "" {
		state.Config.Adapters.GitHub.Repo = repo
	}

	// Prompt for label
	fmt.Print("  Pilot label [pilot]: ")
	label := readOnboardLine(state.Reader)
	if label == "" {
		label = "pilot"
	}
	state.Config.Adapters.GitHub.PilotLabel = label

	// Enable polling
	if state.Config.Adapters.GitHub.Polling == nil {
		state.Config.Adapters.GitHub.Polling = &github.PollingConfig{
			Interval: 30 * time.Second,
			Label:    label,
		}
	}
	state.Config.Adapters.GitHub.Polling.Enabled = true
	state.Config.Adapters.GitHub.Polling.Label = label

	state.Config.Adapters.GitHub.Enabled = true
	fmt.Printf("  ✓ GitHub Issues configured%s\n", untested)

	return nil
}

// onboardLinearTickets sets up Linear as a ticket source
func onboardLinearTickets(state *OnboardState) error {
	fmt.Println()
	fmt.Println("Linear Setup")
	fmt.Println("─────────────────────────")

	restore := snapshotTicketSource(&state.Config.Adapters.Linear, func(c *linear.Config) {
		c.Polling = clonePtr(c.Polling)
	})

	// Initialize config if needed
	if state.Config.Adapters.Linear == nil {
		state.Config.Adapters.Linear = linear.DefaultConfig()
	}

	// Check for API key from environment first
	apiKey := os.Getenv("LINEAR_API_KEY")
	if apiKey != "" {
		fmt.Println("  Found $LINEAR_API_KEY in environment")
		fmt.Print("  Use this key? [Y/n]: ")
		if readOnboardYesNo(state.Reader, true) {
			state.Config.Adapters.Linear.APIKey = apiKey
		} else {
			apiKey = ""
		}
	}

	// Prompt for API key if not set
	if apiKey == "" {
		fmt.Println()
		fmt.Println("  Get your API key at: https://linear.app/settings/api")
		fmt.Print("  Linear API key: ")
		apiKey = readOnboardLine(state.Reader)
		if apiKey == "" {
			fmt.Println("  ○ Skipped - no API key provided")
			restore()
			return nil
		}
		state.Config.Adapters.Linear.APIKey = apiKey
	}

	// Validate connection
	untested := ""
	fmt.Print("  Validating... ")
	workspaceName, err := linearConnValidator(apiKey)
	if err != nil {
		fmt.Printf("✗ %v\n", err)
		switch handleValidationFailure(state, "Linear") {
		case validationRetry:
			restore()
			return onboardLinearTickets(state)
		case validationSkip:
			restore()
			return nil
		}
		untested = onboardUntestedNote
	} else {
		fmt.Printf("✓ Connected to %q\n", workspaceName)
	}

	// Prompt for team ID (optional)
	fmt.Print("  Team ID (Enter for all): ")
	teamID := readOnboardLine(state.Reader)
	if teamID != "" {
		state.Config.Adapters.Linear.TeamID = teamID
	}

	// Prompt for label
	fmt.Print("  Pilot label [pilot]: ")
	label := readOnboardLine(state.Reader)
	if label == "" {
		label = "pilot"
	}
	state.Config.Adapters.Linear.PilotLabel = label

	// Enable polling
	if state.Config.Adapters.Linear.Polling == nil {
		state.Config.Adapters.Linear.Polling = &linear.PollingConfig{
			Interval: 30 * time.Second,
		}
	}
	state.Config.Adapters.Linear.Polling.Enabled = true

	state.Config.Adapters.Linear.Enabled = true
	fmt.Printf("  ✓ Linear configured%s\n", untested)

	// Offer to set up GitHub for PR creation if not configured
	if state.Config.Adapters.GitHub == nil || !state.Config.Adapters.GitHub.Enabled {
		fmt.Println()
		fmt.Print("  Set up GitHub for PR creation? [Y/n]: ")
		if readOnboardYesNo(state.Reader, true) {
			if err := onboardGitHubTickets(state); err != nil {
				return err
			}
		}
	}

	return nil
}

// onboardJiraTickets sets up Jira as a ticket source
func onboardJiraTickets(state *OnboardState) error {
	fmt.Println()
	fmt.Println("Jira Setup")
	fmt.Println("─────────────────────────")

	restore := snapshotTicketSource(&state.Config.Adapters.Jira, func(c *jira.Config) {
		c.Polling = clonePtr(c.Polling)
	})

	// Initialize config if needed
	if state.Config.Adapters.Jira == nil {
		state.Config.Adapters.Jira = jira.DefaultConfig()
	}

	// Platform selection
	fmt.Println("  Platform:")
	fmt.Println("    1  Jira Cloud")
	fmt.Println("    2  Jira Server/Data Center")
	fmt.Print("  ▸ ")
	platformChoice := readOnboardLine(state.Reader)
	if platformChoice == "2" {
		state.Config.Adapters.Jira.Platform = jira.PlatformServer
	} else {
		state.Config.Adapters.Jira.Platform = jira.PlatformCloud
	}

	// Base URL
	fmt.Println()
	fmt.Println("  Example: https://company.atlassian.net")
	fmt.Print("  Base URL: ")
	baseURL := readOnboardLine(state.Reader)
	if baseURL == "" {
		fmt.Println("  ○ Skipped - no base URL provided")
		restore()
		return nil
	}
	state.Config.Adapters.Jira.BaseURL = strings.TrimSuffix(baseURL, "/")

	// Username
	if state.Config.Adapters.Jira.Platform == jira.PlatformCloud {
		fmt.Print("  Email address: ")
	} else {
		fmt.Print("  Username: ")
	}
	username := readOnboardLine(state.Reader)
	if username == "" {
		fmt.Println("  ○ Skipped - no username provided")
		restore()
		return nil
	}
	state.Config.Adapters.Jira.Username = username

	// API Token
	fmt.Println()
	if state.Config.Adapters.Jira.Platform == jira.PlatformCloud {
		fmt.Println("  Create a token at: https://id.atlassian.com/manage-profile/security/api-tokens")
	} else {
		fmt.Println("  Create a Personal Access Token in Jira settings")
	}
	fmt.Print("  API token: ")
	apiToken := readOnboardLine(state.Reader)
	if apiToken == "" {
		fmt.Println("  ○ Skipped - no API token provided")
		restore()
		return nil
	}
	state.Config.Adapters.Jira.APIToken = apiToken

	// Validate connection
	untested := ""
	fmt.Print("  Validating... ")
	if err := jiraConnValidator(state.Config.Adapters.Jira.BaseURL, username, apiToken); err != nil {
		fmt.Printf("✗ %v\n", err)
		switch handleValidationFailure(state, "Jira") {
		case validationRetry:
			restore()
			return onboardJiraTickets(state)
		case validationSkip:
			restore()
			return nil
		}
		untested = onboardUntestedNote
	} else {
		fmt.Println("✓ Connected")
	}

	// Project key
	fmt.Print("  Project key (e.g., PROJ): ")
	projectKey := readOnboardLine(state.Reader)
	if projectKey != "" {
		state.Config.Adapters.Jira.ProjectKey = projectKey
	}

	// Label
	fmt.Print("  Pilot label [pilot]: ")
	label := readOnboardLine(state.Reader)
	if label == "" {
		label = "pilot"
	}
	state.Config.Adapters.Jira.PilotLabel = label

	// Enable polling
	if state.Config.Adapters.Jira.Polling == nil {
		state.Config.Adapters.Jira.Polling = &jira.PollingConfig{
			Interval: 30 * time.Second,
		}
	}
	state.Config.Adapters.Jira.Polling.Enabled = true

	state.Config.Adapters.Jira.Enabled = true
	fmt.Printf("  ✓ Jira configured%s\n", untested)

	return nil
}

// onboardGitLabTickets sets up GitLab Issues as a ticket source
func onboardGitLabTickets(state *OnboardState) error {
	fmt.Println()
	fmt.Println("GitLab Issues Setup")
	fmt.Println("─────────────────────────")

	restore := snapshotTicketSource(&state.Config.Adapters.GitLab, func(c *gitlab.Config) {
		c.Polling = clonePtr(c.Polling)
	})

	// Initialize config if needed
	if state.Config.Adapters.GitLab == nil {
		state.Config.Adapters.GitLab = gitlab.DefaultConfig()
	}

	// Base URL
	fmt.Print("  Base URL [https://gitlab.com]: ")
	baseURL := readOnboardLine(state.Reader)
	if baseURL == "" {
		baseURL = "https://gitlab.com"
	}
	state.Config.Adapters.GitLab.BaseURL = strings.TrimSuffix(baseURL, "/")

	// Token
	fmt.Println()
	fmt.Println("  Create a token at: Settings > Access Tokens")
	fmt.Println("  Required scopes: api, read_repository")
	fmt.Print("  GitLab token: ")
	token := readOnboardLine(state.Reader)
	if token == "" {
		fmt.Println("  ○ Skipped - no token provided")
		restore()
		return nil
	}
	state.Config.Adapters.GitLab.Token = token

	// Validate connection
	untested := ""
	fmt.Print("  Validating... ")
	if err := gitLabConnValidator(baseURL, token); err != nil {
		fmt.Printf("✗ %v\n", err)
		switch handleValidationFailure(state, "GitLab") {
		case validationRetry:
			restore()
			return onboardGitLabTickets(state)
		case validationSkip:
			restore()
			return nil
		}
		untested = onboardUntestedNote
	} else {
		fmt.Println("✓ Connected")
	}

	// Project path
	fmt.Println()
	fmt.Println("  Example: namespace/project")
	fmt.Print("  Project path: ")
	projectPath := readOnboardLine(state.Reader)
	if projectPath != "" {
		state.Config.Adapters.GitLab.Project = projectPath
	}

	// Label
	fmt.Print("  Pilot label [pilot]: ")
	label := readOnboardLine(state.Reader)
	if label == "" {
		label = "pilot"
	}
	state.Config.Adapters.GitLab.PilotLabel = label

	// Enable polling
	if state.Config.Adapters.GitLab.Polling == nil {
		state.Config.Adapters.GitLab.Polling = &gitlab.PollingConfig{
			Interval: 30 * time.Second,
			Label:    label,
		}
	}
	state.Config.Adapters.GitLab.Polling.Enabled = true
	state.Config.Adapters.GitLab.Polling.Label = label

	state.Config.Adapters.GitLab.Enabled = true
	fmt.Printf("  ✓ GitLab Issues configured%s\n", untested)

	return nil
}

// onboardAzureDevOpsTickets sets up Azure DevOps work items as a ticket source
func onboardAzureDevOpsTickets(state *OnboardState) error {
	fmt.Println()
	fmt.Println("Azure DevOps Setup")
	fmt.Println("─────────────────────────")

	restore := snapshotTicketSource(&state.Config.Adapters.AzureDevOps, func(c *azuredevops.Config) {
		c.Polling = clonePtr(c.Polling)
	})

	// Initialize config if needed
	if state.Config.Adapters.AzureDevOps == nil {
		state.Config.Adapters.AzureDevOps = azuredevops.DefaultConfig()
	}

	// Organization
	fmt.Println("  Example: https://dev.azure.com/myorg → organization is 'myorg'")
	fmt.Print("  Organization: ")
	org := readOnboardLine(state.Reader)
	if org == "" {
		fmt.Println("  ○ Skipped - no organization provided")
		restore()
		return nil
	}
	state.Config.Adapters.AzureDevOps.Organization = org

	// Project
	fmt.Print("  Project: ")
	project := readOnboardLine(state.Reader)
	if project == "" {
		fmt.Println("  ○ Skipped - no project provided")
		restore()
		return nil
	}
	state.Config.Adapters.AzureDevOps.Project = project

	// Personal Access Token
	fmt.Println()
	fmt.Println("  Create a PAT at: User Settings > Personal Access Tokens")
	fmt.Println("  Required scopes: Work Items (Read & Write), Code (Read & Write)")
	fmt.Print("  Personal Access Token: ")
	pat := readOnboardLine(state.Reader)
	if pat == "" {
		fmt.Println("  ○ Skipped - no PAT provided")
		restore()
		return nil
	}
	state.Config.Adapters.AzureDevOps.PAT = pat

	// Validate connection
	untested := ""
	fmt.Print("  Validating... ")
	if err := azureDevOpsConnValidator(org, project, pat); err != nil {
		fmt.Printf("✗ %v\n", err)
		switch handleValidationFailure(state, "Azure DevOps") {
		case validationRetry:
			restore()
			return onboardAzureDevOpsTickets(state)
		case validationSkip:
			restore()
			return nil
		}
		untested = onboardUntestedNote
	} else {
		fmt.Println("✓ Connected")
	}

	// Tag (Azure uses tags, not labels)
	fmt.Print("  Pilot tag [pilot]: ")
	tag := readOnboardLine(state.Reader)
	if tag == "" {
		tag = "pilot"
	}
	state.Config.Adapters.AzureDevOps.PilotTag = tag

	// Enable polling
	if state.Config.Adapters.AzureDevOps.Polling == nil {
		state.Config.Adapters.AzureDevOps.Polling = &azuredevops.PollingConfig{
			Interval: 30 * time.Second,
		}
	}
	state.Config.Adapters.AzureDevOps.Polling.Enabled = true

	state.Config.Adapters.AzureDevOps.Enabled = true
	fmt.Printf("  ✓ Azure DevOps configured%s\n", untested)

	return nil
}

// onboardAsanaTickets sets up Asana as a ticket source
func onboardAsanaTickets(state *OnboardState) error {
	fmt.Println()
	fmt.Println("Asana Setup")
	fmt.Println("─────────────────────────")

	restore := snapshotTicketSource(&state.Config.Adapters.Asana, func(c *asana.Config) {
		c.Polling = clonePtr(c.Polling)
	})

	// Initialize config if needed
	if state.Config.Adapters.Asana == nil {
		state.Config.Adapters.Asana = asana.DefaultConfig()
	}

	// Access Token
	fmt.Println()
	fmt.Println("  Create a token at: https://app.asana.com/0/developer-console")
	fmt.Println("  Go to Personal access tokens > Create new token")
	fmt.Print("  Access token: ")
	token := readOnboardLine(state.Reader)
	if token == "" {
		fmt.Println("  ○ Skipped - no token provided")
		restore()
		return nil
	}
	state.Config.Adapters.Asana.AccessToken = token

	// Validate connection
	untested := ""
	fmt.Print("  Validating... ")
	workspaces, err := asanaConnValidator(token)
	if err != nil {
		fmt.Printf("✗ %v\n", err)
		switch handleValidationFailure(state, "Asana") {
		case validationRetry:
			restore()
			return onboardAsanaTickets(state)
		case validationSkip:
			restore()
			return nil
		}
		untested = onboardUntestedNote
	} else {
		fmt.Println("✓ Connected")
	}

	// Workspace selection
	if len(workspaces) > 1 {
		fmt.Println()
		fmt.Println("  Select workspace:")
		for i, ws := range workspaces {
			fmt.Printf("    %d  %s\n", i+1, ws)
		}
		fmt.Print("  ▸ ")
		wsChoice := readOnboardLine(state.Reader)
		idx := 0
		if _, err := fmt.Sscanf(wsChoice, "%d", &idx); err == nil && idx >= 1 && idx <= len(workspaces) {
			// Workspace ID would be extracted from the validation response
			// For now, store the name and let the actual adapter handle lookup
			fmt.Printf("  Selected: %s\n", workspaces[idx-1])
		}
	} else if len(workspaces) == 1 {
		fmt.Printf("  Workspace: %s\n", workspaces[0])
	}

	// Prompt for workspace ID if needed
	fmt.Print("  Workspace ID (from URL): ")
	workspaceID := readOnboardLine(state.Reader)
	if workspaceID != "" {
		state.Config.Adapters.Asana.WorkspaceID = workspaceID
	}

	// Tag
	fmt.Print("  Pilot tag [pilot]: ")
	tag := readOnboardLine(state.Reader)
	if tag == "" {
		tag = "pilot"
	}
	state.Config.Adapters.Asana.PilotTag = tag

	// Enable polling
	if state.Config.Adapters.Asana.Polling == nil {
		state.Config.Adapters.Asana.Polling = &asana.PollingConfig{
			Interval: 30 * time.Second,
		}
	}
	state.Config.Adapters.Asana.Polling.Enabled = true

	state.Config.Adapters.Asana.Enabled = true
	fmt.Printf("  ✓ Asana configured%s\n", untested)

	return nil
}

// planeValidateTimeout bounds the one live request of the Plane connection test.
const planeValidateTimeout = 10 * time.Second

// planeConnValidator runs the Plane connection test; a test swaps in a fake.
var planeConnValidator = validatePlaneConn

// validatePlaneConn tests the key, the workspace slug and the first project ID
// of cfg with the verifier of the adapter package (one labels request).
func validatePlaneConn(cfg *plane.Config) error {
	ctx, cancel := context.WithTimeout(context.Background(), planeValidateTimeout)
	defer cancel()
	return plane.NewVerifier(cfg).Verify(ctx)
}

// onboardPlaneTickets sets up Plane as a ticket source (GH-6755).
func onboardPlaneTickets(state *OnboardState) error {
	fmt.Println()
	fmt.Println("Plane Setup")
	fmt.Println("─────────────────────────")

	restore := snapshotTicketSource(&state.Config.Adapters.Plane, func(c *plane.Config) {
		c.Polling = clonePtr(c.Polling)
		c.ProjectIDs = slices.Clone(c.ProjectIDs)
	})

	// Initialize config if needed
	if state.Config.Adapters.Plane == nil {
		state.Config.Adapters.Plane = plane.DefaultConfig()
	}
	cfg := state.Config.Adapters.Plane

	// Base URL — a self-hosted server gives its own URL
	defaultURL := cfg.BaseURL
	if defaultURL == "" {
		defaultURL = plane.DefaultConfig().BaseURL
	}
	fmt.Printf("  Base URL [%s]: ", defaultURL)
	baseURL := readOnboardLine(state.Reader)
	if baseURL == "" {
		baseURL = defaultURL
	}

	// API key
	fmt.Println()
	fmt.Println("  Create a key at: Workspace settings > API tokens")
	fmt.Print("  API key: ")
	apiKey := readOnboardLine(state.Reader)
	if apiKey == "" {
		fmt.Println("  ○ Skipped - no API key provided")
		restore()
		return nil
	}

	// Workspace slug — required, asked one more time on an empty answer
	fmt.Println("  Example: https://app.plane.so/my-team/ → workspace slug is 'my-team'")
	fmt.Print("  Workspace slug: ")
	slug := readOnboardLine(state.Reader)
	if slug == "" {
		fmt.Print("  Workspace slug is required: ")
		slug = readOnboardLine(state.Reader)
	}
	if slug == "" {
		fmt.Println("  ○ Skipped - no workspace slug provided")
		restore()
		return nil
	}

	// Project IDs — one line, comma-separated, at least one
	fmt.Print("  Project IDs (comma-separated): ")
	projectIDs := splitPlaneProjectIDs(readOnboardLine(state.Reader))
	if len(projectIDs) == 0 {
		fmt.Println("  ○ Skipped - no project ID provided")
		restore()
		return nil
	}

	// Pilot label
	fmt.Print("  Pilot label [pilot]: ")
	label := readOnboardLine(state.Reader)
	if label == "" {
		label = "pilot"
	}

	cfg.BaseURL = baseURL
	cfg.APIKey = apiKey
	cfg.WorkspaceSlug = slug
	cfg.ProjectIDs = projectIDs
	cfg.PilotLabel = label

	// Validate connection
	untested := ""
	fmt.Print("  Validating... ")
	if err := planeConnValidator(cfg); err != nil {
		// Decision: the verifier already keeps the key out of its errors; the
		// wizard masks it again so no future error path can print it.
		fmt.Printf("✗ %s\n", strings.ReplaceAll(err.Error(), apiKey, "***"))
		switch handleValidationFailure(state, "Plane") {
		case validationRetry:
			restore()
			return onboardPlaneTickets(state)
		case validationSkip:
			restore()
			return nil
		}
		untested = onboardUntestedNote
	} else {
		fmt.Println("✓ Connected")
	}

	// Enable polling (interval of configs/pilot.example.yaml)
	if cfg.Polling == nil {
		cfg.Polling = &plane.PollingConfig{
			Interval: 30 * time.Second,
		}
	}
	cfg.Polling.Enabled = true

	cfg.Enabled = true
	fmt.Printf("  ✓ Plane configured — polling %d project(s)%s\n", len(projectIDs), untested)

	onboardPlaneProjectPairing(state)

	return nil
}

// onboardPlaneProjectPairing asks each project entry which polled Plane
// project it takes and sets its plane.project_id (GH-6764). With fewer than
// two project entries or fewer than two polled Plane projects it does nothing:
// every work item goes to the default project and no pairing is needed.
func onboardPlaneProjectPairing(state *OnboardState) {
	cfg := state.Config
	if cfg.Adapters == nil || cfg.Adapters.Plane == nil {
		return
	}
	planeIDs := cfg.Adapters.Plane.ProjectIDs
	var entries []*config.ProjectConfig
	for _, p := range cfg.Projects {
		if p != nil {
			entries = append(entries, p)
		}
	}
	if len(entries) < 2 || len(planeIDs) < 2 {
		return
	}

	fmt.Println()
	fmt.Println("  Pair each repository with the Plane project whose work items it takes:")
	for i, id := range planeIDs {
		fmt.Printf("    %d  %s\n", i+1, id)
	}

	taken := make(map[string]bool, len(planeIDs))
	for _, p := range entries {
		var offered []int
		for i, id := range planeIDs {
			if !taken[id] {
				offered = append(offered, i)
			}
		}

		// Decision: an earlier pairing is the default only while its ID is
		// still offered — a stale ID (not polled, or taken by an earlier entry)
		// would fail validateProjectPlane or route nothing, so it is dropped.
		current := -1
		if p.Plane != nil {
			for _, i := range offered {
				if planeIDs[i] == strings.TrimSpace(p.Plane.ProjectID) {
					current = i
				}
			}
			if current < 0 {
				fmt.Printf("  ! %s: pairing %q is not offered — removed\n", p.Name, p.Plane.ProjectID)
				p.Plane = nil
			}
		}
		if len(offered) == 0 {
			continue
		}

		choice := askPlanePairing(state, p.Name, offered, current)
		if choice < 0 {
			continue
		}
		p.Plane = &config.ProjectPlaneConfig{ProjectID: planeIDs[choice]}
		taken[planeIDs[choice]] = true
	}

	fmt.Println()
	for _, p := range entries {
		if p.Plane != nil {
			fmt.Printf("  ✓ %s takes the work items of Plane project %s\n", p.Name, p.Plane.ProjectID)
		}
	}
	defaultName := ""
	if def := cfg.GetDefaultProject(); def != nil {
		defaultName = def.Name
	}
	fmt.Printf("  ✓ Work items of the other Plane projects go to the default project (%s)\n", defaultName)
}

// askPlanePairing asks which offered Plane project (an index of the polled
// list) the entry name takes. current is the index of the entry's pairing, or
// -1; an empty answer returns current. An answer that is not an offered number
// is asked one more time, then counts as none (current). It returns -1 for none.
func askPlanePairing(state *OnboardState, name string, offered []int, current int) int {
	nums := make([]string, len(offered))
	for i, idx := range offered {
		nums[i] = strconv.Itoa(idx + 1)
	}
	hint := strings.Join(nums, ", ") + "; empty for none"
	if current >= 0 {
		hint = fmt.Sprintf("%s; empty keeps %d", strings.Join(nums, ", "), current+1)
	}

	for attempt := 0; attempt < 2; attempt++ {
		fmt.Printf("  %s — Plane project (%s): ", name, hint)
		answer := readOnboardLine(state.Reader)
		if answer == "" {
			return current
		}
		if n, err := strconv.Atoi(answer); err == nil {
			for _, idx := range offered {
				if idx == n-1 {
					return idx
				}
			}
		}
		fmt.Printf("  ! %q is not a number of the list\n", answer)
	}
	return current
}

// splitPlaneProjectIDs splits a comma-separated line into trimmed, non-empty IDs.
func splitPlaneProjectIDs(line string) []string {
	var ids []string
	for _, id := range strings.Split(line, ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// validationChoice is the answer of the user to a failed connection test.
type validationChoice int

const (
	validationRetry   validationChoice = iota // re-enter the credentials
	validationProceed                         // go on without a passed test
	validationSkip                            // leave the source as it was
)

// onboardUntestedNote ends the last line of a source set up without a passed
// connection test.
const onboardUntestedNote = " (connection not tested)"

// handleValidationFailure shows the options after a failed connection test and
// returns the choice of the user; the caller acts on it. An empty line, an
// unknown answer and the end of the input are validationSkip.
func handleValidationFailure(state *OnboardState, adapterName string) validationChoice {
	fmt.Println()
	fmt.Println("  1  Re-enter credentials")
	fmt.Println("  2  Continue without validation")
	fmt.Printf("  3  Skip %s\n", adapterName)
	fmt.Print("  ▸ ")

	choice := readOnboardLine(state.Reader)
	switch choice {
	case "1":
		return validationRetry
	case "2":
		fmt.Println("  ! Continuing without validation")
		return validationProceed
	default:
		fmt.Printf("  ○ Skipped %s\n", adapterName)
		return validationSkip
	}
}

// snapshotTicketSource copies the config of a ticket source and returns a func
// that puts the copy back; a nil config stays nil. detach replaces each pointer
// and slice of the copy that the set-up changes with its own copy.
func snapshotTicketSource[C any](source **C, detach func(*C)) (restore func()) {
	before := clonePtr(*source)
	if before != nil {
		detach(before)
	}
	return func() { *source = before }
}

// clonePtr returns a pointer to a shallow copy of *p, or nil for nil.
func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}

// Validation stubs - these will be replaced by onboard_validate.go (Issue 5)
// For now they return nil to allow compilation and testing

// The connection tests of the sources with a stub; a test swaps in a fake.
var (
	linearConnValidator      = validateLinearConn
	jiraConnValidator        = validateJiraConn
	gitLabConnValidator      = validateGitLabConn
	azureDevOpsConnValidator = validateAzureDevOpsConn
	asanaConnValidator       = validateAsanaConn
)

// newGitHubOnboardClient builds the client validateGitHubConn probes with.
// Injectable so tests can point it at a test server.
var newGitHubOnboardClient = github.NewClient

// validateGitHubConn checks the token against the GitHub API: the
// authenticated user, with the installation-token fallback of the verifier.
func validateGitHubConn(token string) error {
	if token == "" {
		return fmt.Errorf("token is required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := github.NewVerifier(newGitHubOnboardClient(token), "").Verify(ctx); err != nil {
		return fmt.Errorf("token refused: %w", redact.Error(err, token))
	}
	return nil
}

func validateLinearConn(apiKey string) (string, error) {
	// Stub: Will be implemented in onboard_validate.go (Issue 5)
	// Real implementation will call Linear API to get workspace name
	if apiKey == "" {
		return "", fmt.Errorf("API key is required")
	}
	return "Workspace", nil // Placeholder workspace name
}

func validateJiraConn(baseURL, username, apiToken string) error {
	// Stub: Will be implemented in onboard_validate.go (Issue 5)
	// Real implementation will call Jira API to verify credentials
	if baseURL == "" || username == "" || apiToken == "" {
		return fmt.Errorf("all fields are required")
	}
	return nil
}

func validateGitLabConn(baseURL, token string) error {
	// Stub: Will be implemented in onboard_validate.go (Issue 5)
	// Real implementation will call GitLab API to verify token
	if token == "" {
		return fmt.Errorf("token is required")
	}
	return nil
}

func validateAzureDevOpsConn(org, project, pat string) error {
	// Stub: Will be implemented in onboard_validate.go (Issue 5)
	// Real implementation will call Azure DevOps API to verify PAT
	if org == "" || project == "" || pat == "" {
		return fmt.Errorf("all fields are required")
	}
	return nil
}

func validateAsanaConn(token string) ([]string, error) {
	// Stub: Will be implemented in onboard_validate.go (Issue 5)
	// Real implementation will call Asana API to get workspaces
	if token == "" {
		return nil, fmt.Errorf("token is required")
	}
	return []string{"My Workspace"}, nil // Placeholder workspace list
}

// Helper functions for onboarding - aliases to functions in setup.go/onboard_helpers.go

func readOnboardLine(reader interface{ ReadString(byte) (string, error) }) string {
	line, _ := reader.ReadString('\n')
	return strings.TrimSpace(line)
}

func readOnboardYesNo(reader interface{ ReadString(byte) (string, error) }, defaultYes bool) bool {
	return readYesNo(reader.(*bufioReader), defaultYes)
}

type bufioReader = bufio.Reader
