# Web Push alerts to the phone: shipped, after a foreground surprise

**Date**: 2026-12-05 (device check 19:00-19:25)
**Severity**: Medium
**Component**: Notification (push sender, alert loop), `/api/v1/push*`, web service worker, profile sheet
**Status**: Resolved, with open items below

## What Happened

Alerts now reach the iPhone Home Screen app as Web Push. Push goes first. The Teams webhook is used for an event only when push reached no device (disabled, no subscription, or every send failed). The sender is Go stdlib only: RFC 8291 aes128gcm and RFC 8292 VAPID. Commits: `c0253ea` (sender, alert loop), `43b6c03` (subscriptions, config, API), `1e4d2b9` (service worker, phone UI), `416e013` (docs), `a59f628` (iOS Send test toast), `d710ab2` (device check docs). The crypto matched the RFC 8291 example byte for byte on the first run.

## The Brutal Truth

The crypto was the easy part. Independent reviews caught six bugs that would have shipped broken; the worst was rated High. Then the device check looked like total failure: Apple returned 2xx and nothing appeared. I started doubting our sender before checking the delivery path. The cause was iOS suppressing notifications while the app is in the foreground. Our research did not flag that, so the install copy was wrong until the device run.

## Technical Details

- VAPID audience: `AllowedEndpoint` accepted `https://web.push.apple.com:443/x` and the audience kept `:443`. Apple answers 403 `BadJwtToken` forever. Phase 1 review, L1.
- Endpoint canonicalisation: the host was overwritten before the port was read. `https://X.push.apple.com:8443/a` became `https://x.push.apple.com/a`, and `https://[::1]:443/a` became `https://::1:1/a`. Status and delete skip the allowlist, so they looked up the wrong row. Phase 2 review.
- Key change: the phone re-posted its old-key subscription forever. Subscribe now requires `application_server_key`; a mismatch returns 409 `key_changed`.
- Profile deletion (phase 3 review, High): deleting the owner profile dropped the token locally but not the host row. The host kept pushing while the sheet said "off", with no Turn off button.
- Slow render: profile A's GET (8 s timeout) finished after the user switched to B and wrote A's state into B's card and into `S.push`.
- Shutdown during fan-out stored a false device error on every in-flight send. Phase 1 review, L3.
- Device, app in foreground: Send test and the 19:10 alert were accepted by Apple (2xx), nothing displayed. A push at 19:17, app closed and phone locked, displayed.
- Verified on the phone: the https app URL is accepted as VAPID subject; `tag` plus `renotify` replaces and still sounds; cold-start tap opens the task; badge = unread Inbox count (user chose not to clear it on open); a revoked token got no push and its row was deleted.

## What We Tried

- Read the host logs and status codes first. All 2xx, which made it look like our bug.
- Sent a push from the host with the app closed and the phone locked. It arrived. That isolated the problem to iOS foreground handling, not payload or VAPID.
- Fix shipped: an iOS-specific Send test toast ("go to the Home Screen") and an install docs note.

## Root Cause Analysis

- Canonicalisation and audience: we accepted URL forms (explicit `:443`, upper-case host, `:8443`) and then used the raw form as a key and as the JWT audience.
- Ownership and async UI: sheet state came from several calls with no request token, so late responses overwrote newer state. Deleting a profile removed a local credential, not the server-side subscription.
- Foreground: a platform behaviour we did not test before writing the install copy.

## Lessons Learned

- Verify delivery end to end before suspecting code: host log, then push service status, then device. A 2xx from Apple means accepted, not displayed.
- Canonicalise untrusted URLs before using them as keys or audiences. Test explicit ports and upper-case hosts.
- Async UI that writes shared state needs a request token or an active-profile check before writing.
- Deleting a local credential is not revoking it on the server.

## Process Notes

- Reviewer plus tester per phase found real issues every time. Keep both.
- Tester reports were partly produced while files were still changing (the phase 2 review noted a tree mid-edit). Rerun on the final state.
- A stray `docs/orca-summary.md` appeared mid-session from outside this work. It is untracked and was left untouched.

## Next Steps

- Not checked: delivery over 4G; Turn off then Teams on the device (unit tests cover it); a real `/sw.js` 404 registration failure.
- A failed worker registration used to leave Turn on hanging silently (phase 3 review). Fixed in `1e4d2b9`: the registration promise is kept and the sheet shows "unsupported" with the error. Checked by forcing the rejection in Chrome; a real HTTP 404 for `/sw.js` was not reproduced.
- Repeat the device checklist after any change to the sender or service worker.
