// Package orbitassets содержит встроенную статику Orbit (index.html) для
// cmd/orbit; Python-эталон orbit/app.py отдаёт тот же файл.
package orbitassets

import _ "embed"

// IndexHTML — содержимое orbit/index.html.
//
//go:embed index.html
var IndexHTML []byte
