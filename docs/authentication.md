# Authentication

Specter has no login of its own. This page shows how to put viewers behind a login proxy you already trust
and let only your log senders post to `/ingest`. Specter serves two kinds of clients:

| Who | Paths | What to use |
| --- | --- | --- |
| Viewers (browsers, [wall displays](kiosk.md)) | `/`, `/config.json`, `/api/summary`, `/ws`, static files | An authenticating proxy in front of Specter |
| Log senders (Logpush, Vector) | `POST /ingest` | `SPECTER_INGEST_TOKEN`, optionally plus an Access service token |

The map shows your traffic volume, error rates, client locations, networks and endpoint paths.
Treat it as internal.

## Rules that always apply

- Never expose `/ingest` without authentication. Anyone who can post to it can draw fake traffic
  and fill the counters. Set an [ingest token](#the-ingest-token).
- Make the proxy the only way in. Keep the Specter Service internal (the chart default is `ClusterIP`) so
  nobody can skip the proxy. If your cluster enforces NetworkPolicy, allow only the proxy or tunnel pods to reach port 8080.
- Exclude `/ingest` from viewer login. Log senders cannot follow a login redirect. Route `/ingest` around
  the viewer login (a bypass rule, a separate route or a skip rule) and let the bearer token protect it.
- Set `identityHeader` to the header your proxy adds with the user's identity. See
  [Per-viewer caps](#per-viewer-caps-and-identityheader).
- Put public maps behind login. `maxViewers` is one global cap. If anyone on the internet can open the map
  without logging in, strangers can take every viewer slot and lock your team out.
- Keep credentials out of the config ([why](configuration.md#drilldowns)).

## The ingest token

Specter refuses to start without `SPECTER_INGEST_TOKEN` (the log says `SPECTER_INGEST_TOKEN is unset`) unless
you set `SPECTER_ALLOW_OPEN_INGEST=1`, which is meant for local trials only. Generate a token with:

```sh
openssl rand -hex 32
```

Senders send it as `Authorization: Bearer <token>`. Logpush sends it through the destination URL parameter
`header_Authorization=Bearer%20<token>` (see [cloudflare.md](cloudflare.md#option-b-cloudflare-api)), and the
Vector examples read it from their own `SPECTER_INGEST_TOKEN`.

`SPECTER_INGEST_TOKEN` can hold several tokens separated by commas, for example `<logpush token>,<collector token>`.
A request with any one of them is accepted. Give each sender its own token, and you can replace or revoke one
sender's token without touching the others. Spaces around each token are trimmed and empty entries ignored.
Specter compares every token in constant time and never logs a token or which one matched.
Specter refuses to start if the value holds only commas and spaces (`SPECTER_INGEST_TOKEN holds no token`).

With the Helm chart, the token goes in the Secret named by `existingSecret`. The chart refuses to render
without it unless you set `allowOpenIngest: true` (see the
[chart README](../helm/specter/README.md#running-without-an-ingest-token)).

Specter reads the tokens only at start. To rotate a token without any 401:

1. Add the new token after the old one, `<old>,<new>`, in Specter's environment or Secret, and restart Specter.
   With Helm, run the `kubectl rollout restart` command that `helm install` printed (`deploy/specter` for a
   release named `specter`). Both tokens now work.
2. Switch each sender that used the old token to the new one.
3. Once every one of them has switched, remove the old token and restart Specter again. A sender still on it
   gets 401 from then on.

## Option 1: Cloudflare Tunnel and Access (recommended on Cloudflare)

If your traffic is already on Cloudflare, this needs no public ingress at all. `cloudflared` connects
outbound from your cluster, and Cloudflare Access logs viewers in through your identity provider.

Log senders cannot pass an Access login page, so `/ingest` needs its own Access setup:

- Viewers: an Access application on `specter.example.com` that admits your users.
- `/ingest`: a second, more specific Access application on `specter.example.com/ingest` with a Service Auth
  policy that admits only an Access service token. Logpush sends it with
  `header_CF-Access-Client-Id=...&header_CF-Access-Client-Secret=...` in the destination URL.
  Keep `SPECTER_INGEST_TOKEN` as well, so a misconfigured Access policy does not leave `/ingest` open.

[examples/terraform/cloudflare](../examples/terraform/cloudflare/README.md) creates this layout:
`tunnel.enabled`, `viewer_access.enabled`, `ingest_service_token.enabled` and `ingest_token`. When the tunnel,
the viewer app and the service token are all enabled, it also makes `cloudflared` reject requests without a
valid Access token for either app. Pass the `tunnel_token` output to the chart (see [cloudflare.md](cloudflare.md#cloudflare-tunnel)).

Config:

```json
"identityHeader": "Cf-Access-Authenticated-User-Email"
```

Access adds this header for logged-in users. Requests authenticated by a service token or allowed by a bypass
policy carry no email, so Specter falls back to their address ([Viewer limits](configuration.md#viewer-limits)).

## Option 2: oauth2-proxy

[oauth2-proxy](https://oauth2-proxy.github.io/oauth2-proxy/) works with most identity providers. Two common layouts:

- oauth2-proxy as a reverse proxy in front of Specter (`--upstream=http://specter:8080`). With
  `--pass-user-headers` it sends `X-Forwarded-Email`:

  ```json
  "identityHeader": "X-Forwarded-Email"
  ```

  Let Logpush through with `--skip-auth-route='POST=^/ingest$'`.
- Ingress auth subrequest (for example ingress-nginx `auth-url` with oauth2-proxy `--set-xauthrequest`).
  Forward `X-Auth-Request-Email` to Specter with the ingress's auth response headers setting:

  ```json
  "identityHeader": "X-Auth-Request-Email"
  ```

  Serve `/ingest` from a separate Ingress without the auth annotations.

Either way the proxy must pass websocket upgrades for `/ws`.

If Specter is reachable only through this one proxy, you can also set `"trustForwardedFor": true`, so viewers
without the identity header are told apart by address ([Viewer limits](configuration.md#viewer-limits)).

## Option 3: private network only

Keep Specter off the internet: reach it over a VPN or a private overlay such as Tailscale, or only from inside your network.
No login page is needed because only your network can reach it.

- With `tailscale serve` in front of Specter, Tailscale adds the user's login in `Tailscale-User-Login`. Use it as `identityHeader`.
- Logpush needs a public URL. Cloudflare must reach `/ingest` from the internet. Either expose only `/ingest`
  publicly (with `SPECTER_INGEST_TOKEN`) and keep the map private, or use a source that runs inside your network,
  such as Vector posting the [generic format](sources.md) or an OpenTelemetry Collector posting
  [OTLP logs](sources.md#opentelemetry-otlphttp-logs).

## Option 4: Ingress basic auth

Most Ingress controllers can add HTTP basic auth. It is quick, but limited:

- One shared password, or a hand-kept password file. No SSO, no MFA, no per-person revocation.
- Browsers cache the credentials, and the identity is not passed to Specter as a usable header,
  so viewers are told apart only by address ([Viewer limits](configuration.md#viewer-limits)).
- `/ingest` must be excluded (a separate Ingress without basic auth). Logpush cannot send basic auth and
  the bearer token at the same time, because both use the `Authorization` header.

Use it for trials or small teams. Prefer options 1 to 3 for anything long-lived.

## Per-viewer caps and identityHeader

`identityHeader` gives each person their own `perViewer` budget of open map tabs. How Specter tells viewers
apart is in [Viewer limits](configuration.md#viewer-limits).

Specter uses the header only for this cap, never for access control. It trusts the header as sent and logs
`identityHeader is trusted as sent` at startup, so make sure clients cannot reach Specter without passing
through the proxy that sets it.

## Websocket Origin check

`/ws` only accepts a browser connection whose `Origin` header matches the request's `Host`. This blocks other
websites from opening the map with a viewer's credentials. Proxies that pass `Host` through unchanged need nothing.
A proxy that rewrites `Host` (such as the [kiosk proxy](kiosk.md#getting-a-kiosk-through-an-auth-proxy)) must set `Origin` to match it, or `/ws` fails while the page itself loads.
