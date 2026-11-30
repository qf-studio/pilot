package main

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/adapters/plane"
	"github.com/qf-studio/pilot/internal/adapters/slack"
	"github.com/qf-studio/pilot/internal/adapters/telegram"
	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/testutil"
)

// TestParseGitURL tests URL parsing for various git remote formats.
func TestParseGitURL(t *testing.T) {
	tests := []struct {
		name      string
		url       string
		wantOwner string
		wantRepo  string
		wantErr   bool
	}{
		{
			name:      "SSH URL",
			url:       "git@github.com:acme/backend.git",
			wantOwner: "acme",
			wantRepo:  "backend",
			wantErr:   false,
		},
		{
			name:      "HTTPS URL",
			url:       "https://github.com/acme/backend.git",
			wantOwner: "acme",
			wantRepo:  "backend",
			wantErr:   false,
		},
		{
			name:      "HTTPS without .git",
			url:       "https://github.com/acme/backend",
			wantOwner: "acme",
			wantRepo:  "backend",
			wantErr:   false,
		},
		{
			name:      "GitLab SSH URL",
			url:       "git@gitlab.com:ns/project.git",
			wantOwner: "ns",
			wantRepo:  "project",
			wantErr:   false,
		},
		{
			name:    "Invalid URL - no colon",
			url:     "invalid-url",
			wantErr: true,
		},
		{
			name:    "Invalid SSH URL",
			url:     "git@github.com",
			wantErr: true,
		},
		{
			name:    "Invalid HTTPS URL - no path",
			url:     "https://github.com",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			owner, repo, err := parseGitURL(tt.url)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseGitURL() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !tt.wantErr {
				if owner != tt.wantOwner {
					t.Errorf("parseGitURL() owner = %v, want %v", owner, tt.wantOwner)
				}
				if repo != tt.wantRepo {
					t.Errorf("parseGitURL() repo = %v, want %v", repo, tt.wantRepo)
				}
			}
		})
	}
}

