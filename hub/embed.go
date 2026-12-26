// Package hubassets — встроенная статика hub для cmd/hub: web/ (index.html,
// ui.js, ui.css, study.js, study.css, sw.js, icon.svg, app.webmanifest),
// first.json (первый пост) и brief.md (бриф research). Python-эталон
// hub/server.py читает те же файлы с диска; URL не меняются.
package hubassets

import "embed"

// FS — встроенные web/, first.json и brief.md (пути внутри FS: "web/...",
// "first.json", "brief.md").
//
//go:embed web first.json brief.md
var FS embed.FS
