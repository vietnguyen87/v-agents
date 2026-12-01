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
1. With Tailscale on both devices, use the computer's Tailscale IP (`100.x.y.z`) or MagicDNS
   name as `bind_address` (100.64.0.0/10 is accepted as private).
2. `tailscale cert <machine>.<tailnet>.ts.net` gives a trusted certificate for the MagicDNS name.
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
Phones suspend background web pages and close their WebSockets. Alerts are delivered only
while the app is open; when you return, it reconnects and fetches everything missed from its
saved cursor. No push service (APNs/FCM) is used.