// TestSelectOption tests option selection with mock reader input.
func TestSelectOption(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		options []string
		want    int
	}{
		{
			name:    "select first option",
			input:   "1\n",
			options: []string{"Option A", "Option B", "Option C"},
			want:    1,
		},
		{
			name:    "select third option",
			input:   "3\n",
			options: []string{"Option A", "Option B", "Option C"},
			want:    3,
		},
		{
			name:    "invalid then valid - returns default",
			input:   "abc\n",
			options: []string{"Option A", "Option B"},
			want:    1, // Default to first on invalid
		},
		{
			name:    "out of range - returns default",
			input:   "5\n",
			options: []string{"Option A", "Option B"},
			want:    1, // Default to first on out of range
		},
		{
			name:    "empty input - returns default",
			input:   "\n",
			options: []string{"Option A", "Option B"},
			want:    1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reader := bufio.NewReader(strings.NewReader(tt.input))
			got := selectOption(reader, "Select:", tt.options)
			if got != tt.want {
				t.Errorf("selectOption() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestPersonaRouting tests that persona selection routes to correct stage counts.
func TestPersonaRouting(t *testing.T) {
	tests := []struct {
		name              string
		persona           Persona
		wantStagesTotal   int
		wantTicketSources int
	}{
		{
			name:              "Solo persona",
			persona:           PersonaSolo,
			wantStagesTotal:   4,
			wantTicketSources: 1, // GitHub only
		},
		{
			name:              "Team persona",
			persona:           PersonaTeam,
			wantStagesTotal:   5,
			wantTicketSources: 3, // GitHub, Linear, Jira
		},
		{
			name:              "Enterprise persona",
			persona:           PersonaEnterprise,
			wantStagesTotal:   5,
			wantTicketSources: 7, // All sources (Plane last, GH-6755)
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create state with persona
			state := &OnboardState{
				Persona: tt.persona,
				Config:  config.DefaultConfig(),
			}

			// Set stage count based on persona (as done in runOnboard)
			switch state.Persona {
			case PersonaSolo:
				state.StagesTotal = 4
			case PersonaTeam, PersonaEnterprise:
				state.StagesTotal = 5
			}

			if state.StagesTotal != tt.wantStagesTotal {
				t.Errorf("StagesTotal = %v, want %v", state.StagesTotal, tt.wantStagesTotal)
			}

			// Check ticket sources for persona
			sources := getTicketSourcesForPersona(tt.persona)
			if len(sources) != tt.wantTicketSources {
				t.Errorf("ticket sources count = %v, want %v", len(sources), tt.wantTicketSources)
			}
		})
	}
}

// stubGitHubOnboardClient points validateGitHubConn at a test server for the
// length of the test, so no test reaches the real GitHub API.
func stubGitHubOnboardClient(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	orig := newGitHubOnboardClient
	newGitHubOnboardClient = func(token string) *github.Client {
		return github.NewClientWithBaseURL(token, srv.URL)
	}
	t.Cleanup(func() { newGitHubOnboardClient = orig })
}

// TestValidateGitHubConn: an empty token is refused before any API call.
func TestValidateGitHubConn(t *testing.T) {
	var calls int
	stubGitHubOnboardClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	})

	if err := validateGitHubConn(""); err == nil || !strings.Contains(err.Error(), "token is required") {
		t.Errorf("validateGitHubConn(\"\") error = %v, want token is required", err)
	}
	if calls != 0 {
		t.Errorf("API calls = %d, want 0", calls)
	}
}

// TestValidateGitHubConnAcceptsValidToken: the wizard asks GitHub for the
// authenticated user with the token and accepts the token the API accepts.
func TestValidateGitHubConnAcceptsValidToken(t *testing.T) {
	var userCalls int
	stubGitHubOnboardClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+testutil.FakeGitHubToken {
			t.Errorf("Authorization = %q, want the token as bearer", got)
		}
		if r.URL.Path != "/user" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		userCalls++
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"login": "pilot-test", "id": 1})
	})

	if err := validateGitHubConn(testutil.FakeGitHubToken); err != nil {
		t.Fatalf("validateGitHubConn() error = %v", err)
	}
	if userCalls != 1 {
		t.Errorf("GET /user calls = %d, want 1", userCalls)
	}
}

// TestValidateGitHubConnRejectsBadToken: a token the API answers with 401 is
// refused, with the cause of the API in the error.
func TestValidateGitHubConnRejectsBadToken(t *testing.T) {
	stubGitHubOnboardClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
	})

	err := validateGitHubConn(testutil.FakeGitHubToken)
	if err == nil {
		t.Fatal("validateGitHubConn() error = nil, want the token refused")
	}
	if !strings.Contains(err.Error(), "token refused") {
		t.Errorf("error = %q, want it to say the token was refused", err)
	}
	if !strings.Contains(err.Error(), "Bad credentials") {
		t.Errorf("error = %q, want the cause of the API", err)
	}
}

// TestValidateGitHubConnErrorHasNoToken: a refusal whose body echoes the
// request credential does not carry the token into the wizard error.
func TestValidateGitHubConnErrorHasNoToken(t *testing.T) {
	stubGitHubOnboardClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"message": "Bad credentials for " + r.Header.Get("Authorization"),
		})
	})

	err := validateGitHubConn(testutil.FakeGitHubToken)
	if err == nil {
		t.Fatal("validateGitHubConn() error = nil, want the token refused")
	}
	if strings.Contains(err.Error(), testutil.FakeGitHubToken) {
		t.Errorf("error %q contains the token", err)
	}
}

// onboardSlackToken is the fake Slack bot token with the prefix the wizard
// requires.
const onboardSlackToken = "xoxb-" + testutil.FakeSlackBotToken

// stubSlackOnboardClient points validateSlackConn at a test server for the
// length of the test, so no test reaches the real Slack API.
func stubSlackOnboardClient(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	orig := newSlackOnboardClient
	newSlackOnboardClient = func(token string) *slack.Client {
		return slack.NewClientWithBaseURL(token, srv.URL)
	}
	t.Cleanup(func() { newSlackOnboardClient = orig })
}

