# Security Policy

slopack is designed to handle project secrets, archive encryption keys, and access to the local Docker daemon. Treat a vulnerability report as sensitive.

## Reporting

Report vulnerabilities through [GitHub private vulnerability reporting](https://github.com/getslopack/slopack/security/advisories/new).

Do not open a public issue. Do not include live secrets, archive keys, or production data in the report.

## Response

We aim to acknowledge a report within 3 business days and to send a status update within 7 days of acknowledgement. A fix or mitigation is released as soon as practical. Disclosure is coordinated with the reporter.

## Scope

In scope: archive parsing and encryption, secret handling, command execution, Docker access, path handling on extract, and CI that could leak credentials.

The snapshot, verify, and restore commands are not implemented yet. Feedback about planned behavior in the specification is a product issue, unless the bootstrap tree itself is affected.
