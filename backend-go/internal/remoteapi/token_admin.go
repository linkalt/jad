package remoteapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"jad/backend-go/internal/privatefile"
)

// This file is the write side of the token table: what "jad key" uses so nobody edits the file
// by hand. Every write is the whole table, checked by ParseTokens before it touches the disk and
// put in place atomically with mode 0600, so the server never sees a half-written or a rejected
// table. The table holds the SHA-256 of a token only; nothing here receives or keeps a secret
// except HashToken, which returns the hash.

// HashToken is the sha256 field of a row for a secret: the 64 lower-case hex digits of the SHA-256
// of the trimmed secret, which is what Authenticate compares.
func HashToken(secret string) (string, error) {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return "", errors.New("the token is empty")
	}
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:]), nil
}

// ErrNoTokenRow is returned when the table has no row with the id asked for.
var ErrNoTokenRow = errors.New("no token row has that id")

// LoadTokenRows reads and checks a table file, as ParseTokens does for the server. The file's
// mode is not checked here (a write sets 0600); a table that does not parse is an error, so the
// caller sees the same message the server would log.
func LoadTokenRows(path string) ([]TokenRow, error) {
	data, err := readTokenFile(path)
	if err != nil {
		return nil, err
	}
	if _, err := ParseTokens(data); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var file tokenFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return file.Tokens, nil
}

func readTokenFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("token table %s does not exist: %w", path, fs.ErrNotExist)
		}
		return nil, fmt.Errorf("token table %s cannot be read", path)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxTokenFile {
		return nil, fmt.Errorf("token table %s must be a regular file under %d bytes", path, maxTokenFile)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxTokenFile+1))
	if err != nil || int64(len(data)) > maxTokenFile {
		return nil, fmt.Errorf("token table %s cannot be read", path)
	}
	return data, nil
}

