package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

type exitCall struct {
	msg  string
	code int
}

// captureExitCalls swaps the fatal exit for one that records message and code.
func captureExitCalls(t *testing.T) *[]exitCall {
	t.Helper()
	orig := exit
	var calls []exitCall
	exit = func(msg string, code int) { calls = append(calls, exitCall{msg, code}) }
	t.Cleanup(func() { exit = orig })
	return &calls
}

// withCFGListenURI points the config at the given listen address and base URI
// for the duration of the test.
func withCFGListenURI(t *testing.T, listen, uri string) {
	t.Helper()
	l, u := CFG.Listen, CFG.URI
	t.Cleanup(func() { CFG.Listen, CFG.URI = l, u })
	CFG.Listen, CFG.URI = listen, uri
}

func TestHealthcheckFlagSetsMode(t *testing.T) {
	args := os.Args
	t.Cleanup(func() { os.Args = args; healthcheckMode = false })

	os.Args = []string{"skunkyart", "--healthcheck"}
	ExecuteCommandLineArguments()

	if !healthcheckMode {
		t.Error("--healthcheck did not set healthcheckMode")
	}
}

func TestMaybeRunHealthcheckNoopWithoutFlag(t *testing.T) {
	t.Cleanup(func() { healthcheckMode = false })
	healthcheckMode = false
	calls := captureExitCalls(t)

	MaybeRunHealthcheck()

	if len(*calls) != 0 {
		t.Errorf("exit called %d times without --healthcheck, want 0", len(*calls))
	}
}

func TestLoopbackListen(t *testing.T) {
	cases := []struct{ in, want string }{
		{"0.0.0.0:3003", "127.0.0.1:3003"},
		{":3003", "127.0.0.1:3003"},
		{"[::]:3003", "127.0.0.1:3003"},
		{"127.0.0.1:3003", "127.0.0.1:3003"},
		{"10.0.0.5:3003", "10.0.0.5:3003"},
		{"localhost:3003", "localhost:3003"},
	}
	for _, c := range cases {
		if got := loopbackListen(c.in); got != c.want {
			t.Errorf("loopbackListen(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestHealthcheckURL(t *testing.T) {
	withCFGListenURI(t, "0.0.0.0:3003", "/")
	if got, want := healthcheckURL(), "http://127.0.0.1:3003/api/instance"; got != want {
		t.Errorf("healthcheckURL with uri / = %q, want %q", got, want)
	}

	withCFGListenURI(t, "0.0.0.0:3003", "/foo/")
	if got, want := healthcheckURL(), "http://127.0.0.1:3003/foo/api/instance"; got != want {
		t.Errorf("healthcheckURL with uri /foo/ = %q, want %q", got, want)
	}
}

func TestRunHealthcheckExitsZeroOn200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/instance" {
			t.Errorf("healthcheck GET path = %q, want /api/instance", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	withCFGListenURI(t, strings.TrimPrefix(srv.URL, "http://"), "/")
	calls := captureExitCalls(t)

	runHealthcheck()

	if len(*calls) != 1 {
		t.Fatalf("exit called %d times, want 1: %+v", len(*calls), *calls)
	}
	if (*calls)[0].code != 0 {
		t.Errorf("exit code = %d, want 0 (msg %q)", (*calls)[0].code, (*calls)[0].msg)
	}
}

func TestRunHealthcheckExitsOneOnNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	withCFGListenURI(t, strings.TrimPrefix(srv.URL, "http://"), "/")
	calls := captureExitCalls(t)

	runHealthcheck()

	if len(*calls) != 1 || (*calls)[0].code != 1 {
		t.Fatalf("exit calls = %+v, want one with code 1", *calls)
	}
}

func TestRunHealthcheckExitsOneWhenUnreachable(t *testing.T) {
	// Nothing listens on port 1, so the connection is refused immediately.
	withCFGListenURI(t, "127.0.0.1:1", "/")
	calls := captureExitCalls(t)

	runHealthcheck()

	if len(*calls) != 1 || (*calls)[0].code != 1 {
		t.Fatalf("exit calls = %+v, want one with code 1", *calls)
	}
}
