package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
)

const keyUsage = `usage: jad key issue  --id <id> --workspace <workspace> [--profiles <glob,...>] [--actions <action,...>]
                      [--expires <RFC 3339>] [--max-hops <n>] [--tokens-file <file> | --no-tokens-file]
                      [--key <name> | --key-file <file>] [--binding <name>] [--token-env <JAD_REMOTE_...>]
                      [--force] [--stdout-key] [--json]
       jad key rotate --id <id> [--tokens-file <file>] [--unrevoke] [--key <name> | --key-file <file>]
                      [--binding <name>] [--token-env <JAD_REMOTE_...>] [--stdout-key] [--json]
       jad key revoke --id <id> [--tokens-file <file>] [--delete] [--json]
       jad key update --id <id> [--tokens-file <file>] [--workspace <ws>] [--profiles <glob,...>]
                      [--actions <action,...>] [--expires <RFC 3339> | --clear-expires] [--max-hops <n>]
                      [--revoked | --unrevoke] [--json]
       jad key update (--repair | --fill-missing-workspace <ws>) [--tokens-file <file>] [--json]
       jad key list   [--tokens-file <file>] [--json]

Issues and manages the credentials of the remote API without editing files by hand. A remote
credential is two files: the server's token table (server.remote_api.tokens_file, see
sample/schemes/remotes/tokens.schema.json), which holds the SHA-256 of each token and what it may
reach, and the client's key file (<global>/auth/keys/<name>.json, see remote-key.schema.json),
which holds the token itself for one remote binding. Both are written atomically with mode 0600.
--tokens-file defaults to server.remote_api.tokens_file of global.json.

issue generates a token (32 random bytes, base64url), adds a table row for --id that reaches
--workspace (only the profiles matching --profiles, only for --actions: message, subagent, status,
stop, transcripts, profile; a row with none reaches nothing) and writes the key file for
--binding. --key <name> writes <global>/auth/keys/<name>.json, --key-file <file> any path; an
existing key file is replaced only with --force. --no-tokens-file writes the key file only and
prints the sha256 for a row you add yourself. --token-env stores the name of an environment
variable in the key file instead of the token; the token then goes nowhere but --stdout-key.
rotate makes a new token for the row --id: its grant stays, the old token stops working at the
next check of the table and the key file (if named) is rewritten, keeping its binding and its
token_env unless --binding or --token-env say otherwise. revoke sets revoked on the row (--delete
removes it). update changes a row's workspace, profiles, actions, expires, max_hops or revoked
flag and never its token. update --repair (or --fill-missing-workspace) rewrites a table of an
older version: it drops the removed "agents" keys and gives rows without a workspace the one named.
list shows the rows (never a token).

The token is shown only with --stdout-key, on standard output ("token" in --json); with no key
file and no --stdout-key, issue and rotate refuse before changing anything, so a token is never lost.
Two jad key commands on the same table at the same time can lose one of the changes.
`

// stringList is a flag that takes comma-separated values and may be repeated. It is "given" even
// when empty, so --profiles "" clears a row's profiles.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(value string) error {
	for _, part := range strings.Split(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*l = append(*l, part)
		}
	}
	return nil
}

// keyOptions are the flags of the jad key commands.
type keyOptions struct {
	tokensFile, id, workspace, expires, binding, tokenEnv, keyName, keyFile, fillWorkspace string
	profiles, actions                                                                      stringList
	maxHops                                                                                int
	noTokensFile, force, stdoutKey, asJSON, unrevoke, deleteRow, revoked, clearExpires     bool
	repair                                                                                 bool
}

func keyUsageError(format string, args ...any) error {
	return usageError("%s (see \"jad key help\")", fmt.Sprintf(format, args...))
}

