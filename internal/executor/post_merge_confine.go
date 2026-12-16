package executor

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// GH-5920: the review checkout's tool allowlist (Read, Grep, Glob) does not
// stop those tools from taking absolute paths, so a prompt-injected diff or
// file could make the model read the daemon home, credentials or the main
// clone and echo them into the posted comment. Each review therefore runs with
// a PreToolUse hook (hookscripts/pilot-review-confine.sh) that denies any
// target outside the worktree, and with a scrubbed environment whose HOME is a
// per-review directory.
//
// Decision: the hook scripts live in the per-review environment directory,
// never under the project checkout — the checkout holds untrusted content and
// its own .claude/settings.json is overwritten, so nothing in it can weaken
// the hook.

// postMergeConfineScript is the embedded hook script that confines a review.
const postMergeConfineScript = "pilot-review-confine.sh"

// postMergeReviewEnvPrefix names the per-review environment directory. It
// shares the pilot-worktree-review- prefix so the startup sweep reclaims one a
// crashed daemon left behind.
const postMergeReviewEnvPrefix = postMergeCheckoutPrefix + "env-"

// postMergeConfinedTools are the tools whose targets the hook resolves.
const postMergeConfinedTools = "Read|Grep|Glob"

// postMergeDeniedTools are denied outright, a second layer under --tools.
const postMergeDeniedTools = "Bash|Edit|Write|WebFetch|WebSearch"

// postMergeGitHubEnv are the variables the scrub keeps for the executor's
// read-only gh calls; the review has no Bash and so no use for them.
var postMergeGitHubEnv = map[string]bool{
	"GITHUB_TOKEN":            true,
	"GH_TOKEN":                true,
	"GITHUB_ENTERPRISE_TOKEN": true,
	"GH_ENTERPRISE_TOKEN":     true,
}

// postMergeAuthEnv are the variables that authenticate the model call. When
// none is set the CLI authenticates from its login file in the config dir.
var postMergeAuthEnv = []string{
	"ANTHROPIC_API_KEY",
	"ANTHROPIC_AUTH_TOKEN",
	"CLAUDE_CODE_OAUTH_TOKEN",
	"CLAUDE_CODE_USE_BEDROCK",
	"CLAUDE_CODE_USE_VERTEX",
}

// postMergeCredentialsFile is the CLI's login file inside its config dir.
const postMergeCredentialsFile = ".credentials.json"

// postMergeReviewEnv is the sandbox of one review: a directory holding the
// hook scripts, the denial log and the review's HOME.
type postMergeReviewEnv struct {
	dir     string
	home    string
	denyLog string
	cleanup func()
}

// shellQuote single-quotes s for a hook command line.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// postMergeConfineSettings is the .claude/settings.json of a review checkout:
// the confinement hook on Read, Grep and Glob, and the same script denying
// every other tool outright. includeCoAuthoredBy stays off like task settings.
func postMergeConfineSettings(scriptPath, root, denyLog string) map[string]interface{} {
	cmd := strings.Join([]string{shellQuote(scriptPath), shellQuote(root), shellQuote(denyLog)}, " ")
	hook := []HookCommand{{Type: "command", Command: cmd}}
	settings := coAuthorSettings()
	settings["hooks"] = map[string][]HookMatcherEntry{
		"PreToolUse": {
			{Matcher: stringPtr(postMergeConfinedTools), Hooks: hook},
			{Matcher: stringPtr(postMergeDeniedTools), Hooks: hook},
		},
	}
	return settings
}

