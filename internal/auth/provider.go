package auth

// Caps describes which operations an auth provider supports. Operations are
// omitted (false) where they are meaningless or unsupported, so callers can
// hide the corresponding UI instead of showing buttons that fail.
type Caps struct {
	// ManageUsers reports whether the admin can add, edit and delete users.
	// False for read-only providers such as LDAP or a WordPress integration.
	ManageUsers bool
	// ChangePassword reports whether a signed-in user can change their own
	// password through the provider.
	ChangePassword bool
	// MFA reports whether the provider can store a TOTP secret per account.
	// False for providers that only read identities (LDAP) or whose schema
	// does not carry one (SQL) until a migration adds it.
	MFA bool
}

// MFA is the optional interface a provider implements to store per-account
// TOTP secrets. It is separate from Provider so existing provider
// implementations keep compiling and MFA simply stays unavailable until they
// opt in.
type MFA interface {
	// SetMFASecret stores an unconfirmed secret for username, replacing any
	// earlier pending one. It refuses an account that already has MFA active.
	SetMFASecret(username, secret string) (*User, error)
	// EnableMFA activates the pending secret after the user proved they can
	// generate a code for it. The accepted time step is recorded in the same
	// write so the confirmation code cannot then be replayed at login.
	EnableMFA(username, secret string, step int64) (*User, error)
	// ConsumeMFAStep records a successfully verified login code and refuses a
	// step that is not newer than the last accepted one. secret must still be
	// the stored active secret.
	ConsumeMFAStep(username, secret string, step int64) (*User, error)
	// ClearMFA removes the secret and disables MFA, leaving every other field
	// of the account untouched. It is idempotent.
	ClearMFA(username string) (*User, error)
}

// Provider is the backend-agnostic auth surface. UsersFile implements it for
// the local JSON file; a database, LDAP or WordPress provider implements it
// instead, so the rest of the application never cares where users come from.
type Provider interface {
	Authenticate(username, password string) (*User, error)
	Find(username string) (*User, error)
	List() ([]*User, error)
	Add(u *User, password string) (*User, error)
	Update(oldUsername string, u *User, password string) (*User, error)
	Delete(username string) error
	// SetPassword replaces only the stored password. Account fields changed
	// concurrently (role, home, permissions, name) are left alone.
	SetPassword(username, password string) (*User, error)
	// ChangePassword verifies the current password and replaces only the
	// stored password, atomically with the verification. A concurrent
	// password reset is reported as ErrInvalidPassword rather than
	// overwritten.
	ChangePassword(username, currentPassword, newPassword string) (*User, error)
	Guest() *User

	// SessionFingerprint returns a value that changes whenever the user's
	// session-relevant fields (password, role, home, permissions) change.
	// Providers choose the source: the file provider hashes the stored
	// password; LDAP might use a modify timestamp.
	SessionFingerprint(u *User) string

	// Writable reports whether the backing store accepts writes.
	Writable() bool

	// DefaultAdminPassword reports whether any admin still uses the default.
	DefaultAdminPassword() bool

	// Capabilities reports which operations the provider supports.
	Capabilities() Caps
}