func runKeyCommand(args []string, streams commandStreams) error {
	if len(args) == 0 {
		return usageError("%s", keyUsage)
	}
	action := args[0]
	switch action {
	case "issue", "rotate", "revoke", "update", "list":
	case "-h", "--help", "help":
		_, _ = io.WriteString(streams.stdout, keyUsage)
		return nil
	default:
		return usageError("%s", keyUsage)
	}
	var o keyOptions
	flags := flag.NewFlagSet("jad key "+action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.tokensFile, "tokens-file", "", "the token table (default: server.remote_api.tokens_file)")
	flags.BoolVar(&o.asJSON, "json", false, "print the result as JSON")
	if action != "list" {
		flags.StringVar(&o.id, "id", "", "the token row")
	}
	switch action {
	case "issue":
		flags.StringVar(&o.workspace, "workspace", "", "the workspace the token reaches")
		flags.Var(&o.profiles, "profiles", "profile globs (session/category/profile)")
		flags.Var(&o.actions, "actions", "what the token may do")
		flags.StringVar(&o.expires, "expires", "", "RFC 3339 time after which the token is refused")
		flags.IntVar(&o.maxHops, "max-hops", 0, "lowers the server's hop limit for this token")
		flags.BoolVar(&o.noTokensFile, "no-tokens-file", false, "write the key file only")
		flags.BoolVar(&o.force, "force", false, "replace an existing key file")
	case "rotate":
		flags.BoolVar(&o.unrevoke, "unrevoke", false, "clear the revoked flag too")
	case "revoke":
		flags.BoolVar(&o.deleteRow, "delete", false, "remove the row instead of setting revoked")
	case "update":
		flags.StringVar(&o.workspace, "workspace", "", "the workspace the token reaches")
		flags.Var(&o.profiles, "profiles", "profile globs (session/category/profile)")
		flags.Var(&o.actions, "actions", "what the token may do")
		flags.StringVar(&o.expires, "expires", "", "RFC 3339 time after which the token is refused")
		flags.BoolVar(&o.clearExpires, "clear-expires", false, "remove the expiry")
		flags.IntVar(&o.maxHops, "max-hops", 0, "lowers the server's hop limit for this token")
		flags.BoolVar(&o.revoked, "revoked", false, "refuse the token")
		flags.BoolVar(&o.unrevoke, "unrevoke", false, "accept the token again")
		flags.BoolVar(&o.repair, "repair", false, "bring a table of an older version up to date")
		flags.StringVar(&o.fillWorkspace, "fill-missing-workspace", "", "the workspace for rows that have none (implies --repair)")
	}
	if action == "issue" || action == "rotate" {
		flags.StringVar(&o.keyName, "key", "", "write <global>/auth/keys/<name>.json")
		flags.StringVar(&o.keyFile, "key-file", "", "write the key file here")
		flags.StringVar(&o.binding, "binding", "", "the remote binding the key is for")
		flags.StringVar(&o.tokenEnv, "token-env", "", "keep the token in this JAD_REMOTE_* variable")
		flags.BoolVar(&o.stdoutKey, "stdout-key", false, "print the token on standard output")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(streams.stdout, keyUsage)
			return nil
		}
		return usageError("%v\n\n%s", err, keyUsage)
	}
	if flags.NArg() != 0 {
		return usageError("%s", keyUsage)
	}
	var err error
	switch action {
	case "issue":
		err = keyIssue(&o, streams)
	case "rotate":
		err = keyRotate(&o, streams)
	case "revoke":
		err = keyRevoke(&o, streams)
	case "update":
		err = keyUpdate(&o, flags, streams)
	case "list":
		err = keyList(&o, streams)
	}
	var exit *exitError
	if err != nil && !errors.As(err, &exit) {
		return &exitError{code: exitFailed, err: err}
	}
	return err
}

// keyResult is what the commands print with --json. Token is set only with --stdout-key.
type keyResult struct {
	Action     string                   `json:"action"`
	ID         string                   `json:"id,omitempty"`
	Workspace  string                   `json:"workspace,omitempty"`
	SHA256     string                   `json:"sha256,omitempty"`
	TokensFile string                   `json:"tokens_file,omitempty"`
	KeyFile    string                   `json:"key_file,omitempty"`
	Binding    string                   `json:"binding,omitempty"`
	Token      string                   `json:"token,omitempty"`
	Row        *remoteapi.TokenRow      `json:"row,omitempty"`
	Repair     *remoteapi.RepairSummary `json:"repair,omitempty"`
	Tokens     []remoteapi.TokenRow     `json:"tokens,omitempty"`
	Removed    bool                     `json:"removed,omitempty"`
}

