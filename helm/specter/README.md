# specter Helm chart

Deploys Specter: one pod with an in-memory hub behind a Service on port 8080, plus an optional Ingress,
Cloudflare Tunnel connector (with optional HPA or KEDA autoscaling), Grafana alert rules and Grafana
dashboard. Needs Kubernetes 1.30 or newer.

The examples install release `specter` into namespace `specter`, so every object is named `specter`.
Other release names give `<release>-specter` unless the release name already contains "specter";
the install notes print the exact names.

## Install

Every setup starts with the namespace and a Secret holding the ingest token. The chart requires it
(`existingSecret`). The key can hold several tokens separated by commas, one per sender;
[docs/authentication.md](../../docs/authentication.md#the-ingest-token) covers that and rotation.

```sh
kubectl create namespace specter
kubectl -n specter create secret generic specter \
  --from-literal=SPECTER_INGEST_TOKEN="$(openssl rand -hex 32)"
```

`my-values.yaml` holds at least your `config` (see [docs/configuration.md](../../docs/configuration.md)):

```yaml
config:
  apis:
    - name: api
      label: API
      hosts: [api.example.com]
  origin: {lat: 38.9, lon: -77.4, label: us-east-1}
existingSecret: specter
```

Install from the registry with `oci://ghcr.io/linq-team/charts/specter --version <version>` (versions are
listed on the [releases page](https://github.com/linq-team/specter/releases)), or from a checkout with
`./helm/specter`. A released chart runs the image of the same version. Every push to `main` also publishes
a prerelease chart `<next patch>-main.<run>` that runs that commit's `sha-<12>` image. `helm` skips it unless
you pass `--devel` or the exact version.

### Port-forward only

```sh
helm install specter oci://ghcr.io/linq-team/charts/specter --version <version> -n specter -f my-values.yaml
kubectl -n specter port-forward svc/specter 8080
```

Open http://localhost:8080. Log shippers in the cluster post to
`http://specter.specter.svc.cluster.local:8080/ingest`.

### Ingress

The controller must pass websockets on `/ws` and allow long-lived connections. Add to `my-values.yaml`:

```yaml
ingress:
  enabled: true
  className: ""  # your IngressClass (nginx, traefik, alb); blank uses the cluster default
  annotations:  # ingress-nginx only; other controllers have their own timeout setting
    nginx.ingress.kubernetes.io/proxy-read-timeout: "3600"
  hosts:
    - host: specter.example.com
      paths: [{path: /, pathType: Prefix}]
  tls:
    - secretName: specter-tls
      hosts: [specter.example.com]
```

Specter has no login. For a private map, put an authenticating proxy in front and set
`config.identityHeader` to the header it adds. [docs/authentication.md](../../docs/authentication.md) shows
oauth2-proxy and other options.

### Cloudflare Tunnel

Get a tunnel token as described in [docs/cloudflare.md](../../docs/cloudflare.md#cloudflare-tunnel), and
store it in a Secret with key `TUNNEL_TOKEN`:

```sh
kubectl -n specter create secret generic specter-cloudflared --from-literal=TUNNEL_TOKEN=...
helm install specter oci://ghcr.io/linq-team/charts/specter --version <version> -n specter -f my-values.yaml \
  --set cloudflared.enabled=true,cloudflared.existingSecret=specter-cloudflared
```

With the External Secrets Operator, point your own ExternalSecret's target at the `existingSecret` /
`cloudflared.existingSecret` name.

### Install from a local image

```sh
make docker   # builds specter:dev
kind load docker-image specter:dev   # or your cluster's equivalent, e.g. minikube image load
helm install specter ./helm/specter -n specter -f my-values.yaml \
  --set image.repository=specter,image.tag=dev,image.pullPolicy=Never
```

### Running without an ingest token

Rendering fails without `existingSecret`, whatever the Service type or exposure. `allowOpenIngest: true`
removes that requirement and sets `SPECTER_ALLOW_OPEN_INGEST=1`, so anyone who reaches the service can
POST `/ingest`. Use it only for trials or when something else protects `/ingest`.

## Values

[values.yaml](values.yaml) documents every key. [values.schema.json](values.schema.json) rejects unknown keys
and malformed list items, so a typo fails `helm install` instead of rendering. The files in [ci/](ci) are the
combinations CI renders and validates.

## Scaling, scheduling and Karpenter

- **Specter runs one replica, always**, so there is no replicas or autoscaling value for it
  ([why](../../docs/operations.md#scaling)). Rollouts surge a second pod (maxSurge 1, maxUnavailable 0).
  There is no PDB for it, since one would block drains.
- **Karpenter.** `karpenter.doNotDisrupt` (default `true`) adds `karpenter.sh/do-not-disrupt: "true"` to
  the specter pod so consolidation and drift do not restart it, which would disconnect every open map and
  reset the counters. It does nothing on clusters without Karpenter. Point both workloads at a NodePool with
  `nodeSelector` and `tolerations` (`cloudflared.nodeSelector` and `cloudflared.tolerations` for the connector).
- **cloudflared scales.** It is stateless:
  - Set `cloudflared.replicas`, or turn on exactly one of `cloudflared.autoscaling.hpa.enabled` and
    `cloudflared.autoscaling.keda.enabled`. KEDA must be installed, and extra KEDA `triggers` are added to the
    CPU and memory ones.
  - With more than one pod, or autoscaling, the chart adds a PodDisruptionBudget with `maxUnavailable: 1`.
  - When autoscaled, the Deployment omits `replicas` so the autoscaler owns it. The upgrade that turns
    autoscaling on can briefly drop cloudflared to one pod until the autoscaler raises it to `minReplicas`.
- Pods spread over zones and nodes with `ScheduleAnyway`. `cloudflared.topologySpreadConstraints` replaces
  that default. To force one pod per zone, use:

  ```yaml
  cloudflared:
    topologySpreadConstraints:
      - maxSkew: 1
        topologyKey: topology.kubernetes.io/zone
        whenUnsatisfiable: DoNotSchedule
        labelSelector:
          matchLabels:
            app.kubernetes.io/instance: specter   # your release name
            app.kubernetes.io/component: cloudflared
  ```
- Both workloads take `podAnnotations`, `podLabels`, `nodeSelector`, `tolerations`, `affinity` and
  `priorityClassName` (top level for specter, under `cloudflared` for the connector).
- Pods run as UID/GID 65532 under the restricted Pod Security Standard. On OpenShift, whose restricted
  SCC assigns its own UID range, use an SCC that allows 65532 (for example `nonroot-v2`).

## Grafana alerts

`grafanaAlerts.enabled` ships the alert rules as a ConfigMap for the Grafana sidecar. `SpecterIngestStalled`
counts batches of every ingest format, so while another source (generic NDJSON or OTLP) keeps posting, a
stalled Logpush job does not fire it. Set `grafanaAlerts.ingestStalled.format` to `logpush`, `generic` or
`otlp` to watch only that format. Empty, the default, counts them all.

Logs, metrics, the Grafana dashboard and alerts, restarts and troubleshooting are in
[docs/operations.md](../../docs/operations.md).

## Verify a release

Images and charts carry GitHub build provenance attestations:

```sh
gh attestation verify oci://ghcr.io/linq-team/specter:<version> --repo linq-team/specter
helm pull oci://ghcr.io/linq-team/charts/specter --version <version>
gh attestation verify specter-<version>.tgz --repo linq-team/specter
```

## Upgrading

Breaking changes are marked with `!` in the [release notes](https://github.com/linq-team/specter/releases).
Steps that need more than `helm upgrade` appear in the release notes of the version that needs them.
