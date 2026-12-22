# Security policy

## Reporting a vulnerability

Please report security problems privately through GitHub's private vulnerability
reporting, and not in a public issue or pull request. On the main page of this repository,
open the Security and quality tab and click Report a vulnerability. The report and the
discussion that follows stay private until an advisory is published.

A report helps most when it gives the commit you tested, the steps to reproduce the
problem and what an attacker could do with it. Examples of security problems in this
project are two live owners for the same endpoint block, or NG control commands that reach
RTPengine without passing the gate in voip-relay.

The maintainer fixes the problem in a draft security advisory and publishes the advisory
when the fix is public.

## Supported versions

DRA VoIP has no release yet. Please report against the main branch. A problem in code that
no release contains yet is fixed by an ordinary pull request instead of a draft security
advisory, and the notes of the next release list it as a security fix.

## Other projects

A problem in RTPengine, Kamailio, pjproject or Kubernetes itself belongs to that project.
Please report it there, following that project's security policy.
