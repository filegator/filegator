---
title: "Single sign-on from other apps"
weight: 45
---

Other applications — a CMS, an admin panel, a customer portal — can sign a
visitor into FileGator without a password. The application builds a short,
signed URL; the browser follows it; FileGator opens a normal session.

No password crosses the boundary and no API keys are handed out. Each
application has its own secret, so one can be revoked without touching the
others.

## How it works

```
panel                       browser                    FileGator
  |  build signed URL  ->      |                            |
  |                            |  GET /auth/sso?...    ->   |  verify signature
  |                            |                            |  spend the nonce
  |                            |                            |  create session cookie
  |                            |  <- 303 to /               |
  |                            |  normal browsing       ->  |
```

The signed URL is a **ticket**, not a session:

| | Lifetime |
|---|---|
| Ticket (`/auth/sso?...`) | Until its signed `exp`; the helper defaults to 60 seconds |
| Session it creates | `security.session_ttl`, **8 hours** by default |

Once exchanged, the ticket is spent in the running process and replaying it
there returns `403` and issues nothing. The spent-nonce cache is **in memory and
per process**, however: a restart clears it and parallel replicas do not share
it, so a captured ticket can be replayed within its signed lifetime after a
restart or against another replica. The signed `exp` is capped at the
application's configured `expiry` (`0` means 60 seconds); a ticket claiming to
outlive that is refused. Keep the ticket short and run a single instance when
relying on single-use behavior; a persistent shared nonce store is not
implemented yet.

## Configure an application

```json
{
  "sso": {
    "applications": [
      {
        "name": "panel",
        "secret": "0123456789abcdef0123456789abcdef",
        "mode": "create",
        "home": "/clients/%s",
        "permissions": ["read", "download", "upload"],
        "admin_usernames": [],
        "expiry": 60
      }
    ]
  }
}
```

Generate a secret with `openssl rand -hex 32`. It must be at least 32
characters.

| Key | Meaning |
|-----|---------|
| `name` | Identifier the handoff must carry (`app=panel`). Unique, required, and without a vertical bar |
| `secret` | Shared with the application. At least 32 characters, required. **Never returned by any API** |
| `mode` | `existing`, `policy` or `create` — see below. Required |
| `home` | Home template; `%s` becomes the username. **Required** for `policy` and `create`; ignored by `existing`, which uses the account's own home |
| `permissions` | Granted in `policy`, and to accounts made by `create`. Ignored by `existing` |
| `admin_usernames` | Administrators **inside this application's sessions only**. Empty is normal. A promoted administrator is a full FileGator administrator — see below |
| `expiry` | Ticket lifetime in seconds, `0`–`3600` (`0` means the default of 60). The signed `exp` must be in the future and no later than `now + expiry`; a ticket claiming a longer life is refused |

A configuration that fails any of these checks stops startup with the
application's name and the reason, rather than failing at the first handoff.

## The three modes

| `mode` | Username FileGator already knows | Username it does not know |
|--------|----------------------------------|---------------------------|
| `existing` | signs in as that user, with **their own** permissions and home | `403` |
| `policy` | signs in with **the application's** permissions and home template | same — the account need to exist |
| `create` | signs in with **their own** permissions | account created from the policy, then signs in |

**`existing`** is the safest: the remote application can only open sessions for
people you created, and can never widen what they can do. It cannot grant
administrator unless you list the name in `admin_usernames`.

**`policy`** is for handing someone into *a folder* rather than an account. For a
customer portal, `"home": "/clients/%s"` puts `alice` in `/clients/alice` with
exactly the listed permissions. Nothing is written to the users file, so there
is nothing to clean up — and the visitor cannot reach another customer's folder
even if the portal is misconfigured.

**`create`** creates a real account on first sign-in, which you can then edit in
**Admin → Users**. Use it when the remote app owns the user list and you want
them visible here. The account has a password nobody knows, so it can only be
entered through this application, never from the login form.

## Building the URL

The signature is HMAC-SHA256 over `user|app|exp|nonce`, hex encoded.

```
GET /auth/sso?user=alice&app=panel&exp=1792933275&nonce=<32 hex chars>&sig=<hex>
sig = HMAC-SHA256(secret, "alice|panel|1792933275|cf9683ba…")
```

The fields are joined with `|` in that order; nothing is URL-encoded before
signing.

Because `|` separates the fields, the application name and the nonce must not
contain it: a handoff that names such an application or carries such a nonce
is refused, and the configuration check refuses the name. That leaves the
signed text only one way to be read. A username may contain it.

### PHP helper

Drop this in your application and call it at the moment of redirect.

