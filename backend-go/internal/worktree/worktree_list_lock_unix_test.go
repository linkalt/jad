//go:build unix

package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The git wrapper of TestWorktreeListLockIsHeldAroundGitWorktreeCommands: with gitWrapEnv set
// to the real git, the test binary stands in for git (TestMain). Before a worktree command it
// notes on one line of the file in gitLogEnv the subcommand and whether the lock file in
// gitLockEnv was held by someone else; then it runs the real git with the same arguments,
// environment and standard streams, and exits with its code.
const (
	gitWrapEnv = "JAD_WORKTREE_GIT_WRAP"
	gitLockEnv = "JAD_WORKTREE_GIT_LOCK"
	gitLogEnv  = "JAD_WORKTREE_GIT_LOG"
)

func TestMain(m *testing.M) {
	if real := os.Getenv(gitWrapEnv); real != "" {
		os.Exit(wrapGit(real, os.Args[1:]))
	}
	os.Exit(m.Run())
}

func wrapGit(real string, arguments []string) int {
	if index := indexOf(arguments, "worktree"); index >= 0 && index+1 < len(arguments) {
		held := "held"
		file, err := os.OpenFile(os.Getenv(gitLockEnv), os.O_RDWR, 0)
		if err != nil {
			held = "unheld"
		} else {
			if locked, err := tryFlock(file); err != nil || locked {
				held = "unheld"
			}
			_ = file.Close()
		}
		log, err := os.OpenFile(os.Getenv(gitLogEnv), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err == nil {
			_, err = fmt.Fprintf(log, "%s %s\n", arguments[index+1], held)
			if closeErr := log.Close(); err == nil {
				err = closeErr
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "git wrapper:", err)
			return 125
		}
	}
	command := exec.Command(real, arguments...)
	command.Env = os.Environ()
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := command.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() >= 0 {
			return exit.ExitCode()
		}
		fmt.Fprintln(os.Stderr, "git wrapper:", err)
		return 126
	}
	return 0
}

func indexOf(list []string, value string) int {
	for index, item := range list {
		if item == value {
			return index
		}
	}
	return -1
}

func worktreeListLockPath(t *testing.T, repo string) string {
	t.Helper()
	return filepath.Join(commonOf(t, repo), DefaultDirName, ".worktrees.lock")
}

// B5 (T-017): git worktree add makes the new admin folder before it marks it locked, so a prune
// of another server in between removes it. Every git worktree add and prune of a start and a
// removal, in both materialisers, runs under the repository's cross-process worktree list lock.
func TestWorktreeListLockIsHeldAroundGitWorktreeCommands(t *testing.T) {
	repo := repository(t)
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "git.log")
	wrapper := filepath.Join(t.TempDir(), "git-wrap.sh")
	script := fmt.Sprintf("#!/bin/sh\nexport %s=%q %s=%q %s=%q\nexec %q \"$@\"\n",
		gitWrapEnv, real, gitLockEnv, worktreeListLockPath(t, repo), gitLogEnv, log, self)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, materialize := range []string{MaterializeCheckout, MaterializeOverlay} {
		t.Run(materialize, func(t *testing.T) {
			_ = os.Remove(log)
			ctx := context.Background()
			options := testOptions()
			options.Git, options.Materialize = wrapper, materialize
			tree, err := Create(ctx, options, repo, "list-lock-"+materialize, "")
			if err != nil {
				t.Fatal(err)
			}
			if err := tree.Remove(ctx); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]int{}
			for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
				command, held, _ := strings.Cut(line, " ")
				seen[command]++
				if held != "held" {
					t.Errorf("git worktree %s ran without the worktree list's lock", command)
				}
			}
			if seen["add"] != 1 || seen["prune"] < 1 {
				t.Errorf("git worktree commands seen: %v, want one add and a prune", seen)
			}
		})
	}
}

// A removal whose wait for the worktree list's lock ends with its ctx removes nothing, and a
// later one removes the run.
func TestRemoveWaitingForTheWorktreeListLockRemovesNothing(t *testing.T) {
	repo := repository(t)
	tree, err := Create(context.Background(), testOptions(), repo, "waiting", "")
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(worktreeListLockPath(t, repo), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if locked, err := tryFlock(file); err != nil || !locked {
		t.Fatalf("lock the worktree list: %v, %v", locked, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := tree.remove(ctx, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("remove while the worktree list is locked: %v, want the wait to end", err)
	}
	for _, kept := range []string{tree.Path, tree.Admin} {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("%s: %v, want it kept", kept, err)
		}
	}
	_ = file.Close()
	if err := tree.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s: %v, want it removed", tree.Path, err)
	}
}
