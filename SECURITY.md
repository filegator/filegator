# Security policy

FileGator is self-hosted file management software. We take security reports seriously, but we reserve advisories and CVEs for issues with a realistic security impact. This policy explains what we consider a vulnerability, what we need from a report, and how we handle the result.

## Reporting a vulnerability

Report suspected vulnerabilities **privately** through GitHub Security Advisories:

https://github.com/filegator/filegator/security/advisories

Do not open a public issue, discussion or pull request for a suspected vulnerability. Do not test against an instance you do not own or have explicit permission to test.

Please include:

- the FileGator version or Docker image tag;
- the authentication backend and storage backend involved;
- the exact request, steps or minimal test that reproduces the behavior;
- the version or environment in which you observed it;
- what an attacker can do that they could not do before, and which account or data they can reach;
- any output from the test, not just a description of the code path.

A working reproduction or test is worth more than a long write-up. If a report only describes what the code might do, say so plainly rather than presenting it as a demonstrated attack.

## Security model and trust boundaries

- The **administrator** is trusted. An administrator can manage users, choose the authentication provider and storage backend, read all repository files and change configuration. A user who already has administrator access is not escalating privileges by using those features.
- A **user** is confined to their home folder and may only perform actions allowed by their permissions (`read`, `write`, `upload`, `download`, `batchdownload`, `zip`, `chmod`).
- The **guest** account is anonymous and read-only. Write access for guests is never intended to work.
- **Share links** are bearer credentials. Anyone who has the link is meant to be able to use it until it expires or `sharing.key` is rotated.
- The server configuration, `private/` directory, database and underlying storage credentials are the operator's responsibility. Local filesystem access, a compromised host, and an attacker who can already modify configuration or the binary are outside this model.

## What is in scope

We are interested in reports that cross one of the boundaries above, for example:

- a user reaching another user's home folder or files outside their own;
- path confinement bypasses, including through upload, rename, copy, archive operations, share links and the API;
- a user gaining permissions, the administrator role, or an authenticated session they should not have;
- authentication or session bypasses, CSRF bypasses, or session fixation;
- stored, reflected or DOM XSS, or injection that lets one user run script in another user's or an administrator's session;
- a share link exposing more than the selected file, surviving revocation, or allowing writes;
- remote code execution, SQL injection, LDAP injection or command injection;
- disclosure of passwords, session keys, share keys or other users' data.

## What does not receive an advisory

The following are usually correctness bugs or hardening opportunities. We still want to know about real bugs, but they do not receive a security advisory or CVE, and they may be fixed in a normal release without a security credit:

- behavior that requires administrator, shell, filesystem or configuration access;
- behavior that only affects the attacker's own account or own files;
- missing hardening headers, directory listing on an already public folder, version disclosure, or similar scanner findings without a demonstrable attack;
- password policy, brute-force or rate-limiting suggestions where no auth-bypass is shown;
- denial of service, resource exhaustion or large-request findings without a realistic impact on other users;
- timing or race conditions whose exploitation requires the account holder's own valid password and a concurrent administrator action — these are fixed as correctness bugs, but we do not treat a narrowly timed snapshot overwrite as a security advisory unless it gives the attacker access to a different account or to data they never had access to;
- theoretical issues with no working reproduction, and issues that exist only after deliberately weakening the documented configuration;
- dependency version warnings without a path that is reachable in FileGator.

If you are unsure whether something qualifies, report it privately and describe the impact. We will make the call.

## How we handle reports

We aim to acknowledge a complete report within a few days. We triage it against the model above and reply privately with one of these outcomes:

1. **Confirmed vulnerability** — we fix it, and publish a GitHub Security Advisory with an accurate severity and affected versions when the impact warrants one.
2. **Valid bug or hardening fix** — we fix it in a normal release. It does not receive an advisory, CVE or security credit unless we decide otherwise.
3. **Out of scope, duplicate or not reproducible** — we close the report and explain why briefly when that is useful.

We do not have a bug bounty. We do not guarantee a CVE, an advisory, a particular severity score, public credit or a response to extended debate about any of those. CVSS scores are set by the maintainers based on realistic deployment and impact, not worst-case theoretical preconditions. Asking for a CVE, disputing a severity classification, or submitting the same finding as a public issue does not change the outcome.

If a report needs clarification, we will ask once. Reports that appear automated or copied from a template, that cannot answer a concrete question about reproduction or impact, or that are sent repeatedly will be closed.

## Disclosure

Please give us time to release a fix before disclosing publicly. For a confirmed vulnerability we coordinate the advisory date with the reporter and credit them by name or handle unless they prefer otherwise. For hardening fixes and normal bugs, the change is documented in the release or commit and is not embargoed.

For sensitive reports, you can use the private GitHub advisory thread to discuss disclosure timing and credit.
