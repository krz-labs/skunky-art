package app

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"
)

// healthcheckMode is set by the --healthcheck flag; MaybeRunHealthcheck runs
// the self-check once the config is loaded.
var healthcheckMode bool

// healthcheckTimeout sits just under the Dockerfile's HEALTHCHECK --timeout=5s,
// so the probe reports its own verdict before Docker kills it.
const healthcheckTimeout = 4 * time.Second

// MaybeRunHealthcheck runs the --healthcheck self-check, which exits the
// process, when that flag was given; otherwise it returns and startup
// continues.
func MaybeRunHealthcheck() {
	if healthcheckMode {
		runHealthcheck()
	}
}

// loopbackListen rewrites a wildcard listen address to loopback for the
// self-check: a listener on 0.0.0.0:3003, :3003 or [::]:3003 accepts a
// connection to 127.0.0.1:3003. An explicit host is kept as it is, since that
// is what the listener is bound to.
func loopbackListen(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

// healthcheckURL is this instance's own /api/instance below the configured
// base URI. That endpoint answers from local state only, never from
// DeviantArt, so an upstream block is not a container fault.
func healthcheckURL() string {
	return "http://" + loopbackListen(CFG.Listen) + strings.TrimSuffix(CFG.URI, "/") + "/api/instance"
}

// runHealthcheck GETs the instance's own /api/instance on loopback and exits 0
// on a 200, 1 on anything else. It only ever talks to the local listener.
func runHealthcheck() {
	url := healthcheckURL()
	client := &http.Client{Timeout: healthcheckTimeout}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		exit("healthcheck: "+err.Error(), 1)
		return
	}
	resp, err := client.Do(req) //nolint:gosec // G107: the URL is this instance's own listen address from its config
	if err != nil {
		exit("healthcheck: "+url+" unreachable: "+err.Error(), 1)
		return
	}
	defer func() { try(resp.Body.Close()) }()
	if resp.StatusCode == http.StatusOK {
		exit("healthcheck: "+resp.Status+" from "+url, 0)
		return
	}
	exit("healthcheck: "+url+" answered "+resp.Status, 1)
}
