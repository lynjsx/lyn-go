# Security Policy

## Reporting a vulnerability

Please do not open a public issue for security problems.

Report vulnerabilities privately through GitHub's private vulnerability reporting:
open https://github.com/lynjsx/lyn-go/security/advisories/new (or the **Security** tab of
the repository, then **Report a vulnerability**).

Include the affected version or commit, a description of the problem, and steps or a
proof of concept to reproduce it. We aim to acknowledge reports within 5 working days,
and to agree a disclosure date with you once a fix is ready.

## Supported versions

Security fixes are made on the latest release line only.

| Version | Supported |
|---------|-----------|
| 0.9.x   | Yes       |
| < 0.9   | No        |

## Scope

This policy covers the Go module `github.com/lynjsx/lyn-go` (the `lyn` package, `src/*`,
the `lyn` CLI and the embedded browser runtime). Editor plugins are in
[lynjsx/lyn-editors](https://github.com/lynjsx/lyn-editors).