// preparePostMergeReviewEnv confines the review in the checkout co: it writes
// the hook scripts, a settings file into the worktree (overwriting whatever the
// merged commit carries — that content is untrusted) and a settings file into
// a fresh HOME. cleanup removes the environment; the settings file in the
// worktree goes with the worktree.
//
// GH-7157: with a review directory (co.dir, the reviewer runs as the agent
// user) the environment is its env directory and every directory and file is
// made, and removed, by the agent route (agentMkdirAll, agentWriteFile,
// WriteClaudeSettings, agentRemoveAll); the HOME gets the agent user's own CLI
// login file when it has one, copied as the agent user. Without one it is the
// daemon's temp directory and the os calls of before.
func preparePostMergeReviewEnv(ctx context.Context, co *postMergeCheckout) (*postMergeReviewEnv, error) {
	worktree := co.path
	var dir string
	if co.dir == "" {
		d, err := os.MkdirTemp("", postMergeReviewEnvPrefix)
		if err != nil {
			return nil, fmt.Errorf("review env dir: %w", err)
		}
		dir = d
	} else {
		dir = filepath.Join(co.dir, postMergeAgentEnvName)
		if err := agentMkdirAll(ctx, dir, 0o755); err != nil {
			return nil, fmt.Errorf("review env dir: %w", err)
		}
	}
	env := &postMergeReviewEnv{
		dir:     dir,
		home:    filepath.Join(dir, "home"),
		denyLog: filepath.Join(dir, "denied.log"),
		cleanup: func() { _ = os.RemoveAll(dir) },
	}
	if co.dir != "" {
		env.cleanup = func() {
			cctx, cancel := context.WithTimeout(context.Background(), postMergeCheckoutCleanupTimeout)
			defer cancel()
			_ = agentRemoveAll(cctx, dir)
		}
	}
	fail := func(err error) (*postMergeReviewEnv, error) {
		env.cleanup()
		return nil, err
	}

	hooksDir := filepath.Join(dir, "hooks")
	if co.dir == "" {
		if err := WriteEmbeddedScripts(hooksDir); err != nil {
			return fail(err)
		}
		if err := os.WriteFile(env.denyLog, nil, 0o600); err != nil {
			return fail(fmt.Errorf("deny log: %w", err))
		}
	} else {
		if err := writeAgentConfineScript(ctx, hooksDir); err != nil {
			return fail(err)
		}
		if err := agentWriteFile(ctx, env.denyLog, nil, 0o600); err != nil {
			return fail(fmt.Errorf("deny log: %w", err))
		}
		// The CLI keeps its state in HOME; only the agent user reads it.
		if err := agentMkdirAll(ctx, env.home, 0o700); err != nil {
			return fail(fmt.Errorf("review home: %w", err))
		}
	}

	settings := postMergeConfineSettings(filepath.Join(hooksDir, postMergeConfineScript), worktree, env.denyLog)
	// A committed settings.local.json outranks the project file and could add
	// hooks of its own. As the agent user a removal that fails for another
	// reason than a missing file fails the confinement.
	if err := agentRemove(ctx, filepath.Join(worktree, ".claude", "settings.local.json")); err != nil && co.dir != "" && !errors.Is(err, fs.ErrNotExist) {
		return fail(fmt.Errorf("remove settings.local.json: %w", err))
	}
	for _, p := range []string{
		filepath.Join(worktree, ".claude", "settings.json"),
		filepath.Join(env.home, ".claude", "settings.json"),
	} {
		if err := WriteClaudeSettings(p, settings); err != nil {
			return fail(err)
		}
	}
	if co.dir != "" {
		copyAgentCredentials(ctx, runAsSettingsNow(), filepath.Join(env.home, ".claude", postMergeCredentialsFile))
	}
	return env, nil
}

// writeAgentConfineScript writes the confine hook script into dir as the
// agent user, executable: the hook runs as the agent user, the user of the
// reviewer. The other embedded scripts are no hook of a review.
func writeAgentConfineScript(ctx context.Context, dir string) error {
	content, err := embeddedHookScripts.ReadFile("hookscripts/" + postMergeConfineScript)
	if err != nil {
		return fmt.Errorf("failed to read embedded script %s: %w", postMergeConfineScript, err)
	}
	if err := agentMkdirAll(ctx, dir, 0o755); err != nil {
		return fmt.Errorf("failed to create script directory: %w", err)
	}
	if err := agentWriteFile(ctx, filepath.Join(dir, postMergeConfineScript), content, 0o755); err != nil {
		return fmt.Errorf("failed to write script %s: %w", postMergeConfineScript, err)
	}
	return nil
}

// agentCopyIfExistsScript copies the file $1 to $2 under the umask $3; a
// missing $1 is nothing to copy.
const agentCopyIfExistsScript = `[ -f "$1" ] || exit 0; umask "$3" || exit 1; exec cat -- "$1" > "$2"`

