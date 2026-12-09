// Package icons embeds the application icons.
package icons

import _ "embed"

var (
	//go:embed icon-teal.ico
	Teal []byte

	//go:embed icon-gray.ico
	Gray []byte
)
