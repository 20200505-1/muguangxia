package main

import (
	"zhangping/internal/config"
	"zhangping/internal/resolve"
)

// newResolver wires the resolver every playback path uses: the app's WebView
// sniffer, the site's configured parsers and one shared address cache, so the
// same episode never pays for resolution twice in a row.
func (a *app) newResolver(parsers []config.Parser) resolve.Resolver {
	return resolve.Resolver{Sniff: a.sniffPage, Parsers: parsers, Cache: &a.resolvedMedia}
}