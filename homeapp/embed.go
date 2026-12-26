// Package homeappassets — встроенная статика приложений homeapp (chat и
// orbit-ui): HTML и JS из homeapp/app. cmd/homeapp передаёт FS в
// Config.Web; пути совпадают с тем, что читают internal/homeapp:
// NewChat — "app/chat.html" и "app/client.js",
// NewOrbitUI — "app/orbit.html" и "app/orbit.js".
package homeappassets

import "embed"

//go:embed app/chat.html app/client.js app/orbit.html app/orbit.js
var FS embed.FS