// TestValidateSlackConn: a token without the xoxb- prefix is refused before
// any API call.
func TestValidateSlackConn(t *testing.T) {
	var calls int
	stubSlackOnboardClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	for _, token := range []string{"", testutil.FakeSlackBotToken} {
		if _, err := validateSlackConn(token); err == nil || !strings.Contains(err.Error(), "xoxb-") {
			t.Errorf("validateSlackConn(%q) error = %v, want the prefix error", token, err)
		}
	}
	if calls != 0 {
		t.Errorf("API calls = %d, want 0", calls)
	}
}

// TestValidateSlackConnCallsAuthTest: the wizard calls auth.test with the
// token and names the bot from its answer, or keeps the placeholder name.
func TestValidateSlackConnCallsAuthTest(t *testing.T) {
	tests := []struct {
		name    string
		answer  string
		wantBot string
	}{
		{"bot name of the API", `{"ok":true,"user":"pilot-test-bot","team":"Test"}`, "pilot-test-bot"},
		{"placeholder when no name", `{"ok":true}`, "pilot-bot"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var authTests int
			stubSlackOnboardClient(t, func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != "Bearer "+onboardSlackToken {
					t.Errorf("Authorization = %q, want the token as bearer", got)
				}
				if r.URL.Path != "/auth.test" {
					t.Errorf("path = %q, want /auth.test", r.URL.Path)
				}
				authTests++
				_, _ = w.Write([]byte(tt.answer))
			})

			botName, err := validateSlackConn(onboardSlackToken)
			if err != nil {
				t.Fatalf("validateSlackConn() error = %v", err)
			}
			if botName != tt.wantBot {
				t.Errorf("validateSlackConn() botName = %q, want %q", botName, tt.wantBot)
			}
			if authTests != 1 {
				t.Errorf("auth.test calls = %d, want 1", authTests)
			}
		})
	}
}

// TestValidateSlackConnRejectsNotOk: a token auth.test answers with ok false
// is refused, with the cause of the API in the error.
func TestValidateSlackConnRejectsNotOk(t *testing.T) {
	stubSlackOnboardClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":false,"error":"invalid_auth"}`))
	})

	botName, err := validateSlackConn(onboardSlackToken)
	if err == nil {
		t.Fatalf("validateSlackConn() = %q, nil; want the token refused", botName)
	}
	if !strings.Contains(err.Error(), "token refused") {
		t.Errorf("error = %q, want it to say the token was refused", err)
	}
	if !strings.Contains(err.Error(), "invalid_auth") {
		t.Errorf("error = %q, want the cause of the API", err)
	}
}

// TestValidateSlackConnErrorHasNoToken: a refusal whose error echoes the
// request credential does not carry the token into the wizard error.
func TestValidateSlackConnErrorHasNoToken(t *testing.T) {
	stubSlackOnboardClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":    false,
			"error": "invalid_auth for " + r.Header.Get("Authorization"),
		})
	})

	_, err := validateSlackConn(onboardSlackToken)
	if err == nil {
		t.Fatal("validateSlackConn() error = nil, want the token refused")
	}
	if strings.Contains(err.Error(), testutil.FakeSlackBotToken) {
		t.Errorf("error %q contains the token", err)
	}
}

// TestValidateLinearConn tests Linear connection validation.
func TestValidateLinearConn(t *testing.T) {
	tests := []struct {
		name          string
		apiKey        string
		statusCode    int
		response      interface{}
		wantWorkspace string
		wantErr       bool
	}{
		{
			name:          "valid API key",
			apiKey:        testutil.FakeLinearAPIKey,
			statusCode:    http.StatusOK,
			response:      map[string]interface{}{"data": map[string]interface{}{"organization": map[string]string{"name": "Test Workspace"}}},
			wantWorkspace: "Workspace", // Stub returns "Workspace"
			wantErr:       false,
		},
		{
			name:          "empty API key",
			apiKey:        "",
			statusCode:    0,
			response:      nil,
			wantWorkspace: "",
			wantErr:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workspaceName, err := validateLinearConn(tt.apiKey)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateLinearConn() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !tt.wantErr && workspaceName != tt.wantWorkspace {
				t.Errorf("validateLinearConn() workspaceName = %v, want %v", workspaceName, tt.wantWorkspace)
			}
		})
	}
}

