# Kiosks and TV displays

Kiosk mode, how the page recovers by itself, and how to get a wall display through your login proxy without
anyone typing a password. Open the map in kiosk mode:

```
https://specter.example.com/?kiosk=1#US
```

The **TV view** link at the top of the panel opens this URL in a new tab, on the view you have open.

| Parameter | Effect |
| --- | --- |
| `?kiosk=1` | Large stats strip, worst hot route, clock, screen wake lock, cursor hides when idle |
| `#<view>` | The view to show: `World` or a name from `views` in the config, for example `#US`. Without it, World |
| `?cycle=<seconds>` | Rotate through the views, changing every `<seconds>`. Off by default: the display stays on its `#<view>` |
| `?clock=24` | 24-hour clock |

Join parameters with `&` and keep the view last, for example a display that rotates every minute with a 24-hour clock:

```
https://specter.example.com/?kiosk=1&cycle=60&clock=24#US
```

Check that the display's browser is new enough for the page: see [browser support](../README.md#browser-support).

## How the page recovers

Nobody is there to press reload, so the page looks after itself:

- The websocket reconnects on its own. Sessions end after about an hour and reconnect quietly.
- After a deploy the page reloads onto the new build by itself, also behind a CDN such as Cloudflare that
  strips `ETag` from pages ([when](operations.md#restarts-and-deploys)). It then runs the new build's code
  even if the CDN tells browsers to cache scripts for hours: each file's URL names its build.
- A kiosk that has been disconnected for 5 minutes reloads, and any page reloads after a day open. Both happen
  only while the page is visible, and only once Specter answers again. If your login proxy's session expired,
  the reload goes to its login page and stays there until someone signs in, so a display that runs unattended
  needs one of the [setups below](#getting-a-kiosk-through-an-auth-proxy).
- If the page or its map fails to load or start (a network error, a proxy error, a browser too old for it),
  it reloads once Specter answers, waiting longer after each failure, up to 5 minutes. When the page's own
  code failed, the status line says "could not load the page (...), retrying" meanwhile.
- If the counts stop updating for over a minute while arcs still arrive, the wall shows "counts unavailable,
  retrying" and blanks the counts rather than showing old numbers. If no traffic arrives for a minute, it
  says "no traffic in the last minute" and blanks them too, also right after it loads during an outage.

After Specter restarts, the counts on the wall read `--` for a few minutes
([why](architecture.md#design-decisions)).

## Getting a kiosk through an auth proxy

Ways to let a kiosk through an auth proxy (see [authentication.md](authentication.md)), best first:

1. Service token sent by a local proxy. Create a dedicated credential for the display, for example a
   Cloudflare Access service token used in a Service Auth policy on the viewer app. Run a small reverse proxy on the
   kiosk that adds the headers to every request, including the `/ws` upgrade. The browser opens the local proxy.
   Example with [Caddy](https://caddyserver.com), secrets from the environment:

   ```
   {
   	auto_https off
   	admin off
   }
   http://127.0.0.1:8080 {
   	bind 127.0.0.1
   	reverse_proxy https://specter.example.com {
   		header_up Host specter.example.com
   		header_up Origin https://specter.example.com
   		header_up CF-Access-Client-Id {$SPECTER_CF_ID}
   		header_up CF-Access-Client-Secret {$SPECTER_CF_SECRET}
   	}
   }
   ```

   Then open `http://127.0.0.1:8080/?kiosk=1#US`. Bind to `127.0.0.1` so other devices cannot use the proxy.
   The `Origin` line is required, see [Websocket Origin check](authentication.md#websocket-origin-check).
2. IP-restricted bypass. If the display sits behind a static public IP, add a policy that admits only that IP
   (for Cloudflare Access, a Bypass policy with an IP ranges rule). No secret lives on the device, but anything
   else behind that IP gets in too. A bypass sends no Access token, so it stops working once the tunnel checks
   Access tokens. The [Terraform module](authentication.md#option-1-cloudflare-tunnel-and-access-recommended-on-cloudflare)
   turns that check on when the tunnel, the viewer app and the service token are all enabled.

## Credential hygiene

- One credential per display or site. Never reuse the Logpush credential.
- Add it at the network layer, never in the page URL or page JavaScript.
- Give it an expiry, set a reminder before it expires, and know how to revoke it.
- Optionally narrow a service token policy further with an IP rule, and test that a request from another network fails.

Verify from the kiosk network:

```sh
curl -s -o /dev/null -w '%{http_code}\n' \
  -H "CF-Access-Client-Id: $SPECTER_CF_ID" -H "CF-Access-Client-Secret: $SPECTER_CF_SECRET" \
  https://specter.example.com/healthz
```

Expect `200`. Without the headers, expect a login redirect or `403`.

Service tokens and bypass requests carry no user email, so `identityHeader` cannot tell displays apart, and
displays without an identity share the proxy's `perViewer` budget. Behind a tunnel or proxy that is the only way
in to Specter, set `trustForwardedFor` so each display is keyed by its own address. If Specter is reachable any
other way, see [Viewer limits](configuration.md#viewer-limits) before enabling it.