func printKeyJSON(streams commandStreams, result keyResult) error {
	encoded, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(streams.stdout, "%s\n", encoded)
	return err
}

// tokensFilePath is --tokens-file, or server.remote_api.tokens_file of the loaded settings.
func (o *keyOptions) tokensFilePath() (string, error) {
	if o.tokensFile != "" {
		return filepath.Abs(o.tokensFile)
	}
	loaded, err := sessionfs.Load(sessionfs.LoadOptions{})
	if err != nil {
		return "", fmt.Errorf("load server configuration to find server.remote_api.tokens_file (or pass --tokens-file): %w", err)
	}
	if loaded.Server.RemoteAPI.TokensFile == "" {
		return "", errors.New("no token table: pass --tokens-file, or set server.remote_api.tokens_file in global.json")
	}
	return loaded.Server.RemoteAPI.TokensFile, nil
}

// keyPath is the key file --key or --key-file names, or "" when neither is given.
func (o *keyOptions) keyPath() (string, error) {
	switch {
	case o.keyName != "" && o.keyFile != "":
		return "", keyUsageError("--key and --key-file are alternatives")
	case o.keyFile != "":
		return filepath.Abs(o.keyFile)
	case o.keyName != "":
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		global, err := sessionfs.DefaultGlobalDir(cwd)
		if err != nil {
			return "", err
		}
		return sessionfs.RemoteKeyPath(global, o.keyName)
	}
	return "", nil
}

// keyFileName is the name that messages about the key file use: --key, or the file's base name.
func keyFileName(o *keyOptions, path string) string {
	if o.keyName != "" {
		return o.keyName
	}
	return strings.TrimSuffix(filepath.Base(path), ".json")
}

func issueRow(o *keyOptions, sha string) remoteapi.TokenRow {
	return remoteapi.TokenRow{ID: o.id, SHA256: sha, Workspace: o.workspace, Expires: o.expires, Profiles: o.profiles, Actions: o.actions, MaxHops: o.maxHops}
}

// requireSink refuses a command that would generate a token no one could read afterwards: the
// token must go into a key file that holds it, or to standard output.
func requireSink(o *keyOptions, keyPath, tokenEnv string) error {
	if o.stdoutKey || (keyPath != "" && tokenEnv == "") {
		return nil
	}
	if keyPath != "" {
		return keyUsageError("the key file keeps the name of an environment variable, not the token: add --stdout-key to see the token, or drop --token-env")
	}
	return keyUsageError("a new token needs somewhere to go: add --key <name>, --key-file <file> or --stdout-key")
}

