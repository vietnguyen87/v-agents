# Security policy

V-Agents lets a phone approve commands and type into terminals on your computer, so security
reports are taken seriously.

## Reporting a vulnerability

Please do not open a public issue. Report it privately through GitHub:
**Security → Report a vulnerability** on this repository
(<https://github.com/vietnguyen87/v-agents/security/advisories/new>).

Include what an attacker needs (network position, a token, local access), the steps to reproduce,
and the impact. You should get a first answer within 7 days.

## Supported versions

Only the latest `main` is supported. There are no release branches yet.

## Scope

The threat model, what is protected and what is out of scope (multi-user access, a compromised
local account) are described in [docs/security.md](docs/security.md). Findings that need one of
the out-of-scope conditions are still welcome as hardening ideas, as normal issues.
