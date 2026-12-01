# Mobile client

`web/` is the phone-first client (HTML/CSS/JS, no build step, no third-party code) that
hostd embeds and serves at `/`. Add it to your phone's home screen for an app-like window.

A Flutter client was requested but could not be built on the development machine (no
Flutter SDK). It can be added here later against the same REST/WebSocket API
(see `../../docs/api.md`); it should store tokens with platform secure storage and use a
native SSH library for the Terminal tab.
