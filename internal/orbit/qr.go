// qr.go — SVG QR-код подписки (аналог qrcode.image.svg.SvgPathImage из
// orbit/app.py) на матрице github.com/skip2/go-qrcode.
package orbit

import (
	"fmt"
	"strings"

	qrcode "github.com/skip2/go-qrcode"
)

// QRCodeSVG возвращает SVG с QR-кодом content: уровень коррекции M (как
// qrcode.make по умолчанию), тихая зона 4 модуля уже входит в Bitmap, чёрные
// модули рисуются одним path (как SvgPathImage), фон — белый rect.
func QRCodeSVG(content string) (string, error) {
	code, err := qrcode.New(content, qrcode.Medium)
	if err != nil {
		return "", err
	}
	bitmap := code.Bitmap()
	size := len(bitmap)
	var path strings.Builder
	for y, row := range bitmap {
		for x, on := range row {
			if on {
				fmt.Fprintf(&path, "M%d,%dh1v1h-1z", x, y)
			}
		}
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" height="%dmm" width="%dmm" viewBox="0 0 %d %d">`,
		size, size, size, size)
	fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="#ffffff"/>`, size, size)
	fmt.Fprintf(&b, `<path fill="#000000" d="%s"/></svg>`, path.String())
	return b.String(), nil
}
