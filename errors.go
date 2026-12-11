package main

import (
	"net/http"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/toolbelt/v3/httpapi"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// codeSpecs are the codes this app answers that no library lists;
// httpservertest.CheckCodeSpecs holds them to the source.
var codeSpecs = map[errcode.Code]errcode.Spec{
	"non_canonical_path": {Status: http.StatusBadRequest, Remediation: "Send the route path exactly as documented, without empty, dot or dot-dot segments.", NoEffect: true},
	"not_ready":          {Status: http.StatusServiceUnavailable, Remediation: "Wait for the Retry-After delay while the container finishes starting, then try again.", NoEffect: true},
	"upload_too_large":   {Status: http.StatusRequestEntityTooLarge, Remediation: "Paste a smaller image.", NoEffect: true},
	"upload_timeout":     {Status: http.StatusRequestTimeout, Remediation: "Paste the image again on a faster connection.", NoEffect: true},
	"invalid_filename":   {Status: http.StatusBadRequest, Remediation: "Name each file pasted-<UTC timestamp>.png, .jpg or .webp, as the page does when you paste.", NoEffect: true},
	"invalid_upload":     {Status: http.StatusBadRequest, Remediation: "Send a multipart body of 1 to 25 files in the files field.", NoEffect: true},
	"upload_failed":      {Status: http.StatusInternalServerError, Remediation: "Paste the image again; if it fails again, the server log names the cause."},
}

// catalog is every code the listener answers, the tools API's and the engine's
// session routes' included, with its status and remediation. The entries for
// four of httpserver's codes restate the built-in status and flags NewCatalog
// holds them to, with this app's words. Its codes are program data, so a
// refusal is a bug in this file and stops the process at start.
var catalog = func() *httpwire.Catalog {
	app := httpwire.PlainSpecs(codeSpecs)
	app["host_not_allowed"] = httpwire.Spec{Status: http.StatusForbidden, Remediation: "Add the host name you browse to to ALLOWED_HOSTS, or browse to one it lists."}
	app["cross_origin_refused"] = httpwire.Spec{Status: http.StatusForbidden, Remediation: "Send the request from the web page itself. Over plain HTTP to a LAN address or name, add that address or name to ALLOWED_HOSTS; HTTPS and localhost need nothing. A script sends the header Sec-Fetch-Site: same-origin.", NoEffect: true, PreLookup: true}
	app["rate_limited"] = httpwire.Spec{Status: http.StatusTooManyRequests, Remediation: "Wait for the Retry-After delay, then open the tab again.", NoEffect: true, PreLookup: true}
	app["loopback_only"] = httpwire.Spec{Status: http.StatusForbidden, Remediation: "Call this API from inside the container, on its loopback address."}
	c, err := httpwire.NewCatalog(toolsSpecs(), httpwire.PlainSpecs(terminal.CodeSpecs()), app)
	if err != nil {
		panic(err)
	}
	return c
}()

// toolsSpecs is the tools API's code set: each code's words and NoEffect from
// httpapi.CodeSpecs, its status and Retry-After delay from the httpapi.Routes table,
// so a retryable 503 such as tool_queue_full carries retry_after_ms.
func toolsSpecs() map[errcode.Code]httpwire.Spec {
	out := httpwire.PlainSpecs(httpapi.CodeSpecs())
	routes := httpapi.Routes()
	for i := range routes {
		for _, c := range routes[i].Codes {
			code := errcode.Code(c.Code)
			if s, ok := out[code]; ok {
				s.Status, s.RetryAfter = c.Status, c.RetryAfter
				out[code] = s
			}
		}
	}
	return out
}

// errorResponder writes every refusal the app's own layers and the tools API
// answer, at the catalog's status and with its remediation.
var errorResponder = httpserver.ErrorResponder(catalog.Responder())
