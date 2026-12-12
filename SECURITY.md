# Security policy

HookRelay is a personal open-source project built to study webhook delivery. It
has not been deployed to production by its author. Read the posture and
limitations below before running it anywhere that matters.

## Supported versions

The latest release is [`v0.1.0`](https://github.com/atomicman57/hookrelay/releases/tag/v0.1.0).
Security fixes land on `main`, and only the latest minor release receives fixes.

## Reporting a vulnerability

Please report vulnerabilities privately; do not open a public issue with details.

- Preferred: GitHub private vulnerability reporting on this repository
  (**Security** tab, then **Report a vulnerability**).
- If that button is not available, open an issue titled "Security contact request"
  with no technical details, and a private channel will be arranged.

Include the affected commit, a description of the impact and steps to reproduce.
This is a spare-time project: expect an acknowledgement within a week and no formal
disclosure timeline. Credit is given in the fix's changelog entry unless you prefer
otherwise.

## Security posture

What the code does today (details in the [README](README.md#security-and-storage-notes)):

- **API authentication:** per-tenant bearer keys, stored and looked up as SHA-256
  hashes. Authentication failures share one response.
- **Tenant isolation:** every API read and mutation is scoped to the caller's tenant;
  foreign resource IDs return 404.
- **Signing secrets:** endpoint secrets are sealed with AES-256-GCM using fresh nonces
  and are returned only once, on creation or rotation.
- **Outbound requests (SSRF):** HTTPS only by default; addresses are filtered at dial
  time (loopback, private, link-local and metadata, CGNAT, multicast, documentation and
  IPv6 transition ranges); redirects are not followed; response snippets are capped
  at 1 KiB.
- **Input limits:** JSON bodies require `Content-Type: application/json`, reject unknown
  fields and are capped at 256 KiB; idempotency keys are bounded printable ASCII.
- **Container:** distroless static image running as `nonroot`; the Kubernetes manifests
  use a read-only root filesystem and drop all capabilities; the kind overlay enforces
  the restricted Pod Security standard.
- **Supply chain:** GitHub Actions pinned to commit SHAs, weekly Dependabot updates,
  Trivy image and configuration scans in CI. The release workflow (run for
  [`v0.1.0`](https://github.com/atomicman57/hookrelay/releases/tag/v0.1.0)) attests build
  provenance and attaches an SPDX SBOM.

## Known limitations

- `RELAY_ALLOW_INSECURE_TARGETS=true` allows plain HTTP **and** private/loopback targets
  together. It exists for the local demo and must stay off elsewhere.
- Sealed secrets are not yet bound to their endpoint or tenant with AES-GCM additional
  data.
- Rate limiting is per API replica and approximate.
- One noisy tenant can delay others (FIFO claiming, no per-tenant fairness).
- The Terraform in `infra/terraform` is validated in CI but has never been applied, so
  its security controls are unproven in a real AWS account.
