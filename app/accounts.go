package app

import (
	"strings"
	"sync"

	"github.com/krz-labs/devianter"
)

// daClient is the subset of *devianter.Client the pool drives, as an interface
// so tests can script accounts without network access.
type daClient interface {
	UpdateCSRF() error
	GetDeviation(id, user string) (devianter.Post, devianter.Error)
	GetComments(postid, cursor string, page, typ int) (devianter.Comments, devianter.Error)
	GetDailyDeviations(page int) (devianter.DailyDeviations, devianter.Error)
	PerformSearch(query string, page int, scope rune, user ...string) (devianter.Search, devianter.Error, error)
	Group(name string) devianter.Group
}

// accountPool cycles DeviantArt API calls through the configured accounts and
// falls back to a guest session. Accounts exist to reach what a guest cannot —
// unblurred mature media, for an account with mature browsing enabled — so when
// any account is configured the guest session only answers if every account is
// dead. The upstream throttle is shared by all of them: rotating accounts
// spreads load on DeviantArt's auth side, never on the instance's egress IP.
type accountPool struct {
	mu     sync.Mutex
	authed []daClient
	guest  daClient
	failed []bool
	next   int
}

// accounts is the running instance's pool, rebuilt by initAccounts from the
// config. With no accounts configured it holds just the guest session.
var accounts = newAccountPool(nil)

func newAccountPool(cookies []string) *accountPool {
	p := &accountPool{guest: devianter.NewClient()}
	for _, c := range cookies {
		if strings.TrimSpace(c) == "" {
			continue
		}
		p.authed = append(p.authed, devianter.NewClientWithCookie(c))
	}
	p.failed = make([]bool, len(p.authed))
	return p
}

// initAccounts rebuilds the account pool from CFG.Accounts. Called by
// ExecuteConfig after the config file is read.
func initAccounts() {
	cookies := make([]string, 0, len(CFG.Accounts))
	for _, a := range CFG.Accounts {
		cookies = append(cookies, a.Cookie)
	}
	accounts = newAccountPool(cookies)
}

// sessionError reports whether a failed call is the session's fault — a WAF
// block or a dead cookie, both of which devianter surfaces as request_failed —
// rather than the content's (a missing deviation). Only the former rotates
// accounts; a deviation absent for one account is absent for all.
func sessionError(daErr devianter.Error) bool {
	return daErr.Reason == "request_failed"
}

// poolCall runs fn on the next account of p in rotation. A session failure
// marks that account dead and tries the next unfailed one; when every account
// is dead, or none is configured, the guest session answers, so a banned
// account never takes the instance down. It is a function rather than a
// method because go.mod targets Go 1.26, which has no generic methods.
func poolCall[T any](p *accountPool, fn func(daClient) (T, devianter.Error)) (T, devianter.Error) {
	p.mu.Lock()
	n := len(p.authed)
	if n == 0 {
		p.mu.Unlock()
		return fn(p.guest)
	}
	start := p.next
	p.next = (p.next + 1) % n
	p.mu.Unlock()

	for k := range n {
		i := (start + k) % n
		p.mu.Lock()
		dead, c := p.failed[i], p.authed[i]
		p.mu.Unlock()
		if dead {
			continue
		}
		out, daErr := fn(c)
		if daErr.Reason == "" || !sessionError(daErr) {
			return out, daErr
		}
		p.mu.Lock()
		p.failed[i] = true
		p.mu.Unlock()
	}
	return fn(p.guest)
}

// refresh re-scrapes the CSRF token of every account and of the guest session,
// since tokens expire. An account whose refresh succeeds is marked working
// again. It returns the first error, if any; one dead account does not stop the
// others from refreshing.
func (p *accountPool) refresh() error {
	p.mu.Lock()
	authed := append([]daClient(nil), p.authed...)
	guest := p.guest
	p.mu.Unlock()

	var firstErr error
	for i, c := range authed {
		if err := c.UpdateCSRF(); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		p.mu.Lock()
		p.failed[i] = false
		p.mu.Unlock()
	}
	if err := guest.UpdateCSRF(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// RefreshAccountSessions re-establishes the CSRF session of every configured
// account and of the guest fallback. main calls it once before the listener
// opens and then every twelve hours, since DeviantArt's tokens expire.
func RefreshAccountSessions() error { return accounts.refresh() }
