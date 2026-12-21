// Package ui embeds the Center product SPA built from web/.
package ui

import "embed"

// Dist is the Vite production build (index.html + assets/).
//
//go:embed all:dist
var Dist embed.FS