// TestValidateTelegramConn tests Telegram connection validation.
func TestValidateTelegramConn(t *testing.T) {
	tests := []struct {
		name       string
		token      string
		statusCode int
		response   interface{}
		wantBot    string
		wantErr    bool
	}{
		{
			name:       "invalid token format - no colon",
			token:      "invalid-no-colon",
			statusCode: 0,
			response:   nil,
			wantBot:    "",
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			botName, err := validateTelegramConn(tt.token)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateTelegramConn() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !tt.wantErr && botName != tt.wantBot {
				t.Errorf("validateTelegramConn() botName = %v, want %v", botName, tt.wantBot)
			}
		})
	}
}

// TestValidateTelegramConn_ReturnsBotUsername: the wizard probe asks getMe,
// names the bot from its answer, and makes no getUpdates request (which
// would collide with a running poller of the same bot). GH-6734.
func TestValidateTelegramConn_ReturnsBotUsername(t *testing.T) {
	tests := []struct {
		name    string
		result  string
		wantBot string
	}{
		{"username", `{"id":1,"first_name":"Pilot","username":"pilot_test_bot"}`, "pilot_test_bot"},
		{"first name when no username", `{"id":1,"first_name":"Pilot"}`, "Pilot"},
		{"placeholder when both empty", `{"id":1}`, "pilot_bot"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var getUpdates int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/getMe"):
					_, _ = w.Write([]byte(`{"ok":true,"result":` + tt.result + `}`))
				case strings.HasSuffix(r.URL.Path, "/getUpdates"):
					getUpdates++
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"ok":false,"error_code":409,"description":"Conflict: terminated by other getUpdates request"}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			orig := newTelegramClient
			newTelegramClient = func(token string) *telegram.Client {
				return telegram.NewClientWithBaseURL(token, srv.URL)
			}
			defer func() { newTelegramClient = orig }()

			botName, err := validateTelegramConn("123:" + testutil.FakeTelegramBotToken)
			if err != nil {
				t.Fatalf("validateTelegramConn() error = %v", err)
			}
			if botName != tt.wantBot {
				t.Errorf("validateTelegramConn() botName = %q, want %q", botName, tt.wantBot)
			}
			if getUpdates != 0 {
				t.Errorf("getUpdates requests = %d, want 0", getUpdates)
			}
		})
	}
}

func TestValidateTelegramConn_NoColon(t *testing.T) {
	_, err := validateTelegramConn(testutil.FakeTelegramBotToken)
	if err == nil || !strings.Contains(err.Error(), "invalid token format") {
		t.Errorf("validateTelegramConn() error = %v, want invalid token format", err)
	}
}

