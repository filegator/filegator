---
title: "Storage backends"
weight: 25
---

A storage backend is where a user's files actually live. It is chosen in
**Admin → Repository**, which validates the settings before switching: if the new
backend cannot be reached or its root cannot be read, the previous one stays
active and nothing is saved.

## What stays the same

Every backend sees the same thing: one root, folders that are real directories,
and users confined to their home folder. A folder under `homedir` is reachable
with `/` and nothing above it — `..`, absolute paths and symlinks cannot escape,
and the check lives in the backend, not in the HTTP layer.

Files look identical whichever backend is used, so switching does not change how
the interface behaves.

## Symlinks

**Symlinks in a FileGator storage tree are not recommended.** FileGator itself
cannot create symlinks: the web interface and API create ordinary files,
directories and archives, and a symlink entry inside a zip archive is extracted
as a regular file containing the link target. FileGator also checks resolved
paths and refuses operations that would leave a user's home.

Despite those checks, symlinks placed in a managed tree from outside — by hand,
another application, a migration, a git checkout or a shared SFTP account — can
still create security and operational surprises for other tools, backups and
services that follow them. Keep managed storage roots free of symlinks unless
you specifically need them and have verified where every target points; review
existing links before migrating a folder into FileGator.

## Local folder (default)

```json
{
  "storage": {
    "type": "local",
    "root": "repository",
    "min_free_percent": 10
  }
}
```

| Key | Default | Meaning |
|-----|---------|---------|
| `root` | `repository` | Folder on this machine. Relative to the working directory, or absolute. Must not be empty; an empty root is refused at startup instead of serving the working directory |
| `min_free_percent` | `10` | Refuse content-growing writes while less than this percentage of the disk is free. `0` disables the check |

The admin can point it at **any folder on the server** with a folder picker, and
the change applies immediately. Use an absolute path in production so a
different working directory cannot change what users see.

Permissions are the operating system's. FileGator runs as one user, so that user
must be able to read and write everything inside the root.

### Free-space guard

The guard applies to the filesystem holding the local storage root, not to a
user's home folder. It refuses uploads, new files, saves, copies, zip and unzip
when the disk is below `min_free_percent`; rename, move, delete, chmod and mkdir
stay available so an administrator can recover space.

The check reserves the size of an upload, save, zip or unzip before writing where
that size is known. Copy enforces the same allowance file by file as it walks
the tree, so a large folder is refused without a separate measuring pass. A byte
budget stops an unknown or lying size from writing past the reserve. A copy or
archive that would cross the line is refused instead of filling the disk.

If free space cannot be read, the write is allowed: the operating system still
refuses a genuinely full disk, and a broken probe must not turn the file manager
into a read-only one. **Admin → Files** shows the current free space when the
backend reports it, alongside the threshold. The NetBSD build cannot read free
space with the standard library and therefore reports it as unavailable, so the
guard does not apply there. The guard is not a per-user quota, and it cannot
stop another process on the same machine from filling the disk.

## SFTP

```json
{
  "storage": {
    "type": "sftp",
    "sftp": {
      "host": "files.example.com",
      "port": 22,
      "user": "filegator",
      "password": "",
      "private_key": "/etc/filegator/id_ed25519",
      "known_hosts": "/etc/filegator/known_hosts",
      "insecure_ignore_host_key": false,
      "timeout": 30
    },
    "root": "/srv/files"
  }
}
```

| Key | Default | Meaning |
|-----|---------|---------|
| `host`, `port` | — , `22` | SSH server |
| `user` | — | Login name |
| `password` or `private_key` | — | One is required. The key must be unencrypted PEM/OpenSSH |
| `known_hosts` | `""` | Path to a `known_hosts` file. **Required** unless `insecure_ignore_host_key` is `true`; an empty value without that flag stops startup |
| `insecure_ignore_host_key` | `false` | Explicitly accepts any server host key. Insecure: credentials and files can be intercepted; use only for throwaway setups |
| `timeout` | `15` | Seconds for connecting and for individual operations. `0` means the default |
| `root` | — | Remote folder served as `/` |

SFTP has no server-side copy, so copying streams through FileGator (bounded to
4 MB in memory). Large folders copied over a slow link therefore take as long as
downloading and uploading them.

The SSH/SFTP session is opened at startup and watched for disconnects. If it
drops (network loss, server restart or idle timeout), the next operation dials
a fresh session; read-only calls that fail on a dropped connection retry once.
A mutating request already in flight fails and must be retried by the caller,
because the server may have applied it before the reply was lost. Transfers
already in progress are not resumed. `Close` (shutdown or switching storage
settings) ends the session and prevents further reconnects.

## S3

```json
{
  "storage": {
    "type": "s3",
    "s3": {
      "bucket": "my-files",
      "region": "us-east-1",
      "endpoint": "",
      "access_key": "…",
      "secret_key": "…",
      "use_path_style": false,
      "prefix": "team",
      "timeout": 60
    }
  }
}
```

| Key | Meaning |
|-----|---------|
| `bucket` | Bucket name |
| `region` | AWS region. Some compatible services ignore it but require a value |
| `endpoint` | Override the AWS host, e.g. `https://nyc3.digitaloceanspaces.com`. Empty means AWS |
| `access_key`, `secret_key` | Credentials |
| `use_path_style` | Put the bucket in the path instead of the host name. **MinIO and most self-hosted services need `true`** |
| `prefix` | Key prefix, so one bucket can hold several repositories |
| `timeout` | Seconds per request. Default `60`; `0` means the default |

S3 has no directories. Folders are placeholder objects with a trailing `/`;
FileGator creates and lists them so the interface still shows a folder tree.

### Limitations

- **Single objects are capped at 5 GiB.** Multipart upload is not implemented, so
  a larger file fails with a clear error rather than silently truncating.
- **`chmod` is unavailable.** Object stores have no permission bits, so the
  action is hidden.
- **Renaming and copying a folder is one request per object.** A folder with
  10 000 files takes 10 000 requests.
- Deleting a folder deletes its objects; there is no trash.

## Choosing one

| | Local | SFTP | S3 |
|---|---|---|---|
| Speed | fastest | network-bound | network-bound |
| Server-side copy | yes | no | no |
| Server-side rename | yes | yes | copy + delete |
| Permission bits | yes | yes | no |
| Max file size | disk | disk | 5 GiB |
| Needs a writable volume | yes | no | no |

For a single server, local storage is simplest and fastest. SFTP suits
"files already on another machine". S3 suits containers with no persistent disk,
at the cost of size limits and slow bulk operations.

## Security notes

- **Credentials live in `config.json` in plain text.** Restrict it:
  `chmod 600 private/config.json`, and do not commit it (`private/` is
  git-ignored).
- API responses never return the SFTP password or S3 secret. An empty value in
  the admin form keeps the stored one, including when switching to a different
  backend: the inactive settings stay in `config.json`.
- Nothing is written into a user's folders by FileGator itself — no index files,
  no metadata. Any existing folder can be pointed at and managed.
