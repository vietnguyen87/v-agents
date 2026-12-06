# Connectivity guide

hostd never configures networks. It listens on one address you choose; your phone reaches
it through whatever route the operating system already has. Connection profiles in the app
are just saved addresses with a descriptive label.

**Rules that always apply**
- The default is `127.0.0.1` (this computer only).
- A non-loopback address requires `server.allow_remote: true` **and** TLS (or an SSH tunnel).
- `0.0.0.0` and public addresses are refused.
- A VPN is not a substitute for the app token: every request still needs a token.

## Testing a profile
In the app: connection chip → *Test connection*. It checks, in order: host reachable
(`/health`), backend available, authentication (token), WebSocket, and shows the SSH port
and host key fingerprint to verify in your SSH app. Typical results:

| Result | Meaning |
|---|---|
| "no answer in N s" | route missing, VPN not connected, or a firewall/corporate policy drops the port |
| "network error" | wrong address, hostd not listening there, origin not allowed, or untrusted certificate |
| "token rejected" | wrong/revoked token, or locked out after repeated failures |
| WebSocket fails, REST works | a proxy or policy blocks WebSocket upgrades |

When corporate policy blocks the port or host, ask your IT team; do not work around it.

## TLS certificate (needed for LAN / VPN / Tailscale)
Use a certificate your phone trusts — for example one issued by your organisation, a local
CA you install on the phone (e.g. `mkcert`), or Tailscale's `tailscale cert` for MagicDNS
names. Then:
```yaml
server:
  bind_address: 192.168.1.10     # the address of the interface you want
  allow_remote: true
  tls: {cert_file: ~/.personal-ai-workspace/tls/host.crt, key_file: ~/.personal-ai-workspace/tls/host.key}
```
Certificate errors are never bypassed by the app.

## 1. Localhost
Default. Open `http://127.0.0.1:8080` on the computer itself. Profile: *This host* (blank host).

## 2. Home Wi-Fi / LAN
1. Find the computer's LAN address (macOS: System Settings → Wi-Fi → Details).
2. Bind to it with TLS as above, restart hostd.
3. On the phone (same Wi-Fi) open `https://192.168.1.10:8080`, add a profile: type *LAN*,
   host `192.168.1.10`, protocol https, port 8080, paste a phone token.
4. The OS firewall may ask to allow incoming connections for hostd.

## 3. Company network via FortiClient VPN
Scenario: the computer is on the corporate network; the phone connects with FortiClient.
1. Ask IT whether VPN clients may reach your computer's internal address and port. Many
   corporate policies block device-to-device traffic; that is a policy decision, not a bug.
2. Bind hostd to the computer's **internal** address (with TLS) and restart.
3. Connect FortiClient on the phone, then add a profile: type *Corporate VPN (FortiClient)*,
   host = internal IP or internal hostname, https, 8080.
4. Run *Test connection*. A timeout usually means the route or port is not permitted.

The app contains no VPN code and never asks for VPN credentials. Do not install extra VPN
software or tunnels on a managed computer without authorisation. Real FortiClient
connectivity has **not** been tested by the developers; test it in your authorised
environment.