func keyIssue(o *keyOptions, streams commandStreams) error {
	switch {
	case o.id == "" || o.workspace == "":
		return keyUsageError("issue needs --id and --workspace")
	case o.noTokensFile && o.tokensFile != "":
		return keyUsageError("--no-tokens-file and --tokens-file are alternatives")
	case o.maxHops < 0:
		return keyUsageError("--max-hops cannot be negative")
	}
	keyPath, err := o.keyPath()
	if err != nil {
		return err
	}
	if keyPath != "" && o.binding == "" {
		return keyUsageError("--binding names the remote binding a key file is for")
	}
	if keyPath == "" && (o.binding != "" || o.force) {
		return keyUsageError("--binding and --force go with --key or --key-file")
	}
	if err := requireSink(o, keyPath, o.tokenEnv); err != nil {
		return err
	}
	if keyPath != "" {
		if err := remote.CheckKeyFields(o.binding, o.tokenEnv); err != nil {
			return fmt.Errorf("key file: %w", err)
		}
		if _, err := os.Lstat(keyPath); err == nil && !o.force {
			return fmt.Errorf("%w: %s (--force replaces it)", remote.ErrKeyExists, keyPath)
		}
	}
	tokensPath := ""
	if !o.noTokensFile {
		if tokensPath, err = o.tokensFilePath(); err != nil {
			return err
		}
	}
	token, err := remote.GenerateToken()
	if err != nil {
		return err
	}
	sha, err := remoteapi.HashToken(token)
	if err != nil {
		return err
	}
	if tokensPath != "" {
		if err := remoteapi.IssueTokenRow(tokensPath, issueRow(o, sha)); err != nil {
			return err
		}
	} else if err := checkRow(issueRow(o, sha)); err != nil {
		return err
	}
	if keyPath != "" {
		writtenToken := token
		if o.tokenEnv != "" {
			writtenToken = ""
		}
		if err := remote.WriteKeyFile(keyPath, o.binding, writtenToken, o.tokenEnv, o.force); err != nil {
			// The row was added a moment ago and its token is not saved anywhere: take it out.
			if tokensPath != "" {
				if undo := remoteapi.RevokeTokenRow(tokensPath, o.id, true); undo != nil {
					return fmt.Errorf("%w; the new row %q is still in %s and cannot be removed (%v): delete it with jad key revoke --delete --id %s", err, o.id, tokensPath, undo, o.id)
				}
			}
			return err
		}
	}
	result := keyResult{Action: "issue", ID: o.id, Workspace: o.workspace, SHA256: sha, TokensFile: tokensPath, KeyFile: keyPath, Binding: o.binding}
	if o.stdoutKey {
		result.Token = token
	}
	return printKeyResult(o, streams, result, func(w io.Writer) {
		if tokensPath != "" {
			fmt.Fprintf(w, "Issued token %q for workspace %s in %s\n", o.id, o.workspace, tokensPath)
		} else {
			fmt.Fprintf(w, "Generated a token for %q (workspace %s); the table was not changed\n", o.id, o.workspace)
		}
		fmt.Fprintf(w, "  sha256: %s\n", sha)
		if keyPath != "" {
			fmt.Fprintf(w, "  key file: %s (binding %s)\n", keyPath, o.binding)
		}
	})
}

// checkRow checks a row the way the server will when it is in a table, for the case that no
// table is written (--no-tokens-file).
func checkRow(row remoteapi.TokenRow) error {
	encoded, err := json.Marshal(map[string]any{"schema_version": 1, "tokens": []remoteapi.TokenRow{row}})
	if err != nil {
		return err
	}
	_, err = remoteapi.ParseTokens(encoded)
	return err
}

// printKeyResult prints a result as JSON, or as the lines text writes followed, with
// --stdout-key, by the token.
func printKeyResult(o *keyOptions, streams commandStreams, result keyResult, text func(io.Writer)) error {
	if o.asJSON {
		return printKeyJSON(streams, result)
	}
	text(streams.stdout)
	if result.Token != "" {
		fmt.Fprintf(streams.stdout, "token: %s\n", result.Token)
	}
	return nil
}

