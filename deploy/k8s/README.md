# deploy/k8s

Kustomize manifests for HookRelay (blueprint section 9). The only place they
have been deployed is a throwaway [kind](https://kind.sigs.k8s.io/) cluster in
the `kind` CI job (GitHub Actions). They have not run on a managed or
production cluster.

## Layout

```
base/                    namespace-agnostic, no secrets
  kustomization.yaml     relay-config ConfigMap (generated) + resources
  serviceaccount.yaml    relay SA, no API token mounted
  migrate-job.yaml       Job: relay migrate up
  api.yaml               Deployment relay-api (2 replicas) + Service relay-api:8080
  worker.yaml            Deployment relay-worker (2 replicas)
  pdb.yaml               PodDisruptionBudgets, maxUnavailable 1 per role
  networkpolicy.yaml     default deny + DNS, Postgres, :8080 ingress, worker webhook egress
overlays/kind/           local/CI only
  kustomization.yaml     namespace hookrelay, image hookrelay:kind, short timings,
                         dev-only relay-secrets and postgres-credentials
  namespace.yaml         Pod Security Admission: enforce "restricted"
  postgres.yaml          ephemeral Postgres 17 (emptyDir)
  fakereceiver.yaml      cmd/fakereceiver from the same image
  networkpolicy.yaml     allows for Postgres and the fakereceiver
```

The base expects the overlay to set the namespace and image tag, and to provide
a Secret named `relay-secrets` with `RELAY_DATABASE_URL` and `RELAY_SECRETS_KEY`
(base64 of 32 random bytes: `openssl rand -base64 32`). In a real environment
that Secret comes from your secret manager (External Secrets, Sealed Secrets,
etc.), never from a committed file.

## Run it on kind

Requires Docker, [kind](https://kind.sigs.k8s.io/), kubectl, curl and jq.

```sh
make k8s-validate   # render base + overlay into bin/k8s, kubeconform -strict if installed
make kind-test      # create kind cluster "hookrelay-local", build + load the image,
                    # apply the overlay, run scripts/kind-smoke.sh, delete the cluster
```

To keep the cluster around and iterate:

```sh
kind create cluster --name hookrelay-local
make kind-deploy    # rebuild image, kind load, re-create the migrate Job, kubectl apply -k
make kind-smoke     # re-runnable: each run seeds a new tenant and endpoint
kind delete cluster --name hookrelay-local
```

`scripts/kind-smoke.sh` waits for Postgres, the migrate Job and every
Deployment, then through `kubectl port-forward`:

1. checks `/healthz` and `/readyz`;
2. seeds a tenant with a one-off Job built from the `relay-api` pod template
   (`relay seed`; the image has no shell, so `kubectl exec` is not an option);
3. creates an endpoint for `http://fakereceiver.hookrelay.svc.cluster.local:9090/`
   and registers its signing secret with the fakereceiver;
4. publishes one message and checks it was delivered with a valid signature;
5. **pod-kill:** switches the fakereceiver to 6s responses, publishes 40
   messages, waits until both workers have attempts in flight, deletes one worker
   pod with a 1s grace period (SIGKILL before it can release its leases), then
   checks all 41 deliveries succeeded, every message reached the fakereceiver
   with a verified signature, nothing is dead, nothing was rejected, and the
   surviving workers' `relay_lease_recoveries_total` is above zero (the reaper
   recovered the dead pod's expired leases).

On failure it dumps pod status, events, `describe` output and logs. Because it
deletes pods, it refuses to run unless the kubectl context (`KUBE_CONTEXT`, or
the current context) is a `kind-*` context.

The kind overlay shortens timings to keep the test short:
`RELAY_ATTEMPT_TIMEOUT=8s` (lease 16s), `RELAY_REAP_EVERY=1s`,
`RELAY_POLL_INTERVAL=200ms`, `RELAY_CONCURRENCY=4` and a retry schedule
starting `0s,1s,2s,5s`. The base keeps the production defaults.

## Security posture

- All relay pods: `runAsNonRoot`, UID/GID 65532 (distroless `nonroot`),
  `seccompProfile: RuntimeDefault`, `allowPrivilegeEscalation: false`,
  `readOnlyRootFilesystem: true`, all capabilities dropped. relay writes
  nothing to disk, so no `emptyDir` is needed. No service account token is
  mounted.
- The kind namespace enforces the Pod Security Admission `restricted` level, so
  the API server itself rejects pods that break these rules. The dev Postgres
  complies too (UID 999, writable paths on `emptyDir`).
- Requests and limits on every container.
- Image scanning happens in the `docker` CI job (Trivy). The `kind` job also runs
  `trivy config` on the rendered manifests and fails on HIGH/CRITICAL findings.
  Remaining advisories: the base leaves the image tag and namespace to the
  overlay (KSV-0013, KSV-0110),
  the dev Postgres runs as UID 999 rather than above 10000 (KSV-0020/0021), and a
  false positive on the rate-limit ConfigMap keys (KSV-01010).

### NetworkPolicy

The base denies all ingress and egress for pods labelled
`app.kubernetes.io/part-of: hookrelay`, then allows:

| Policy | Allows |
|---|---|
| `hookrelay-allow-dns` | egress to kube-dns (UDP/TCP 53) |
| `relay-allow-postgres-egress` | relay pods to TCP 5432, any destination (the database may be outside the cluster) |
| `relay-allow-http-ingress` | TCP 8080 into api and worker pods from anywhere (ingress controllers, Prometheus) |
| `relay-worker-allow-webhook-egress` | workers to any TCP port on public addresses; RFC 1918, CGNAT, link-local (incl. cloud metadata) and loopback excluded |

The kind overlay adds Postgres ingress from relay pods, and worker to
fakereceiver on TCP 9090 in both policies. Kubelet probes are unaffected:
NetworkPolicy cannot block traffic from a pod's own node.

**Enforcement:** NetworkPolicy only works if the CNI enforces it. kind's default
CNI (kindnet) has enforced it since kind v0.24.0 through
[kube-network-policies](https://github.com/kubernetes-sigs/kube-network-policies).
CI uses kind v0.33.0, so the smoke test runs with these policies in effect. It
proves the allows are sufficient. It does **not** prove the denies: no test
tries a blocked connection. On another cluster, check that your CNI enforces
NetworkPolicy (Calico and Cilium do; some managed defaults do not).

## Probes and shutdown

- `livenessProbe`: `GET /healthz` (process alive).
- `readinessProbe`: `GET /readyz` (database ping succeeds and not draining).
  Both are `httpGet`: the distroless image has no shell or curl.
- No `startupProbe`: startup takes well under a second, and if the database is
  unreachable at start the process exits and Kubernetes restarts it.
- `terminationGracePeriodSeconds: 40` on api and worker. On SIGTERM a worker
  stops claiming, lets in-flight attempts finish for `RELAY_SOFT_STOP` (20s),
  then releases unfinished leases (up to 5s). The api pod has a native
  `preStop: sleep` of 5s so it keeps serving while it is removed from Service
  endpoints, then shuts HTTP down (at most 10s).
- A worker killed harder than that (OOM, node loss, `--grace-period=1`) leaves
  leases behind. Another worker's reaper requeues them once they expire (lease =
  2 × `RELAY_ATTEMPT_TIMEOUT`). The pod-kill step tests exactly this.

## Migrations

`relay-migrate` is a plain Job that runs `relay migrate up`, applied with
everything else. api and worker pods start in parallel: they exit and restart
until Postgres answers, and the engine retries claims until the schema exists.
A Job's pod template is immutable, so a new image or config (the ConfigMap name
carries a content hash) needs the old Job deleted first. `make kind-deploy`
does that. Migrations are idempotent, so re-running them is safe. In a real
pipeline, run migrations as a separate deploy step (or an Argo CD/Helm hook)
before rolling out the Deployments.

## Why no HPA

CPU is a poor scaling signal for an I/O-bound delivery worker: a worker waiting
on slow webhook targets is busy but nearly idle on CPU. The right signal is
queue depth and age (`relay_queue_depth`, `relay_oldest_queued_age_seconds`).
The next step is [KEDA](https://keda.sh/) with a Prometheus scaler on those
metrics for `relay-worker`. Until then, replicas are set by hand.

## Not included

Ingress/Gateway and TLS (cluster-specific), the observability stack (see
`observability/`; workers and api pods expose `/metrics` on :8080), external
secret management, and a production database.
