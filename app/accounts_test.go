package app

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/krz-labs/devianter"
)

// fakeClient scripts one account: every API call records that it ran and
// returns the scripted error.
type fakeClient struct {
	name    string
	calls   *[]string
	err     devianter.Error
	csrfErr error
	guest   bool // UpdateCSRF got a guest session
	// errAfterCSRF, if set, replaces err once UpdateCSRF has run.
	errAfterCSRF *devianter.Error
}

func (f *fakeClient) record() devianter.Error {
	*f.calls = append(*f.calls, f.name)
	return f.err
}

func (f *fakeClient) UpdateCSRF() error {
	if f.csrfErr == nil && f.errAfterCSRF != nil {
		f.err = *f.errAfterCSRF
	}
	return f.csrfErr
}

func (f *fakeClient) LoggedIn() (bool, bool) { return !f.guest, true }

func (f *fakeClient) GetDeviation(id, user string) (devianter.Post, devianter.Error) {
	return devianter.Post{}, f.record()
}

func (f *fakeClient) GetComments(postid, cursor string, page, typ int) (devianter.Comments, devianter.Error) {
	return devianter.Comments{}, f.record()
}

func (f *fakeClient) GetDailyDeviations(page int) (devianter.DailyDeviations, devianter.Error) {
	return devianter.DailyDeviations{}, f.record()
}

func (f *fakeClient) PerformSearch(query string, page int, scope rune, user ...string) (devianter.Search, devianter.Error, error) {
	return devianter.Search{}, f.record(), nil
}

func (f *fakeClient) Group(name string) devianter.Group { return devianter.Group{Name: name} }

func testPool(calls *[]string, fakes ...*fakeClient) *accountPool {
	p := &accountPool{guest: &fakeClient{name: "guest", calls: calls}}
	for _, f := range fakes {
		p.authed = append(p.authed, f)
	}
	p.failed = make([]bool, len(p.authed))
	return p
}

func TestPoolRotatesThroughAccounts(t *testing.T) {
	var calls []string
	p := testPool(&calls, &fakeClient{name: "A", calls: &calls}, &fakeClient{name: "B", calls: &calls})

	for range 4 {
		poolCall(p, func(c daClient) (int, devianter.Error) { _, e := c.GetDeviation("1", "u"); return 0, e })
	}

	want := []string{"A", "B", "A", "B"}
	if len(calls) != len(want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	}
}