```php
<?php
/**
 * Builds a signed FileGator single sign-on URL.
 *
 * The URL is single-use and expires in 60 seconds, so build it when you
 * redirect and never cache or log it.
 *
 * @param string $baseUrl  e.g. "https://files.example.com" or ".../browser"
 * @param string $app      application name configured in FileGator
 * @param string $secret   that application's secret
 * @param string $username the user to sign in as
 * @param int    $ttl      seconds the link stays valid
 * @return string
 */
function filegator_sso_url($baseUrl, $app, $secret, $username, $ttl = 60)
{
    $expiry = time() + $ttl;
    $nonce  = bin2hex(random_bytes(16));

    // Must match internal/sso.Signature: HMAC-SHA256 over
    // "user|app|exp|nonce", hex encoded.
    $payload   = $username . '|' . $app . '|' . $expiry . '|' . $nonce;
    $signature = hash_hmac('sha256', $payload, $secret);

    $query = http_build_query([
        'user'  => $username,
        'app'   => $app,
        'exp'   => $expiry,
        'nonce' => $nonce,
        'sig'   => $signature,
    ]);

    return rtrim($baseUrl, '/') . '/auth/sso?' . $query;
}
```

Use it:

```php
require 'filegator-sso.php';

header('Location: ' . filegator_sso_url(
    'https://files.example.com',    // or '.../browser' when mounted under a path
    'panel',
    getenv('FILEGATOR_SSO_SECRET'),
    $user->login
));
exit;
```

The signature this produces is pinned by a test, so it cannot drift from the
Go implementation.

Any language works — it is one HMAC:

```python
import hmac, hashlib, time, secrets

exp, nonce = int(time.time()) + 60, secrets.token_hex(16)
payload = f"alice|panel|{exp}|{nonce}"
sig = hmac.new(secret.encode(), payload.encode(), hashlib.sha256).hexdigest()
url = f"https://files.example.com/auth/sso?user=alice&app=panel&exp={exp}&nonce={nonce}&sig={sig}"
```

## Rules the implementation enforces

- **Single use within one process.** A nonce is remembered in memory until the
  ticket expires; a second use in the same running process is refused. A
  restart or another replica can accept the same ticket again within its
  lifetime.
- **Short-lived and capped.** A past `exp` is refused, and editing `exp` breaks
  the signature. A signed `exp` later than the application's configured
  `expiry` (or the 60-second default when it is `0`) is also refused, so the
  linking application cannot issue a ticket that outlives that window.
- **One reading.** `app` and `nonce` cannot contain `|`, so a signature made
  for one set of fields does not verify for another.
- **Constant-time comparison**, so a signature cannot be guessed byte by byte.
- **Indistinguishable failures.** An unknown application, a bad signature and an
  expired ticket all return the same `403`; the reason is only in the event log.
- **The username becomes a folder name safely.** A name containing `/` or `..`
  is hex-encoded before it fills `%s`, so it cannot climb out of the template.

## Administrator access

`admin_usernames` grants administrator only within sessions created by *that*
application. A portal listing `jane` cannot make anyone an administrator in
FileGator itself.

For a session that application opened, removing the name takes effect on the
next request: a `policy` session is refused and has to return through the
application, while a stored account drops back to its own role and permissions.
A normal FileGator login is unaffected. A promoted stored account keeps the
account's session fingerprint, so editing or deleting the account still ends its
session.

Leave the list empty unless you mean it. A promoted administrator session is a
**full FileGator administrator**: it can create permanent administrator
accounts, set other users' passwords, and change authentication, storage and
security settings. An application that can grant administrator therefore
delegates full administration to itself for those names; `admin_usernames` is
not a limited-admin or containment boundary.

## What a session created this way can do

The same as any session: the permissions in the policy, confined to the
template home. It cannot reach the admin area unless it is an administrator.
`create` sessions are ordinary account sessions afterwards — FileGator has no
idea how they started, and logging out works normally.

A `policy` session is re-checked against the application on every request.
Removing the application, changing its mode, home, permissions or administrator
list, or rotating its secret ends the policy sessions it already opened at their
next request; the visitor must return through the application. A `create`
session belongs to a stored account, so those application changes do not end it.

**The session does not follow the remote application's session.** Logging out
of the panel does not log the user out of FileGator; policy sessions are only
re-checked against configuration changes. They end when the session expires,
the user logs out here, or one of the application settings above changes.
Lower `security.session_ttl` if you need tighter coupling.

## Troubleshooting

Every refusal is logged as `auth.sso_failed` with the reason:

```
{"event":"auth.sso_failed","msg":"single sign-on refused","app":"panel","reason":"expired"}
```

| Reason | Cause |
|--------|-------|
| `expired` | The link was built more than `expiry` seconds ago — clock skew between servers is the usual culprit |
| `replayed` | The link was already used. Build a new one per redirect |
| `unknown user` | `mode: existing` and the account does not exist |
| `invalid` | Wrong secret, wrong `app` name, an expiry beyond the configured `expiry`, a field edited after signing, or a vertical bar in `app` or `nonce` |

A successful handoff logs `auth.sso_login`, naming the application and whether
an account was created.
