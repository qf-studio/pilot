package executor

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// daemonCredentialsRequired is the switch of SetDaemonCredentialsRequired.
var daemonCredentialsRequired atomic.Bool

// SetDaemonCredentialsRequired sets whether the installed token providers are
// the only GitHub login of the daemon (GH-7329). With it on, withGitCredentials
// and withGhCredentials stop a command that gets no token: cmd.Err is set, the
// command never starts and never uses another login of the host. With it off
// (the default) such a command keeps the ambient login. cmd/pilot sets it on
// with adapters.github.token_file.
func SetDaemonCredentialsRequired(required bool) {
	daemonCredentialsRequired.Store(required)
}

// errNoDaemonTokenProvider and errEmptyDaemonToken are the causes of a missing
// token that come with no error of a provider.
var (
	errNoDaemonTokenProvider = errors.New("no token provider is installed")
	errEmptyDaemonToken      = errors.New("the token is empty")
)

// failDaemonCredential makes cmd a command that never starts: each run returns
// an error that names the GitHub credential of the daemon and wraps cause (nil
// is an empty token). It logs nothing: the caller gets the error, and the
// source of the token file logs each cause once.
func failDaemonCredential(cmd *exec.Cmd, cause error) *exec.Cmd {
	if cause == nil {
		cause = errEmptyDaemonToken
	}
	cmd.Err = &daemonCredentialError{cause: cause}
	return cmd
}

// daemonCredentialError is the Err of a command that failDaemonCredential
// stopped.
type daemonCredentialError struct{ cause error }

func (e *daemonCredentialError) Error() string {
	return "GitHub credential of the daemon: " + e.cause.Error()
}
func (e *daemonCredentialError) Unwrap() error { return e.cause }

// isDaemonCredentialError reports whether err comes from a command that
// failDaemonCredential stopped. A lookup that reads a failed command as an
// empty answer checks it: a command that never started has no answer.
func isDaemonCredentialError(err error) bool {
	var ce *daemonCredentialError
	return errors.As(err, &ce)
}

// WithDaemonGitCredentials is withGitCredentials when the switch of
// SetDaemonCredentialsRequired is on, else cmd unchanged. It is for the git
// commands that contact the remote with the login of the host and got no token
// before GH-7329: they keep that login on a host without a token file.
func WithDaemonGitCredentials(ctx context.Context, cmd *exec.Cmd) *exec.Cmd {
	if !daemonCredentialsRequired.Load() {
		return cmd
	}
	return withGitCredentials(ctx, cmd)
}

// keepsOwnGitLogin reports whether cmd keeps its own login when the token is
// required: its origin is on a known host that is no GitHub host, is a local
// path, or is an SSH address of any host. Such a command must not see the
// GitHub token, and SSH cannot use it. When no origin can be read the token
// rule applies.
//
// Decision: it reads the URL after the url.<base>.insteadOf rewrites, as
// originOnGitHub does: that is the host git connects to.
func keepsOwnGitLogin(ctx context.Context, cmd *exec.Cmd) bool {
	out, err := gitCommandIn(ctx, gitCommandDir(cmd), "remote", "get-url", "origin").Output()
	if err != nil {
		return false
	}
	return remoteKeepsOwnLogin(strings.TrimSpace(string(out)))
}

// gitCommandDir is the directory the git command cmd works in: cmd.Dir, then
// each -C before the subcommand, added up as git adds them.
func gitCommandDir(cmd *exec.Cmd) string {
	dir := cmd.Dir
	if len(cmd.Args) == 0 {
		return dir
	}
	args := cmd.Args[1:]
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-C" && i+1 < len(args):
			i++
			if filepath.IsAbs(args[i]) {
				dir = args[i]
			} else {
				dir = filepath.Join(dir, args[i])
			}
		case (gitValueOptions[a] || a == "--git-dir" || a == "--work-tree") && i+1 < len(args):
			i++
		case !strings.HasPrefix(a, "-"):
			return dir
		}
	}
	return dir
}

// remoteKeepsOwnLogin is the rule of keepsOwnGitLogin for one remote URL. An
// empty URL, a URL without a host and a remote helper (ext::) are unknown: the
// token rule applies.
func remoteKeepsOwnLogin(url string) bool {
	if scheme, _, ok := strings.Cut(url, "://"); ok && !strings.ContainsAny(scheme, "/:") {
		switch strings.ToLower(scheme) {
		case "file", "ssh", "git+ssh", "ssh+git":
			return true
		}
		host := parseRemoteHost(url)
		return host != "" && !isGitHubHost(host)
	}
	if url == "" {
		return false
	}
	// Git reads host:path as an SSH address when no slash is before the colon;
	// everything else without a scheme is a local path.
	if first, _, ok := strings.Cut(url, ":"); ok && !strings.Contains(first, "/") {
		return first == "[" || !strings.HasPrefix(url, first+"::") // "[::1]:path" is an IPv6 host
	}
	return true
}
