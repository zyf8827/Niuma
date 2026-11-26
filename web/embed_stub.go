//go:build !embedweb

package web

import "net/http"

// SPAHandler returns nil when built without -tags embedweb (dev mode uses Vite proxy).
func SPAHandler() http.Handler {
	return nil
}
