---
title: "Sharing"
weight: 42
---

FileGator can create **public links to single files**. A link works without an
account until it expires, and nothing about it is stored on the server: the
token carries the file path, the expiry and the sharer's display name. That
keeps the feature database-free, but it also shapes what it can and cannot do,
so the limits are listed below.

Sharing is **off by default**.

## Turning it on

Open **Admin → Sharing**:

| Setting | Meaning |
|---------|---------|
| **Enable file sharing** | The switch. When off, the Share action is hidden and every existing link answers `404` |
| **Who can create sharing links** | **Administrators only**, or **Administrators and users**. A user also needs the `download` permission |
| **Link lifetime (days)** | How long every **new** link stays valid |

Saving with sharing enabled for the first time generates a **sharing key**.
The key is stored in `config.json`, is never returned by an API, and is
separate from the session key: rotating it ends links, not sessions.

## Creating a link

In the file browser, open a file's **⋯** menu and choose **Share**. The link is
copied to the clipboard and a confirmation appears. No dialog is needed: the
lifetime is the administrator's setting and applies to every link.

If the browser cannot use the clipboard (an installation served over plain
HTTP, for example), a dialog shows the link so it can be copied by hand.

The copied URL uses the address the sharer is browsing. An administrator who
opens FileGator on an internal hostname creates links on that hostname; share
from the public address if the link is meant for someone outside.

## What the recipient sees

The link opens a small page with:

- the file name, size and modification time;
- **Shared by** the sharer's display name;
- when the link expires;
- a **Download** button, or **View** and **Download** for types listed in
  `download_inline` (PDFs and images by default). View opens the file in the
  tab; Download saves it under its name.

An expired link says so. An invalid, rotated or wrong-storage link answers the
same `404` as an unknown one. A file deleted after the link was created shows
"the file is no longer available".

## Revoking links

There is **no per-link revocation and no list of active links**. The key is the
only state, which is what keeps the feature free of a database.

- **Rotate key** replaces the key and invalidates **every** existing link
  immediately. Sessions are not affected; users stay signed in.
- **Disabling** file sharing clears the key, so re-enabling cannot revive links
  that were already handed out.
- **Changing the lifetime** affects new links only. Existing links keep the
  expiry they were created with.

An administrator who needs one link to stop should rotate the key and let the
recipients ask for a new one.

## Who can share

| Account | Can create a link |
|---------|-------------------|
| Administrator | Yes, whenever sharing is enabled |
| User with `download` | Yes, when **Administrators and users** is selected |
| User without `download` | No |
| Guest / anonymous visitor | **Never** |

The guest restriction is deliberate: there is no accountable owner behind an
anonymous session. Guest access still publishes its folder as before; it does
not create links. See [Guest access]({{< ref "guest-access.md" >}}).

There is no separate `share` permission. To stop one person sharing without
changing the installation's policy, remove their `download` permission — the
same permission that lets them download at all.

## Security

A link is a **bearer capability**: anyone holding it can download the file
until it expires. Pass it the way you would pass the file.

- Links are AES-256-GCM encrypted with the sharing key. The path and the login
  name are not readable from the URL, browser history or proxy logs.
- The token is never written to the event log — including IP-blocked requests,
  where both `/s/` and `/api/share/` paths are redacted; access entries identify
  the link by an opaque id and the owner's account, not by the URL.
- The landing page is served with `no-store`, `noindex` and `no-referrer`.
- A link is bound to the storage backend that created it. Changing the storage
  root or backend makes old links answer `404` instead of resolving a
  same-named path in another store.
- There is **no password protection**. A password would have to travel in the
  URL, where anyone holding the link could attack it offline.

## Limitations

- **Moving, renaming or deleting a file outside FileGator** breaks its link.
  The next request answers `404`. Doing it inside FileGator breaks it the same
  way; the token is fixed when the link is created.
- **Deleting the owner or removing their permissions does not revoke their
  existing links.** They run until expiry. Rotate the key when offboarding
  someone.
- **Changing the lifetime does not shorten existing links.** Rotate the key to
  end them now.
- **Restoring an old `config.json` from a backup restores its sharing key**, so
  links from that period can become valid again until their expiry.
- **Several servers must share the same configuration and a correct clock.**
  The key, and therefore every link, is only meaningful where the same
  `config.json` is in use.
- **Folder links, upload requests and download limits are not implemented.**
  The token already carries a kind, so folder links can be added later without
  changing existing links.

## Compared with version 7

Version 7 had no share links. Its **Copy link** produced
`?r=/download&path=<base64>`, which only worked for a signed-in user or for the
guest account, and had no expiry or revocation. Version 8's links are new: they
work for anyone holding the URL, expire, and can be revoked all at once by
rotating the key. The token format, the storage binding and the redacted logs
are also new. See [Upgrading]({{< ref "upgrading.md" >}}).

## Configuration

The same settings are in `config.json`; the **Admin → Sharing** page edits them.

```json
{
  "sharing": {
    "enabled": true,
    "allow_users": true,
    "lifetime": 604800,
    "key": "…"
  }
}
```

| Key | Meaning |
|-----|---------|
| `enabled` | The switch. Off means no link is created and no link works |
| `allow_users` | `true` lets users with `download` create links; `false` restricts it to administrators |
| `lifetime` | Seconds every new link stays valid |
| `key` | 32 bytes as 64 hex characters, generated on first enable. **Write-only** |

`key` is removed from the public configuration and from every response. The
admin page shows only a short fingerprint, so a rotation is visible without
exposing the key. The full option reference is in
[Configuration]({{< ref "configuration.md" >}}#sharing).

## HTTP API

Creating and revoking links are ordinary authenticated endpoints; using a link
needs no session. The generated tables in [HTTP API]({{< ref "api.md" >}}#sharing)
list them, including the error codes for an expired link (`share_expired`) and
a deleted file (`share_gone`).
