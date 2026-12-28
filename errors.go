package main

import (
	"maps"
	"net/http"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/toolbelt/v3/httpapi"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// codeSpecs are the codes this app answers that no library lists;
// httpservertest.CheckCodeSpecs holds them to the source.
var codeSpecs = map[errcode.Code]errcode.Spec{
	"not_ready":        {Status: http.StatusServiceUnavailable, Remediation: "Wait for the Retry-After delay while the container finishes starting, then try again.", NoEffect: true},
	"upload_too_large": {Status: http.StatusRequestEntityTooLarge, Remediation: "Paste a smaller image.", NoEffect: true},
	"upload_timeout":   {Status: http.StatusRequestTimeout, Remediation: "Paste the image again on a faster connection.", NoEffect: true},
	"invalid_filename": {Status: http.StatusBadRequest, Remediation: "Name each file pasted-<UTC timestamp>.png, .jpg or .webp, as the page does when you paste.", NoEffect: true},
	"invalid_upload":   {Status: http.StatusBadRequest, Remediation: "Send a multipart body of 1 to 25 files in the files field.", NoEffect: true},
	"upload_failed":    {Status: http.StatusInternalServerError, Remediation: "Paste the image again; if it fails again, the server log names the cause."},
}

// catalog is every code the listener answers, the tools API's and the engine's
// session routes' included, with its status and remediation. host_not_allowed
// takes the sentence the ALLOWED_HOSTS policy words, and the entries for three
// more of httpserver's codes restate the built-in status and flags NewCatalog
// holds them to, with this app's words. Its codes are program data, so a
// refusal is a bug in this file and stops the process at start.
var catalog = func() *httpwire.Catalog {
	app := httpwire.PlainSpecs(codeSpecs)
	maps.Copy(app, httpwire.PlainSpecs(httpserver.HostRefusalSpecs("ALLOWED_HOSTS")))
	app[httpwire.CodeCrossOriginRefused] = httpwire.Spec{Status: http.StatusForbidden, Remediation: "Send the request from the web page itself, opened at a host name or IP that ALLOWED_HOSTS lists, localhost included. A script sends the header Sec-Fetch-Site: same-origin.", NoEffect: true, PreLookup: true}
	app[httpwire.CodeRateLimited] = httpwire.Spec{Status: http.StatusTooManyRequests, Remediation: "Wait for the Retry-After delay, then open the tab again.", NoEffect: true, PreLookup: true}
	app[httpwire.CodeLoopbackOnly] = httpwire.Spec{Status: http.StatusForbidden, Remediation: "Call this API from inside the container, on its loopback address.", NoEffect: true, PreLookup: true}
	c, err := httpwire.NewCatalog(toolsSpecs(), sessionSpecs(), app)
	if err != nil {
		panic(err)
	}
	return c
}()

// sessionSpecs is the session routes' code set. The engine states the wait of its 429
// with each answer and cannot name one in the set, where a catalog asks for it.
func sessionSpecs() map[errcode.Code]httpwire.Spec {
	out := httpwire.PlainSpecs(terminal.CodeSpecs())
	limited := out["session_rate_limited"]
	limited.RetryAfter = time.Second
	out["session_rate_limited"] = limited
	return out
}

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

// errorResponder answers through catalog alone: the listener serves no
// httpwire API, so its refusals carry no Wire-Version.
var errorResponder = httpwire.ListenerResponder(catalog)
