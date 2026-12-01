// Package mobile embeds the phone-first web client (five tabs: Work, Terminal,
// Resources, Chat, Inbox) served by hostd. It talks only to the documented REST
// and WebSocket API, so a native Flutter client can replace it later.
package mobile

import (
	"embed"
	"io/fs"
)

//go:embed web
var files embed.FS

// FS returns the web client's static files.
func FS() fs.FS {
	sub, err := fs.Sub(files, "web")
	if err != nil {
		panic(err)
	}
	return sub
}
