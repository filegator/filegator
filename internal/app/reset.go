package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/auth/jsonfile"
	sqlprovider "github.com/filegator/filegator/internal/auth/sql"
	"github.com/filegator/filegator/internal/config"
)

// ResetAdminPassword sets an account's password without the current one, for an
// operator who has lost access. It runs in the same process as the server
// binary but does not start it: no socket, no storage, no session.
//
// What it exists for: with one administrator and a forgotten password the
// instance is unreachable. Editing the password hash in private/users.json by
// hand is not something to ask of anyone, and deleting the file to get the
// shipped defaults back also deletes every other account. This is the escape
// hatch, and it is deliberately a command that needs shell access to the server
// — the same boundary as editing the file, without the risk of getting it
// wrong.
//
// Every session of the account ends with the change, because the session
// fingerprint covers the password hash.
//
// It reads the auth section of the config to find the users file, so
// -config has to point at the same file the server uses.
func ResetAdminPassword(configPath, username string, in io.Reader, out io.Writer) error {
	if username == "" {
		return errors.New("no username given")
	}

	store, err := loadExistingConfig(configPath)
	if err != nil {
		return err
	}
	if store.Get().Auth.Type != config.AuthTypeJSON {
		// There is nothing here to rewrite. Saying which provider is in use
		// saves an operator from hunting for a users file that does not exist.
		return fmt.Errorf("auth type is %q: passwords for this installation live in the directory or database, "+
			"not in a users file, so reset it there", store.Get().Auth.Type)
	}

	users := jsonfile.NewUsersFile(store.Get().Auth.UsersFile)
	u, err := users.Find(username)
	if err != nil {
		if errors.Is(err, auth.ErrUserNotFound) {
			// Name the accounts that exist: the username is the part people
			// forget, and "not found" on its own is a dead end.
			return errNoSuchUser(username, store.Get().Auth.UsersFile, users)
		}
		return err
	}
	if u.Role == auth.RoleGuest {
		return fmt.Errorf("%q is the guest account and has no password", username)
	}
	if !users.Writable() {
		return fmt.Errorf("%s cannot be written; fix its permissions first", store.Get().Auth.UsersFile)
	}

	password, err := readNewPassword(in, out)
	if err != nil {
		return err
	}

	// SetPassword touches only the password, so a concurrent administrator
	// edit to the account is never written back from this stale snapshot.
	if _, err := users.SetPassword(u.Username, password); err != nil {
		return fmt.Errorf("write password: %w", err)
	}
	fmt.Fprintf(out, "password for %q in %s was changed\n", username, store.Get().Auth.UsersFile)
	fmt.Fprintln(out, "every session for that account has ended; sign in with the new password")
	return nil
}

// ResetAdminMFA clears an account's TOTP secret for an operator whose
// authenticator was lost. Like ResetAdminPassword it needs shell access and
// does not start the server. Every session of the account ends because the
// session fingerprint covers the active secret. The account keeps its password
// and every other field; the user enrols a new authenticator after signing in.
func ResetAdminMFA(configPath, username string, out io.Writer) error {
	if username == "" {
		return errors.New("no username given")
	}
	store, err := loadExistingConfig(configPath)
	if err != nil {
		return err
	}
	if store.Get().Auth.Type != config.AuthTypeJSON {
		return clearAdminMFASQL(store, username, out)
	}
	users := jsonfile.NewUsersFile(store.Get().Auth.UsersFile)
	u, err := users.Find(username)
	if err != nil {
		if errors.Is(err, auth.ErrUserNotFound) {
			return errNoSuchUser(username, store.Get().Auth.UsersFile, users)
		}
		return err
	}
	if u.Role == auth.RoleGuest {
		return fmt.Errorf("%q is the guest account and has no second factor", username)
	}
	if !users.Writable() {
		return fmt.Errorf("%s cannot be written; fix its permissions first", store.Get().Auth.UsersFile)
	}
	if !u.MFAEnabled() {
		fmt.Fprintf(out, "two-factor authentication is not enabled for %q\n", username)
		return nil
	}
	// ClearMFA touches only the TOTP fields, so a concurrent administrator
	// edit to the account is never written back from this stale snapshot.
	if _, err := users.ClearMFA(u.Username); err != nil {
		return fmt.Errorf("clear two-factor authentication: %w", err)
	}
	fmt.Fprintf(out, "two-factor authentication for %q in %s was cleared\n", username, store.Get().Auth.UsersFile)
	fmt.Fprintln(out, "every session for that account has ended; sign in with the password and set up a new authenticator")
	return nil
}

