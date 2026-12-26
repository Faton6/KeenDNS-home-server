// Package homeappassets — встроенная статика приложений homeapp (chat и
// orbit-ui): HTML и JS из homeapp/web. cmd/homeapp передаёт FS в
// Config.Web; пути совпадают с тем, что читают internal/homeapp:
// NewChat — "web/chat.html" и "web/client.js",
// NewOrbitUI — "web/orbit.html" и "web/orbit.js".
package homeappassets

import "embed"

//go:embed web/chat.html web/client.js web/orbit.html web/orbit.js
var FS embed.FS