func keyRotate(o *keyOptions, streams commandStreams) error {
	if o.id == "" {
		return keyUsageError("rotate needs --id")
	}
	keyPath, err := o.keyPath()
	if err != nil {
		return err
	}
	if keyPath == "" && (o.binding != "" || o.tokenEnv != "") {
		return keyUsageError("--binding and --token-env go with --key or --key-file")
	}
	binding, tokenEnv := o.binding, o.tokenEnv
	if keyPath != "" {
		// An existing key file lends its binding and its token_env; one that does not exist yet needs a binding.
		existingBinding, existingEnv, err := remote.KeyInfo(keyFileName(o, keyPath), keyPath)
		switch {
		case err == nil:
			if binding == "" {
				binding = existingBinding
			}
			if tokenEnv == "" {
				tokenEnv = existingEnv
			}
		case errors.Is(statErr(keyPath), fs.ErrNotExist):
			if binding == "" {
				return keyUsageError("%s does not exist: --binding names the remote binding the new key is for", keyPath)
			}
		default:
			return err
		}
		if err := remote.CheckKeyFields(binding, tokenEnv); err != nil {
			return fmt.Errorf("key file: %w", err)
		}
	}
	if err := requireSink(o, keyPath, tokenEnv); err != nil {
		return err
	}
	tokensPath, err := o.tokensFilePath()
	if err != nil {
		return err
	}
	rows, err := remoteapi.LoadTokenRows(tokensPath)
	if err != nil {
		return err
	}
	var before *remoteapi.TokenRow
	for index := range rows {
		if rows[index].ID == o.id {
			before = &rows[index]
		}
	}
	if before == nil {
		return fmt.Errorf("%w: %q in %s", remoteapi.ErrNoTokenRow, o.id, tokensPath)
	}
	token, err := remote.GenerateToken()
	if err != nil {
		return err
	}
	sha, err := remoteapi.HashToken(token)
	if err != nil {
		return err
	}
	row, err := remoteapi.RotateTokenRow(tokensPath, o.id, sha, o.unrevoke)
	if err != nil {
		return err
	}
	if keyPath != "" {
		writtenToken := token
		if tokenEnv != "" {
			writtenToken = ""
		}
		if err := remote.WriteKeyFile(keyPath, binding, writtenToken, tokenEnv, true); err != nil {
			// The old token must keep working: put its hash back.
			if _, undo := remoteapi.RotateTokenRow(tokensPath, o.id, before.SHA256, false); undo != nil {
				return fmt.Errorf("%w; the table in %s now holds the new token's hash, which is not saved anywhere (%v): rotate again", err, tokensPath, undo)
			}
			return err
		}
	}
	result := keyResult{Action: "rotate", ID: row.ID, Workspace: row.Workspace, SHA256: sha, TokensFile: tokensPath, KeyFile: keyPath, Binding: binding}
	if o.stdoutKey {
		result.Token = token
	}
	return printKeyResult(o, streams, result, func(w io.Writer) {
		fmt.Fprintf(w, "Rotated token %q (workspace %s) in %s\n", row.ID, row.Workspace, tokensPath)
		fmt.Fprintf(w, "  sha256: %s\n", sha)
		if keyPath != "" {
			fmt.Fprintf(w, "  key file: %s (binding %s)\n", keyPath, binding)
		}
		if row.Revoked {
			fmt.Fprintf(w, "  the row is still revoked: add --unrevoke or run jad key update --id %s --unrevoke\n", row.ID)
		}
	})
}

func statErr(path string) error {
	_, err := os.Lstat(path)
	return err
}

func keyRevoke(o *keyOptions, streams commandStreams) error {
	if o.id == "" {
		return keyUsageError("revoke needs --id")
	}
	tokensPath, err := o.tokensFilePath()
	if err != nil {
		return err
	}
	if err := remoteapi.RevokeTokenRow(tokensPath, o.id, o.deleteRow); err != nil {
		return err
	}
	return printKeyResult(o, streams, keyResult{Action: "revoke", ID: o.id, TokensFile: tokensPath, Removed: o.deleteRow}, func(w io.Writer) {
		if o.deleteRow {
			fmt.Fprintf(w, "Removed token %q from %s\n", o.id, tokensPath)
		} else {
			fmt.Fprintf(w, "Revoked token %q in %s\n", o.id, tokensPath)
		}
	})
}