// copyAgentCredentials copies the CLI login file of the agent user (in the
// Claude config directory the agent route gives it, envBase) to dst, as the
// agent user: the review HOME replaces that directory (runCmdInHome). A
// missing file is not an error, as in copyPostMergeCredentials; a model
// credential in the environment needs none. The daemon user never reads it.
func copyAgentCredentials(ctx context.Context, s *runAsSettings, dst string) {
	if s == nil || s.home == "" {
		return
	}
	agent, err := agentFileRoute(dst)
	if err != nil || !agent {
		return
	}
	src := filepath.Join(s.home, ".claude", postMergeCredentialsFile)
	_, _ = runAgentFileScript(ctx, "copy", dst, agentCopyIfExistsScript, nil, src, dst, agentUmask(0o600))
}

// postMergeAgentHomeCommand is the command of a reviewer that runs as the
// agent user with the review HOME home: env sets HOME and the CLI's config
// dir, then runs claudeCmd with args (runCmdInHome).
func postMergeAgentHomeCommand(home, claudeCmd string, args []string) (string, []string) {
	out := make([]string, 0, len(args)+3)
	out = append(out, "HOME="+home, "CLAUDE_CONFIG_DIR="+filepath.Join(home, ".claude"), claudeCmd)
	return "env", append(out, args...)
}

// postMergeReviewScrub is the executor's scrubbed model environment minus the
// GitHub tokens, HOME and the CLI's config dir; ambientConfig is the config
// dir it dropped and hasAuth reports a model credential in it.
func postMergeReviewScrub(ctx context.Context, base []string) (out []string, ambientConfig string, hasAuth bool) {
	scrubbed := modelSubprocessEnvFor(ctx, base)
	out = make([]string, 0, len(scrubbed)+2)
	for _, kv := range scrubbed {
		name, value, _ := strings.Cut(kv, "=")
		switch {
		case name == "HOME" || name == "CLAUDE_CONFIG_DIR" || postMergeGitHubEnv[name]:
			if name == "CLAUDE_CONFIG_DIR" {
				ambientConfig = value
			}
			continue
		}
		for _, a := range postMergeAuthEnv {
			if name == a && value != "" {
				hasAuth = true
			}
		}
		out = append(out, kv)
	}
	return out, ambientConfig, hasAuth
}

// postMergeReviewEnviron is the environment of the review CLI: the executor's
// scrubbed model environment minus the GitHub tokens, with HOME and the CLI's
// config dir pointed at the review's own home. When the ambient environment
// carries no model credential, the CLI's login file is copied into that home —
// the one secret the model call needs.
func postMergeReviewEnviron(ctx context.Context, base []string, home string) []string {
	out, ambientConfig, hasAuth := postMergeReviewScrub(ctx, base)
	configDir := filepath.Join(home, ".claude")
	if !hasAuth {
		src := ambientConfig
		if src == "" {
			for _, kv := range base {
				if v, ok := strings.CutPrefix(kv, "HOME="); ok && v != "" {
					src = filepath.Join(v, ".claude")
				}
			}
		}
		copyPostMergeCredentials(filepath.Join(src, postMergeCredentialsFile), filepath.Join(configDir, postMergeCredentialsFile))
	}
	return append(out, "HOME="+home, "CLAUDE_CONFIG_DIR="+configDir)
}

// copyPostMergeCredentials copies the CLI login file when it exists; a missing
// file is not an error (macOS keeps the login in the keychain).
func copyPostMergeCredentials(src, dst string) {
	data, err := os.ReadFile(src)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return
	}
	_ = os.WriteFile(dst, data, 0o600)
}

// logPostMergeDenials logs one Warn line per call the hook denied. The deny
// log of a review directory is read as the agent user (agentReadFile).
func logPostMergeDenials(log *slog.Logger, denyLog string, pr int) int {
	data, err := agentReadFile(context.Background(), denyLog)
	if err != nil {
		return 0
	}
	n := 0
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		tool, path, _ := strings.Cut(sc.Text(), "\t")
		if tool == "" {
			continue
		}
		n++
		log.Warn("post-merge review: tool call denied outside the checkout",
			slog.Int("pr", pr), slog.String("tool", tool), slog.String("path", path))
	}
	return n
}