func TestPoolFailsOverOnSessionError(t *testing.T) {
	var calls []string
	a := &fakeClient{name: "A", calls: &calls, err: devianter.Error{Reason: "request_failed", Error: "blocked"}}
	b := &fakeClient{name: "B", calls: &calls}
	p := testPool(&calls, a, b)

	// First call: A is tried, looks banned, B answers. Second call: A is
	// already marked dead, so B serves directly.
	for i := range 2 {
		if _, daErr := poolCall(p, func(c daClient) (int, devianter.Error) { _, e := c.GetDeviation("1", "u"); return 0, e }); daErr.Reason != "" {
			t.Fatalf("call %d: want success, got %v", i, daErr)
		}
	}
	if want := []string{"A", "B", "B"}; len(calls) != 3 || calls[0] != want[0] || calls[1] != want[1] || calls[2] != want[2] {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

// A content error (a deviation that does not exist) is not the account's
// fault: it must come straight back without failing over or marking the
// account dead.
func TestPoolContentErrorDoesNotRotate(t *testing.T) {
	var calls []string
	a := &fakeClient{name: "A", calls: &calls, err: devianter.Error{Reason: "not_found"}}
	b := &fakeClient{name: "B", calls: &calls}
	p := testPool(&calls, a, b)

	_, daErr := poolCall(p, func(c daClient) (int, devianter.Error) { _, e := c.GetDeviation("1", "u"); return 0, e })
	if daErr.Reason != "not_found" {
		t.Fatalf("want the content error back, got %v", daErr)
	}
	if len(calls) != 1 || calls[0] != "A" {
		t.Fatalf("B must not be tried for a content error, calls = %v", calls)
	}
	if p.failed[0] {
		t.Fatal("a content error must not mark the account dead")
	}
}

// When every account is dead the guest session answers, so a banned pool does
// not take the instance down.
func TestPoolFallsBackToGuestWhenAllAccountsDead(t *testing.T) {
	var calls []string
	blocked := devianter.Error{Reason: "request_failed"}
	p := testPool(&calls,
		&fakeClient{name: "A", calls: &calls, err: blocked},
		&fakeClient{name: "B", calls: &calls, err: blocked},
	)

	poolCall(p, func(c daClient) (int, devianter.Error) { _, e := c.GetDeviation("1", "u"); return 0, e })
	if want := []string{"A", "B", "guest"}; len(calls) != 3 || calls[2] != want[2] {
		t.Fatalf("calls = %v, want the guest to answer last", calls)
	}
}

func TestPoolWithoutAccountsUsesGuest(t *testing.T) {
	var calls []string
	p := testPool(&calls)

	poolCall(p, func(c daClient) (int, devianter.Error) { _, e := c.GetDeviation("1", "u"); return 0, e })
	if len(calls) != 1 || calls[0] != "guest" {
		t.Fatalf("calls = %v, want just the guest", calls)
	}
}

// A successful CSRF refresh revives an account; a failed one stays dead. The
// first error is returned but does not stop the other accounts refreshing.
func TestPoolRefreshRevivesWorkingAccounts(t *testing.T) {
	var calls []string
	a := &fakeClient{name: "A", calls: &calls}
	b := &fakeClient{name: "B", calls: &calls, csrfErr: errTest}
	p := testPool(&calls, a, b)
	p.failed[0], p.failed[1] = true, true

	if err := p.refresh(); err != errTest {
		t.Fatalf("want the first refresh error, got %v", err)
	}
	if p.failed[0] {
		t.Error("a successful refresh should mark the account working again")
	}
	if !p.failed[1] {
		t.Error("a failed refresh should leave the account dead")
	}
}

// An account whose cookie DeviantArt serves as a guest stays dead after a
// refresh, so the pool does not answer as a guest while claiming an account.
func TestPoolRefreshKeepsGuestSessionAccountDead(t *testing.T) {
	var calls []string
	p := testPool(&calls, &fakeClient{name: "A", calls: &calls, guest: true})

	if err := p.refresh(); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if !p.failed[0] {
		t.Error("an account that is not logged in must be marked dead")
	}
}

// invalid_request (a rejected cookie or CSRF token) is a session error: after
// one retry on a fresh token fails, the account is marked dead and the guest
// answers, instead of the error reaching every page.
func TestPoolInvalidRequestFallsBackToGuest(t *testing.T) {
	var calls []string
	p := testPool(&calls, &fakeClient{name: "A", calls: &calls, err: devianter.Error{Reason: "invalid_request"}})

	if _, daErr := poolCall(p, func(c daClient) (int, devianter.Error) { _, e := c.GetDeviation("1", "u"); return 0, e }); daErr.Reason != "" {
		t.Fatalf("want the guest's success, got %v", daErr)
	}
	if want := []string{"A", "A", "guest"}; len(calls) != 3 || calls[0] != want[0] || calls[1] != want[1] || calls[2] != want[2] {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	if !p.failed[0] {
		t.Error("the account must be marked dead")
	}
}

// An invalid_request caused by an expired token succeeds on the retry after a
// CSRF refresh, and the account stays in rotation.
func TestPoolInvalidRequestRetriesOnFreshToken(t *testing.T) {
	var calls []string
	ok := devianter.Error{}
	a := &fakeClient{name: "A", calls: &calls, err: devianter.Error{Reason: "invalid_request"}, errAfterCSRF: &ok}
	p := testPool(&calls, a)

	if _, daErr := poolCall(p, func(c daClient) (int, devianter.Error) { _, e := c.GetDeviation("1", "u"); return 0, e }); daErr.Reason != "" {
		t.Fatalf("want success after the retry, got %v", daErr)
	}
	if len(calls) != 2 || calls[1] != "A" || p.failed[0] {
		t.Fatalf("calls = %v, failed = %v; want A retried and kept", calls, p.failed)
	}
}

func TestPoolInvalidRequestSkipsAccountRefreshedAsGuest(t *testing.T) {
	var calls []string
	ok := devianter.Error{}
	a := &fakeClient{
		name: "A", calls: &calls, guest: true,
		err: devianter.Error{Reason: "invalid_request"}, errAfterCSRF: &ok,
	}
	b := &fakeClient{name: "B", calls: &calls}
	p := testPool(&calls, a, b)

	for range 3 {
		_, daErr := poolCall(p, func(c daClient) (int, devianter.Error) {
			_, err := c.GetDeviation("1", "u")
			return 0, err
		})
		if daErr.Reason != "" {
			t.Fatalf("want B to answer successfully, got %v", daErr)
		}
	}
	if want := []string{"A", "B", "B", "B"}; !slices.Equal(calls, want) {
		t.Errorf("calls = %v, want %v", calls, want)
	}
	if !p.failed[0] {
		t.Error("an account refreshed as guest must be marked dead")
	}
}

var errTest = errorString("csrf failed")

type errorString string

func (e errorString) Error() string { return string(e) }

func TestSessionError(t *testing.T) {
	if !sessionError(devianter.Error{Reason: "request_failed"}) {
		t.Error("request_failed is a session error")
	}
	if !sessionError(devianter.Error{Reason: "invalid_request"}) {
		t.Error("invalid_request is a session error")
	}
	if sessionError(devianter.Error{Reason: "not_found"}) || sessionError(devianter.Error{}) {
		t.Error("content errors and success are not session errors")
	}
}

// initAccounts builds one client per non-empty cookie in the config, plus the
// guest fallback.
func TestInitAccounts(t *testing.T) {
	oldCFG, oldAccounts := CFG, accounts
	t.Cleanup(func() { CFG, accounts = oldCFG, oldAccounts })

	CFG.Accounts = []accountConfig{{Cookie: "auth=a"}, {Cookie: "  "}, {Cookie: "auth=b"}}
	initAccounts()

	if len(accounts.authed) != 2 {
		t.Fatalf("want 2 accounts, got %d", len(accounts.authed))
	}
	if accounts.guest == nil {
		t.Fatal("the guest fallback must always be present")
	}
	if len(accounts.failed) != 2 {
		t.Fatalf("failed flags = %v, want one per account", accounts.failed)
	}
}

// The API cache key must separate sessions: the same URL fetched as an account
// and as a guest are different pages, while csrf_token rotation must not
// change the key.
func TestCacheKeySeparatesSessions(t *testing.T) {
	mkreq := func(cookie, rawquery string) *http.Request {
		u := &url.URL{Scheme: "https", Host: "www.deviantart.com", Path: "/_puppy/dabrowse/search/all", RawQuery: rawquery}
		req := &http.Request{URL: u, Header: http.Header{}}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		return req
	}

	guest := cacheKey(mkreq("guestcookie", "q=cats&csrf_token=abc"))
	acct := cacheKey(mkreq("auth=xyz", "q=cats&csrf_token=abc"))
	acctRefreshed := cacheKey(mkreq("auth=xyz", "q=cats&csrf_token=def"))

	if guest == acct {
		t.Error("guest and account responses must not share a cache key")
	}
	if acct != acctRefreshed {
		t.Error("a CSRF token refresh must not change the cache key")
	}
}