// WriteTokenRows writes the whole table. The hashes are lower-cased, and the result must pass
// ParseTokens, which is checked before the file is touched.
func WriteTokenRows(path string, rows []TokenRow) error {
	out := make([]TokenRow, len(rows))
	for index, row := range rows {
		row.SHA256 = strings.ToLower(row.SHA256)
		out[index] = row
	}
	encoded, err := json.MarshalIndent(tokenFile{SchemaVersion: 1, Tokens: out}, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if _, err := ParseTokens(encoded); err != nil {
		return err
	}
	return privatefile.Write(path, encoded, true)
}

// loadOrEmpty is LoadTokenRows, with a missing file read as an empty table.
func loadOrEmpty(path string) ([]TokenRow, error) {
	rows, err := LoadTokenRows(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return rows, err
}

func findRow(rows []TokenRow, id string) int {
	for index := range rows {
		if rows[index].ID == id {
			return index
		}
	}
	return -1
}

func hashTaken(rows []TokenRow, hash string, except int) bool {
	for index := range rows {
		if index != except && strings.EqualFold(rows[index].SHA256, hash) {
			return true
		}
	}
	return false
}

// IssueTokenRow adds a row, creating the file when it is absent. A duplicate id or sha256 is refused.
func IssueTokenRow(path string, row TokenRow) error {
	rows, err := loadOrEmpty(path)
	if err != nil {
		return err
	}
	if findRow(rows, row.ID) >= 0 {
		return fmt.Errorf("token %q already exists in %s (rotate or update it, or pick another id)", row.ID, path)
	}
	if hashTaken(rows, row.SHA256, -1) {
		return fmt.Errorf("another token in %s already has this sha256", path)
	}
	return WriteTokenRows(path, append(rows, row))
}

// RotateTokenRow replaces the sha256 of the row id and keeps everything else (workspace,
// profiles, actions, expires, max_hops). unrevoke also clears its revoked flag.
func RotateTokenRow(path, id, sha256 string, unrevoke bool) (TokenRow, error) {
	rows, err := LoadTokenRows(path)
	if err != nil {
		return TokenRow{}, err
	}
	index := findRow(rows, id)
	if index < 0 {
		return TokenRow{}, fmt.Errorf("%w: %q in %s", ErrNoTokenRow, id, path)
	}
	if hashTaken(rows, sha256, index) {
		return TokenRow{}, fmt.Errorf("another token in %s already has this sha256", path)
	}
	rows[index].SHA256 = sha256
	if unrevoke {
		rows[index].Revoked = false
	}
	return rows[index], WriteTokenRows(path, rows)
}

// RevokeTokenRow sets revoked on the row id, or removes the row when remove is set.
func RevokeTokenRow(path, id string, remove bool) error {
	rows, err := LoadTokenRows(path)
	if err != nil {
		return err
	}
	index := findRow(rows, id)
	if index < 0 {
		return fmt.Errorf("%w: %q in %s", ErrNoTokenRow, id, path)
	}
	if remove {
		rows = append(rows[:index], rows[index+1:]...)
	} else {
		rows[index].Revoked = true
	}
	return WriteTokenRows(path, rows)
}

// TokenUpdate lists the fields UpdateTokenRow changes; a nil field is left as it is. The sha256
// is never part of it. Expires "" removes the expiry.
type TokenUpdate struct {
	Workspace *string
	Profiles  *[]string
	Actions   *[]string
	Expires   *string
	MaxHops   *int
	Revoked   *bool
}

// UpdateTokenRow changes the metadata of the row id and leaves its sha256 alone.
func UpdateTokenRow(path, id string, update TokenUpdate) (TokenRow, error) {
	rows, err := LoadTokenRows(path)
	if err != nil {
		return TokenRow{}, err
	}
	index := findRow(rows, id)
	if index < 0 {
		return TokenRow{}, fmt.Errorf("%w: %q in %s", ErrNoTokenRow, id, path)
	}
	row := &rows[index]
	if update.Workspace != nil {
		row.Workspace = *update.Workspace
	}
	if update.Profiles != nil {
		row.Profiles = append([]string(nil), *update.Profiles...)
	}
	if update.Actions != nil {
		row.Actions = append([]string(nil), *update.Actions...)
	}
	if update.Expires != nil {
		row.Expires = *update.Expires
	}
	if update.MaxHops != nil {
		row.MaxHops = *update.MaxHops
	}
	if update.Revoked != nil {
		row.Revoked = *update.Revoked
	}
	return *row, WriteTokenRows(path, rows)
}

// RepairSummary says what RepairTokenTable changed.
type RepairSummary struct {
	Rows            int `json:"rows"`
	AgentsRemoved   int `json:"agents_removed"`
	WorkspaceFilled int `json:"workspace_filled"`
}

// Changed reports whether the table was rewritten.
func (s RepairSummary) Changed() bool { return s.AgentsRemoved > 0 || s.WorkspaceFilled > 0 }

// legacyRow is a row as the older versions wrote it: it may carry the removed "agents" key, and
// it may have no workspace. Any other unknown key is still an error.
type legacyRow struct {
	TokenRow
	Agents json.RawMessage `json:"agents"`
}

// RepairTokenTable brings a table of an older version up to date: it drops the removed "agents"
// key from every row and gives each row with no workspace defaultWorkspace. The result must pass
// ParseTokens and is written atomically with mode 0600. A table that is already current is not
// rewritten. A row with no workspace and no defaultWorkspace is an error, and nothing is written.
func RepairTokenTable(path, defaultWorkspace string) (RepairSummary, error) {
	data, err := readTokenFile(path)
	if err != nil {
		return RepairSummary{}, err
	}
	var file struct {
		SchemaVersion int         `json:"schema_version"`
		Tokens        []legacyRow `json:"tokens"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return RepairSummary{}, fmt.Errorf("%s: token table: %v", path, err)
	}
	var summary RepairSummary
	rows := make([]TokenRow, 0, len(file.Tokens))
	for index := range file.Tokens {
		row := file.Tokens[index].TokenRow
		if file.Tokens[index].Agents != nil {
			summary.AgentsRemoved++
		}
		if row.Workspace == "" {
			if defaultWorkspace == "" {
				return RepairSummary{}, fmt.Errorf("%s: tokens[%d] (%s) has no workspace: say which one the row reaches (--fill-missing-workspace <workspace>)", path, index, row.ID)
			}
			row.Workspace = defaultWorkspace
			summary.WorkspaceFilled++
		}
		rows = append(rows, row)
	}
	summary.Rows = len(rows)
	if !summary.Changed() {
		if _, err := ParseTokens(data); err != nil {
			return summary, fmt.Errorf("%s: %w", path, err)
		}
		return summary, nil
	}
	return summary, WriteTokenRows(path, rows)
}