func keyUpdate(o *keyOptions, flags *flag.FlagSet, streams commandStreams) error {
	repair := o.repair || o.fillWorkspace != ""
	changes := false
	var update remoteapi.TokenUpdate
	if flagGiven(flags, "workspace") {
		update.Workspace, changes = &o.workspace, true
	}
	if flagGiven(flags, "profiles") {
		profiles := []string(o.profiles)
		if profiles == nil {
			profiles = []string{}
		}
		update.Profiles, changes = &profiles, true
	}
	if flagGiven(flags, "actions") {
		actions := []string(o.actions)
		if actions == nil {
			actions = []string{}
		}
		update.Actions, changes = &actions, true
	}
	switch {
	case o.clearExpires && flagGiven(flags, "expires"):
		return keyUsageError("--expires and --clear-expires are alternatives")
	case flagGiven(flags, "expires"):
		update.Expires, changes = &o.expires, true
	case o.clearExpires:
		none := ""
		update.Expires, changes = &none, true
	}
	if flagGiven(flags, "max-hops") {
		if o.maxHops < 0 {
			return keyUsageError("--max-hops cannot be negative")
		}
		update.MaxHops, changes = &o.maxHops, true
	}
	switch {
	case o.revoked && o.unrevoke:
		return keyUsageError("--revoked and --unrevoke are alternatives")
	case o.revoked:
		value := true
		update.Revoked, changes = &value, true
	case o.unrevoke:
		value := false
		update.Revoked, changes = &value, true
	}
	switch {
	case repair && (o.id != "" || changes):
		return keyUsageError("--repair rewrites the whole table: it does not go with --id or the fields of one row")
	case !repair && o.id == "":
		return keyUsageError("update needs --id (or --repair)")
	case !repair && !changes:
		return keyUsageError("update has nothing to change: give a field to set")
	}
	tokensPath, err := o.tokensFilePath()
	if err != nil {
		return err
	}
	if repair {
		summary, err := remoteapi.RepairTokenTable(tokensPath, o.fillWorkspace)
		if err != nil {
			return err
		}
		return printKeyResult(o, streams, keyResult{Action: "repair", TokensFile: tokensPath, Repair: &summary}, func(w io.Writer) {
			if !summary.Changed() {
				fmt.Fprintf(w, "%s is already current (%d rows); nothing was changed\n", tokensPath, summary.Rows)
				return
			}
			fmt.Fprintf(w, "Repaired %s: %d rows, %d \"agents\" keys removed, %d workspaces filled\n", tokensPath, summary.Rows, summary.AgentsRemoved, summary.WorkspaceFilled)
		})
	}
	row, err := remoteapi.UpdateTokenRow(tokensPath, o.id, update)
	if err != nil {
		return err
	}
	return printKeyResult(o, streams, keyResult{Action: "update", ID: row.ID, Workspace: row.Workspace, TokensFile: tokensPath, Row: &row}, func(w io.Writer) {
		fmt.Fprintf(w, "Updated token %q in %s\n", row.ID, tokensPath)
	})
}

func keyList(o *keyOptions, streams commandStreams) error {
	tokensPath, err := o.tokensFilePath()
	if err != nil {
		return err
	}
	rows, err := remoteapi.LoadTokenRows(tokensPath)
	if err != nil {
		return err
	}
	if o.asJSON {
		if rows == nil {
			rows = []remoteapi.TokenRow{}
		}
		encoded, err := json.MarshalIndent(struct {
			Action     string               `json:"action"`
			TokensFile string               `json:"tokens_file"`
			Tokens     []remoteapi.TokenRow `json:"tokens"`
		}{"list", tokensPath, rows}, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(streams.stdout, "%s\n", encoded)
		return err
	}
	if len(rows) == 0 {
		fmt.Fprintf(streams.stdout, "No tokens in %s.\n", tokensPath)
		return nil
	}
	now := time.Now()
	for _, row := range rows {
		status := "active"
		if expires, err := time.Parse(time.RFC3339, row.Expires); err == nil && !now.Before(expires) {
			status = "expired"
		}
		if row.Revoked {
			status = "revoked"
		}
		expires := "never"
		if row.Expires != "" {
			expires = row.Expires
		}
		fmt.Fprintf(streams.stdout, "%s  workspace=%s  %s  expires=%s  max_hops=%d  actions=[%s]  profiles=[%s]\n",
			row.ID, row.Workspace, status, expires, row.MaxHops, strings.Join(row.Actions, ","), strings.Join(row.Profiles, ","))
	}
	return nil
}