## 4. Tailscale (optional)
**Recommended: `tailscale serve`.** Keep hostd on `127.0.0.1` and let Tailscale publish it on
the tailnet with HTTPS (it obtains and renews the certificate; enable *HTTPS Certificates* in
the tailnet admin DNS page first):
```bash
tailscale serve --bg 8090        # https://<machine>.<tailnet>.ts.net → http://127.0.0.1:8090
tailscale serve status           # must say "(tailnet only)"; never use `tailscale funnel`
```
The serve config is stored under the machine's name at the time: after renaming the machine
in the Tailscale admin, run `tailscale serve reset && tailscale serve --bg 8090` again.
Profile: type *Tailscale*, host = MagicDNS name, https, port blank. Through the proxy every
request reaches hostd from loopback, so failed-login lockout and the audit log show
`127.0.0.1` (a lockout refuses only bad tokens, so the phone's valid token keeps working).
Set `notifications.app_url` to the ts.net address: its host is on the `Host` allow-list,
and other host names get `421`. The agent hook endpoint refuses requests carrying proxy headers
(`X-Forwarded-*`, `Forwarded`, `Tailscale-User-Login`), so hooks stay local. This also avoids
the macOS application firewall, which blocks a self-built hostd that listens on a
non-loopback address (allowing it needs admin rights again after every rebuild).

**Alternative: bind hostd to the Tailscale address.**
1. With Tailscale on both devices, use the computer's Tailscale IP (`100.x.y.z`) or MagicDNS
   name as `bind_address` (100.64.0.0/10 is accepted as private).
2. `tailscale cert <machine>.<tailnet>.ts.net` gives a trusted certificate for the MagicDNS name.
   It needs *HTTPS Certificates* enabled in the tailnet admin (DNS page); the name then appears in
   public Certificate Transparency logs. The macOS App Store build of Tailscale runs its CLI in a
   sandbox and writes files into its own container, so write to stdout and split the output:
   `tailscale cert --cert-file - --key-file - <name>` gives the certificate chain followed by
   the private key (keep the key file mode 600). Certificates last 90 days; rerun and restart
   hostd before they expire.
3. Profile: type *Tailscale*, host = MagicDNS name, https, 8080.
Tailscale is not required for anything else in the app.

## 5. SSH tunnel (keep hostd on localhost)
If SSH to the computer is allowed and port forwarding is permitted by policy:
```bash
ssh -N -L 8080:127.0.0.1:8080 you@computer
```
Then use `http://127.0.0.1:8080` on the device running the tunnel (profile type *SSH tunnel*,
blank host). hostd stays bound to loopback; SSH provides the encryption. Mobile SSH apps with
port forwarding (e.g. Termius, Blink) can do the same on a phone.

## Terminal over SSH
The Terminal tab works through the API. For a full native terminal, use any SSH app with key
authentication and run the attach command shown under *SSH attach*, e.g.
`ssh -t you@host tmux -L personal-ai-workspace attach -t pa-1a2b3c4d`. Verify the host key
fingerprint shown there on first connection. Detach with Ctrl+B then D; the agent keeps running.

## Background limits on phones
Phones suspend background web pages and close their WebSockets. In-app updates arrive only
while the app is open; when you return, it reconnects and fetches everything missed from its
saved cursor.

To be alerted while the app is closed, turn on Web Push (see
[install.md → Phone alerts](install.md#phone-alerts-optional)): hostd sends end-to-end
encrypted alerts through Apple's or Google's push service, which needs only outbound
access from the Mac, not a route from the internet to hostd. A chat webhook (below) is the
fallback, used only when push reached no phone. Either way, acting on an alert still needs
one of the routes above to reach hostd.

## Alerts through a chat webhook (optional)
With Web Push on, this webhook is used only for an alert that reached no phone.
hostd POSTs a small JSON message to one https URL when an agent needs approval or input,
completes or fails. Only the task title, a short text for the kind of event and ids leave the
computer. Commands and paths never do; agent output does only with `include_excerpt` (below).

```json
{"type": "message", "title": "Fix login test", "text": "Needs your approval to use Bash",
 "severity": "warning", "event_type": "agent.permission_requested", "task_id": "…",
 "attachments": [{"contentType": "application/vnd.microsoft.card.adaptive", "content": {…}}]}
```

Two optional settings add to it:
```yaml
notifications:
  app_url: "https://<machine>.<tailnet>.ts.net"  # the web app's address, no path, query or fragment
  include_excerpt: false                          # true adds up to 280 characters of the agent's last reply
```
- `app_url`: every alert gets a flat `url` field and an *Open in app* button for
  `<app_url>/#tab=inbox&task=<task_id>`. The web app opens the Inbox at that task's newest
  item. The link holds ids only. Use the address your phone profile uses (for `tailscale serve`,
  see [Tailscale](#4-tailscale-optional)). `hostd notify-test` links to the Inbox when it is set.
- `include_excerpt` (default `false`): waiting-for-input alerts also carry an `excerpt` field
  and a third text line with the start of the agent's last reply, flattened to one line. Only
  known secret shapes are masked; other content is not filtered. Leave it off unless the
  destination may read the agent's output.

Microsoft Teams (Power Automate / Workflows), verified with `hostd notify-test` on an iPhone:
1. Create a flow with exactly two steps:
   - Trigger *When a Teams webhook request is received*, *Who can trigger the flow*: **Anyone**.
     No JSON schema is needed.
   - Action *Post message in a chat or channel*: *Post as* **Flow bot**, *Post in* **Chat with
     Flow bot**, *Recipient* yourself, *Message* the expression
     `concat(triggerBody()?['title'], ': ', triggerBody()?['text'])`.
   Post as Flow bot: messages you post as yourself do not notify you. If you start from the
   stock "post to a chat when a webhook request is received" template, delete its variable
   and *Attachments is null* switch steps, or every alert arrives twice (text and card).
2. Save the flow; the trigger then shows the *HTTP POST URL*.
3. Copy that URL into `~/.personal-ai-workspace/config.yaml`:
   ```yaml
   notifications:
     webhook_url: "https://…"
   ```
   The URL is a secret (anyone holding it can post to your chat): `chmod 600` the file and
   never paste the URL into chats or tickets.
4. Run `hostd notify-test`, check the phone, then restart hostd; its startup log must say
   `push webhook enabled`.

`notify-test` succeeding means Teams accepted the request: the flow runs afterwards. If the
phone gets nothing, open the flow's run history and look at the failed step.

The flow above posts only `title: text`, so it shows neither the link nor the excerpt. To show
them, change the *Message* expression to

```
concat(triggerBody()?['title'], ': ', triggerBody()?['text'], ' ', coalesce(triggerBody()?['excerpt'], ''), ' ', coalesce(triggerBody()?['url'], ''))
```

(`coalesce` keeps alerts without a link or excerpt working; Teams turns the URL into a tappable
link), then run `hostd notify-test` again to check it.

**Links on iPhone:** a link tapped in Teams opens in Safari or in Teams' in-app browser, not in
the Home Screen web app. That browser has its own storage, so the first time, add the connection
profile and paste a phone token there.

Delivery is retried a few times on network errors, HTTP 429 and 5xx, then dropped (the
Inbox still has the entry). Events from before hostd started are not sent. Check that your
organisation allows this before pointing a work computer at a chat tenant.
