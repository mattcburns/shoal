# Security Policy

## Supported Versions

Only the latest release on `master` receives security fixes and updates.

| Version | Supported |
| --- | --- |
| Latest release | Yes |
| Older releases | No |

## Reporting a Vulnerability

Do **not** open a public GitHub issue for security vulnerabilities.

Please report vulnerabilities privately via GitHub Security Advisories:
https://github.com/mattcburns/shoal/security/advisories/new

Include as much detail as possible:
- Affected version or commit SHA
- Component (`cmd/shoal`, `cmd/shoal-agent`, Redfish/IPMI/SOL, REST API, live image, etc.)
- Minimal reproduction steps or proof of concept
- Potential impact

### Response Expectations

- **Initial acknowledgment:** within 72 hours
- **Triage & status update:** within 7 days
- **Fix & disclosure:** coordinated privately once a patched release is available

## Verifying Release Artifacts

Release archives and live-image bundles include SHA-256 checksum manifests (`shoal-SHA256SUMS` and `shoal-live-SHA256SUMS`), SPDX SBOMs (`shoal.spdx.json` and `shoal-live.spdx.json`), and Sigstore build provenance attestations.

```bash
sha256sum -c shoal-SHA256SUMS --ignore-missing
sha256sum -c shoal-live-SHA256SUMS --ignore-missing
gh attestation verify shoal_*.tar.gz --owner mattcburns
gh attestation verify shoal-live-amd64.iso --owner mattcburns
gh attestation verify oci://ghcr.io/mattcburns/shoal:<version> --owner mattcburns
```