// clearAdminMFASQL handles the database providers: it connects with the
// configured DSN and clears the columns on one row. A table without the
// optional TOTP columns is reported as needing the migration, not as a
// missing enrolment.
func clearAdminMFASQL(store *config.Store, username string, out io.Writer) error {
	var dialect sqlprovider.Dialect
	switch store.Get().Auth.Type {
	case config.AuthTypeMySQL:
		dialect = sqlprovider.MySQL
	case config.AuthTypePostgres:
		dialect = sqlprovider.Postgres
	case config.AuthTypeLDAP:
		return fmt.Errorf("auth type is %q: LDAP accounts do not support two-factor authentication", store.Get().Auth.Type)
	default:
		return fmt.Errorf("auth type is %q: two-factor secrets do not live there", store.Get().Auth.Type)
	}
	provider, err := sqlprovider.New(store.Get().Auth.SQL, dialect)
	if err != nil {
		return err
	}
	defer provider.Close()
	if !provider.Capabilities().MFA {
		return fmt.Errorf("the SQL users table has no totp_secret, totp_enabled and totp_last_step columns; run the migration in docs/content/database.md first")
	}
	u, err := provider.Find(username)
	if err != nil {
		if errors.Is(err, auth.ErrUserNotFound) {
			return fmt.Errorf("no account named %q in the %s users table", username, dialect.Name)
		}
		return err
	}
	if u.Role == auth.RoleGuest {
		return fmt.Errorf("%q is the guest account and has no second factor", username)
	}
	if !u.MFAEnabled() {
		fmt.Fprintf(out, "two-factor authentication is not enabled for %q\n", username)
		return nil
	}
	if _, err := provider.ClearMFA(u.Username); err != nil {
		return fmt.Errorf("clear two-factor authentication: %w", err)
	}
	fmt.Fprintf(out, "two-factor authentication for %q in the %s users table was cleared\n", username, dialect.Name)
	fmt.Fprintln(out, "every session for that account has ended; sign in with the password and set up a new authenticator")
	return nil
}

// readNewPassword asks for the password twice.
func readNewPassword(in io.Reader, out io.Writer) (string, error) {
	first, err := promptHidden(in, out, "New password: ")
	if err != nil {
		return "", err
	}
	if first == "" {
		return "", errors.New("the password is empty")
	}
	second, err := promptHidden(in, out, "Repeat password: ")
	if err != nil {
		return "", err
	}
	if first != second {
		return "", errors.New("the passwords do not match")
	}
	return first, nil
}

// promptHidden prints a prompt and reads a line with the terminal echo turned
// off.
//
// Hiding the input is done with `stty`, the only way available without adding a
// dependency (the project vendors no terminal package, and ioctl through
// golang.org/x/sys would pull one in for this). When stdin is not a terminal —
// a pipe, or a platform without stty — the line is read in the clear and the
// caller is told, rather than the password being echoed without a word about it.
func promptHidden(in io.Reader, out io.Writer, prompt string) (string, error) {
	if file, ok := in.(*os.File); ok && isTerminal(file) && commandExists("stty") {
		fmt.Fprint(out, prompt)
		restore := setEcho(file, false)
		defer func() {
			restore()
			fmt.Fprintln(out)
		}()
	} else {
		fmt.Fprintln(out, "warning: this input cannot be hidden, so the password will be visible as you type it")
		fmt.Fprint(out, prompt)
	}
	line, err := readLine(in)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// readLine reads one line from in, one byte at a time.
//
// It does not wrap the reader in a bufio.Reader, which is the obvious way to
// read a line: bufio reads ahead into its own buffer, so asking twice for a
// password — "New password:" then "Repeat password:" — left the second prompt
// with nothing to read and reported "the passwords do not match". Reading one
// byte at a time leaves the reader untouched for the next prompt, and a
// password is short enough that the cost does not matter.
func readLine(in io.Reader) (string, error) {
	var b strings.Builder
	buf := make([]byte, 1)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			b.WriteByte(buf[0])
			if buf[0] == '\n' {
				return b.String(), nil
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return b.String(), nil
			}
			return "", err
		}
	}
}

// isTerminal reports whether f is a character device, which is how a terminal
// looks on the platforms this runs on.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

func commandExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// setEcho turns terminal echo off and returns a function that turns it back on.
// It is best effort: a failure leaves the password visible, which the caller has
// already warned about by only taking this path on a terminal.
func setEcho(f *os.File, on bool) func() {
	cmd := exec.Command("stty", "-echo")
	cmd.Stdin = f
	_ = cmd.Run()
	return func() {
		restore := exec.Command("stty", "echo")
		restore.Stdin = f
		_ = restore.Run()
	}
}