// TestIdempotency tests that onboard detects already-configured states.
func TestIdempotency(t *testing.T) {
	tests := []struct {
		name              string
		setupConfig       func() *config.Config
		hasProjects       bool
		hasTickets        bool
		hasNotify         bool
		wantAllConfigured bool
	}{
		{
			name: "empty config",
			setupConfig: func() *config.Config {
				return config.DefaultConfig()
			},
			hasProjects:       false,
			hasTickets:        false,
			hasNotify:         false,
			wantAllConfigured: false,
		},
		{
			name: "has projects only",
			setupConfig: func() *config.Config {
				cfg := config.DefaultConfig()
				cfg.Projects = []*config.ProjectConfig{
					{Name: "test-project", Path: "/path/to/project"},
				}
				return cfg
			},
			hasProjects:       true,
			hasTickets:        false,
			hasNotify:         false,
			wantAllConfigured: false,
		},
		{
			name: "has GitHub adapter configured",
			setupConfig: func() *config.Config {
				cfg := config.DefaultConfig()
				cfg.Projects = []*config.ProjectConfig{
					{Name: "test-project", Path: "/path/to/project"},
				}
				cfg.Adapters = &config.AdaptersConfig{
					GitHub: &github.Config{
						Enabled: true,
						Token:   testutil.FakeGitHubToken,
					},
				}
				return cfg
			},
			hasProjects:       true,
			hasTickets:        true,
			hasNotify:         false,
			wantAllConfigured: false,
		},
		{
			name: "fully configured - GitHub + Telegram",
			setupConfig: func() *config.Config {
				cfg := config.DefaultConfig()
				cfg.Projects = []*config.ProjectConfig{
					{Name: "test-project", Path: "/path/to/project"},
				}
				cfg.Adapters = &config.AdaptersConfig{
					GitHub: &github.Config{
						Enabled: true,
						Token:   testutil.FakeGitHubToken,
					},
					Telegram: &telegram.Config{
						Enabled:  true,
						BotToken: testutil.FakeTelegramBotToken,
					},
				}
				return cfg
			},
			hasProjects:       true,
			hasTickets:        true,
			hasNotify:         true,
			wantAllConfigured: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := tt.setupConfig()

			// Test helper functions
			gotHasProjects := len(cfg.Projects) > 0
			gotHasTickets := hasTicketSource(cfg)
			gotHasNotify := hasNotificationChannel(cfg)

			if gotHasProjects != tt.hasProjects {
				t.Errorf("hasProjects = %v, want %v", gotHasProjects, tt.hasProjects)
			}
			if gotHasTickets != tt.hasTickets {
				t.Errorf("hasTicketSource() = %v, want %v", gotHasTickets, tt.hasTickets)
			}
			if gotHasNotify != tt.hasNotify {
				t.Errorf("hasNotificationChannel() = %v, want %v", gotHasNotify, tt.hasNotify)
			}

			// Check all configured state
			allConfigured := gotHasProjects && gotHasTickets && gotHasNotify
			if allConfigured != tt.wantAllConfigured {
				t.Errorf("allConfigured = %v, want %v", allConfigured, tt.wantAllConfigured)
			}
		})
	}
}

// TestPersonaString tests Persona.String() method.
func TestPersonaString(t *testing.T) {
	tests := []struct {
		persona Persona
		want    string
	}{
		{PersonaSolo, "Solo"},
		{PersonaTeam, "Team"},
		{PersonaEnterprise, "Enterprise"},
		{Persona(99), "Unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			if got := tt.persona.String(); got != tt.want {
				t.Errorf("Persona.String() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestHasTicketSource tests detection of configured ticket sources.
func TestHasTicketSource(t *testing.T) {
	tests := []struct {
		name   string
		config *config.Config
		want   bool
	}{
		{
			name:   "nil adapters",
			config: &config.Config{Adapters: nil},
			want:   false,
		},
		{
			name: "GitHub enabled",
			config: &config.Config{
				Adapters: &config.AdaptersConfig{
					GitHub: &github.Config{Enabled: true},
				},
			},
			want: true,
		},
		{
			name: "GitHub disabled",
			config: &config.Config{
				Adapters: &config.AdaptersConfig{
					GitHub: &github.Config{Enabled: false},
				},
			},
			want: false,
		},
		{
			name:   "empty adapters",
			config: &config.Config{Adapters: &config.AdaptersConfig{}},
			want:   false,
		},
		{
			name: "Plane enabled",
			config: &config.Config{
				Adapters: &config.AdaptersConfig{
					Plane: &plane.Config{Enabled: true},
				},
			},
			want: true,
		},
		{
			name: "Plane disabled",
			config: &config.Config{
				Adapters: &config.AdaptersConfig{
					Plane: &plane.Config{Enabled: false},
				},
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hasTicketSource(tt.config); got != tt.want {
				t.Errorf("hasTicketSource() = %v, want %v", got, tt.want)
			}
		})
	}
}
