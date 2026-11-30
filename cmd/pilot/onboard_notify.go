package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/qf-studio/pilot/internal/adapters/redact"
	"github.com/qf-studio/pilot/internal/adapters/slack"
	"github.com/qf-studio/pilot/internal/adapters/telegram"
	"github.com/qf-studio/pilot/internal/config"
)

// onboardNotifySetup handles the notification setup stage.
// For Solo persona: asks if user wants notifications (default no).
// For Team/Enterprise: shows options with Slack as recommended.
func onboardNotifySetup(state *OnboardState) error {
	reader := state.Reader
	printStageHeader("NOTIFICATIONS", state.CurrentStage, state.StagesTotal)
	fmt.Println()

	// Solo persona: optional, default no
	if state.Persona == PersonaSolo {
		fmt.Print("    Set up notifications? [y/N]: ")
		if !readYesNo(reader, false) {
			printStageFooter()
			return nil
		}
	}

	// Team/Enterprise: show options
	options := []string{
		"Slack (recommended)",
		"Telegram",
		"Skip",
	}

	choice := selectOption(reader, "    Where should Pilot send updates?", options)

	printStageFooter()

	switch choice {
	case 1: // Slack
		return onboardSlackNotify(state)
	case 2: // Telegram
		return onboardTelegramNotify(state)
	case 3: // Skip
		return nil
	}

	return nil
}

// onboardSlackNotify configures Slack notifications.
func onboardSlackNotify(state *OnboardState) error {
	cfg := state.Config
	reader := state.Reader

	// Initialize Slack config if needed
	if cfg.Adapters == nil {
		cfg.Adapters = &config.AdaptersConfig{}
	}
	if cfg.Adapters.Slack == nil {
		cfg.Adapters.Slack = slack.DefaultConfig()
	}

	// Check for existing token in env
	token := os.Getenv("SLACK_BOT_TOKEN")
	if token != "" {
		fmt.Println("  Found $SLACK_BOT_TOKEN in environment")
	} else {
		fmt.Print("  Bot token (xoxb-...) > ")
		token = readLine(reader)
		if token == "" {
			fmt.Println("  Skipped - no token provided")
			return nil
		}
	}

	// Validate the token
	fmt.Print("  Validating... ")
	botName, err := validateSlackConn(token)
	if err != nil {
		fmt.Println("x")
		fmt.Printf("  Warning: %v\n", err)
		fmt.Print("  Continue anyway? [y/N]: ")
		if !readYesNo(reader, false) {
			return nil
		}
	} else {
		fmt.Printf("Connected as @%s\n", botName)
	}

	// Prompt for channel
	defaultChannel := "#dev-notifications"
	fmt.Printf("  Channel [%s] > ", defaultChannel)
	channel := readLine(reader)
	if channel == "" {
		channel = defaultChannel
	}
	if !strings.HasPrefix(channel, "#") {
		channel = "#" + channel
	}

	// Configure
	cfg.Adapters.Slack.Enabled = true
	cfg.Adapters.Slack.BotToken = token
	cfg.Adapters.Slack.Channel = channel

	fmt.Printf("  Slack -> %s\n", channel)
	return nil
}

// onboardTelegramNotify configures Telegram notifications.
func onboardTelegramNotify(state *OnboardState) error {
	cfg := state.Config
	reader := state.Reader

	// Initialize Telegram config if needed
	if cfg.Adapters == nil {
		cfg.Adapters = &config.AdaptersConfig{}
	}
	if cfg.Adapters.Telegram == nil {
		cfg.Adapters.Telegram = telegram.DefaultConfig()
	}

	// Prompt for bot token
	fmt.Print("  Bot token (from @BotFather) > ")
	token := readLine(reader)
	if token == "" {
		fmt.Println("  Skipped - no token provided")
		return nil
	}

	// Validate the token
	fmt.Print("  Validating... ")
	botName, err := validateTelegramConn(token)
	if err != nil {
		fmt.Println("x")
		fmt.Printf("  Warning: %v\n", err)
		fmt.Print("  Continue anyway? [y/N]: ")
		if !readYesNo(reader, false) {
			return nil
		}
	} else {
		fmt.Printf("Connected as @%s\n", botName)
	}

	// Prompt for chat ID
	fmt.Println("  Hint: message @userinfobot on Telegram to get your Chat ID")
	fmt.Print("  Chat ID > ")
	chatID := readLine(reader)
	if chatID == "" {
		fmt.Println("  Warning: No chat ID provided - bot won't know where to send messages")
	}

	// Configure
	cfg.Adapters.Telegram.Enabled = true
	cfg.Adapters.Telegram.BotToken = token
	cfg.Adapters.Telegram.ChatID = chatID
	cfg.Adapters.Telegram.Polling = true

	fmt.Printf("  Telegram -> %s\n", chatID)
	return nil
}

// newSlackOnboardClient builds the client validateSlackConn probes with.
// Injectable so tests can point it at a test server.
var newSlackOnboardClient = slack.NewClient

// validateSlackConn validates a Slack bot token against auth.test and returns
// the bot name.
func validateSlackConn(token string) (string, error) {
	// Basic format validation
	if !strings.HasPrefix(token, "xoxb-") {
		return "", fmt.Errorf("token should start with xoxb-")
	}

	client := newSlackOnboardClient(token)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Decision: call AuthTest, the auth.test call behind Client.Verify,
	// because Verify drops the identity the wizard prints as the bot name.
	me, err := client.AuthTest(ctx)
	if err != nil {
		return "", fmt.Errorf("token refused: %w", redact.Error(err, token))
	}
	if me != nil && me.User != "" {
		return me.User, nil
	}
	return "pilot-bot", nil
}

// newTelegramClient builds the client validateTelegramConn probes with.
// Injectable so tests can point it at a test server.
var newTelegramClient = telegram.NewClient

// validateTelegramConn validates a Telegram bot token and returns the bot username.
func validateTelegramConn(token string) (string, error) {
	// Basic format validation
	if !strings.Contains(token, ":") {
		return "", fmt.Errorf("invalid token format")
	}

	client := newTelegramClient(token)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// getMe validates the token and names the bot; unlike getUpdates it does
	// not collide with a running poller of the same bot (409). GH-6734.
	me, err := client.GetMe(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to validate token: %w", err)
	}

	switch {
	case me != nil && me.Username != "":
		return me.Username, nil
	case me != nil && me.FirstName != "":
		return me.FirstName, nil
	default:
		return "pilot_bot", nil
	}
}
