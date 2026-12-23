---
title: "Database users"
weight: 30
---

FileGator can read users from a MySQL/MariaDB or PostgreSQL table instead of
`private/users.json`. This is useful when the accounts already live in another
application's database.

## The table is not created for you

FileGator **never creates or migrates the table**. Create it first, then point
the configuration at it. On startup FileGator checks that the table is readable
and refuses to start with an actionable message if it is not.

The column layout is identical to `users.json`:

| Column | Type | Notes |
|--------|------|-------|
| `username` | string, primary key | login name |
| `name` | string | display name |
| `role` | string | `guest`, `user` or `admin` |
| `permissions` | string | pipe-separated, e.g. `read|write|zip` |
| `homedir` | string | home folder, `/` for the storage root |
| `password` | string | bcrypt hash (`$2y$…`) |
| `totp_secret` | string, default `''` | optional base32 TOTP secret; blank when two-factor authentication is off |
| `totp_enabled` | boolean, default false | whether the secret is active; a pending secret is not required at login |
| `totp_last_step` | bigint, default `0` | last accepted 30-second step, which stops a code being replayed |

The three `totp_*` columns are optional. A table without them still starts and
exactly as before, with two-factor authentication unavailable; adding them
enables it. See [Enabling two-factor authentication on an existing
table](#enabling-two-factor-authentication-on-an-existing-table).

Username comparison follows the database collation: PostgreSQL compares
exactly, while MySQL/MariaDB's default `utf8mb4` collation treats names that
differ only in case as the same account. Use a case-sensitive collation on the
`username` column if distinct names by case are required.

### MySQL / MariaDB

The Go driver requires **MySQL 8.0 or later, or MariaDB 10.11 or later**.
Older servers are no longer supported by the driver, even if they still answer
queries. Both the driver's own minimum and the tested database versions are
documented in its changelog.

```sql
CREATE TABLE users (
  username      VARCHAR(190) NOT NULL PRIMARY KEY,
  name          VARCHAR(190) NOT NULL DEFAULT '',
  role          VARCHAR(16)  NOT NULL DEFAULT 'user',
  permissions   VARCHAR(255) NOT NULL DEFAULT '',
  homedir       VARCHAR(255) NOT NULL DEFAULT '/',
  password      VARCHAR(255) NOT NULL DEFAULT '',
  totp_secret   VARCHAR(255) NOT NULL DEFAULT '',
  totp_enabled  TINYINT(1)   NOT NULL DEFAULT 0,
  totp_last_step BIGINT      NOT NULL DEFAULT 0
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

INSERT INTO users (username, name, role, permissions, homedir, password)
VALUES ('admin', 'Admin', 'admin',
        'read|write|upload|download|batchdownload|zip|chmod', '/',
        '$2y$10$Nu35w4pteLfc7BDCIkDPkecjw8wsH8Y2GMfIewUbXLT7zzW6WOxwq');
```

The hash above is the default `admin123` password. **Change it after the first
login.** `FILEGATOR_ADMIN_PASSWORD` does not apply here: it seeds the users
file, and a SQL-backed installation never has one.

### Guest account

A SQL-backed installation has no guest account unless the table has one: unlike
`users.json`, nothing is seeded for you. Guest access stays **off** until a row
with the username `guest` and the role `guest` exists **and** can `read`. Add it
with:

```sql
INSERT INTO users (username, name, role, permissions, homedir, password)
VALUES ('guest', 'Guest', 'guest', '', '/', '');
```

With empty permissions the row does nothing: anonymous visitors get the login
screen. Grant `read` (and optionally `download` and `batchdownload`) and set
`homedir` to the folder to publish. See
[Guest access]({{< ref "guest-access.md" >}}) for what a guest may do. The row
can also be created from **Admin → Users**.

### PostgreSQL

```sql
CREATE TABLE users (
  username       TEXT PRIMARY KEY,
  name           TEXT NOT NULL DEFAULT '',
  role           TEXT NOT NULL DEFAULT 'user',
  permissions    TEXT NOT NULL DEFAULT '',
  homedir        TEXT NOT NULL DEFAULT '/',
  password       TEXT NOT NULL DEFAULT '',
  totp_secret    TEXT NOT NULL DEFAULT '',
  totp_enabled   BOOLEAN NOT NULL DEFAULT FALSE,
  totp_last_step BIGINT NOT NULL DEFAULT 0
);

INSERT INTO users (username, name, role, permissions, homedir, password)
VALUES ('admin', 'Admin', 'admin',
        'read|write|upload|download|batchdownload|zip|chmod', '/',
        '$2y$10$Nu35w4pteLfc7BDCIkDPkecjw8wsH8Y2GMfIewUbXLT7zzW6WOxwq');
```

## Enabling two-factor authentication on an existing table

Existing tables do not need the columns unless two-factor authentication is
wanted. Without them the server starts normally and reports the capability as
unavailable; selecting a policy other than **Disabled** on **Admin → Auth** is
refused with a message pointing here.

Run the matching statement once, then restart FileGator (or save the Auth page
again, which reopens the provider):

```sql
-- MySQL / MariaDB
ALTER TABLE users
  ADD COLUMN totp_secret    VARCHAR(255) NOT NULL DEFAULT '',
  ADD COLUMN totp_enabled   TINYINT(1)   NOT NULL DEFAULT 0,
  ADD COLUMN totp_last_step BIGINT       NOT NULL DEFAULT 0;
```

```sql
-- PostgreSQL
ALTER TABLE users
  ADD COLUMN totp_secret    TEXT    NOT NULL DEFAULT '',
  ADD COLUMN totp_enabled   BOOLEAN NOT NULL DEFAULT FALSE,
  ADD COLUMN totp_last_step BIGINT  NOT NULL DEFAULT 0;
```

Existing rows start with two-factor authentication off. The secret is stored in
the same row as the password hash, so a database backup or a read of the table
is a credential: protect it like the password column. See [Two-factor
authentication]({{< ref "authentication.md" >}}).

## Configuration

In `private/config.json`:

```json
{
  "auth": {
    "type": "mysql",
    "sql": {
      "dsn": "filegator:secret@tcp(127.0.0.1:3306)/filegator",
      "table": "users",
      "user_cache_ttl": 60,
      "max_open_conns": 10,
      "max_idle_conns": 5,
      "timeout": 10
    }
  }
}
```

Use `"type": "postgres"` with a PostgreSQL DSN:

```json
{
  "auth": {
    "type": "postgres",
    "sql": {
      "dsn": "postgres://filegator:secret@127.0.0.1:5432/filegator?sslmode=require",
      "table": "users",
      "user_cache_ttl": 60,
      "max_open_conns": 10,
      "max_idle_conns": 5,
      "timeout": 10
    }
  }
}
```

| Option | Default | Meaning |
|--------|---------|---------|
| `dsn` | — | driver connection string (required) |
| `table` | `users` | table name |
| `user_cache_ttl` | 60 | seconds a resolved user is cached. `0` means the default, not "no cache". Changes made in FileGator clear the cache; changes made directly in the database can take up to this long to affect an existing session |
| `max_open_conns` | driver default | connection pool limit. `0` leaves the driver's own limit |
| `max_idle_conns` | driver default | idle connections kept |
| `timeout` | 10 | seconds per query |

The same settings are available in **Admin → Auth**.

## What changes with a database provider

- Users are **managed in FileGator** (create, edit, delete, password change)
  because the provider is writable. This is different from LDAP, where accounts
  live in the directory.
- The **DSN is never returned by the API**. Leave the field blank when saving to
  keep the stored value, as long as the database type is unchanged. Switching
  between MySQL and PostgreSQL requires the DSN for the new driver.
- Passwords are bcrypt hashes. Plain-text passwords are rejected, and an
  existing FileGator database therefore keeps working unchanged.
