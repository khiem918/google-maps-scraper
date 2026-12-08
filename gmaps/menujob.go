package gmaps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"uuid"

	"github.com/PuerkitoBio/goquery"
	"github.com/gosom/kit/logging"
	"github.com/gosom/scrapemate"
	"github.com/mxschmitt/playwright-go"

	"github.com/gosom/google-maps-scraper/exiter"
)

const (
	searchResultsTimeout   = 10 * time.Second
	menuPanelTimeout       = 10 * time.Second
	menuPhotoSourceTimeout = 5 * time.Second
	menuPollInterval       = 250 * time.Millisecond

	menuPhotosSourceMetaKey = "menu_photos_source"
)

var errMenuSearchBlocked = errors.New("google search blocked the menu request")

// errMenuDisabled marks a job that skipped Google Search because its breaker
// had already tripped.
var errMenuDisabled = errors.New("menu extraction disabled")

// asyncButtonSelector matches the knowledge-panel async buttons ("Menu",
// "See full menu"…), in the order menuButtonsJS lists them.
const asyncButtonSelector = `[role=button][data-async-ons]`

// menuPhotoSelector matches the menu photos, the first of which
// menuPhotoClickJS clicks.
const menuPhotoSelector = `a[role=listitem] img`

// menuButtonsJS returns the texts of the knowledge-panel async buttons.
const menuButtonsJS = `() => [...document.querySelectorAll('[role=button][data-async-ons]')].map(b => b.innerText || '')`

// menuButtonClickJS clicks the knowledge-panel async button at the given index.
const menuButtonClickJS = `(idx) => {
	const btn = document.querySelectorAll('[role=button][data-async-ons]')[idx];
	if (!btn) return false;
	btn.click();
	return true;
}`

// searchResultsReadyJS reports whether the place knowledge panel of a Google
// Search page has rendered.
const searchResultsReadyJS = `() => !!document.querySelector('[data-feature-id],[role=button][data-async-ons]')`

// menuPanelReadyJS reports whether any part of the menu panel has rendered.
const menuPanelReadyJS = `() => !!document.querySelector('[data-offering-index],[data-menu-item-id],[role=listitem][data-cid],a[role=listitem] img')`

// fullMenuReadyJS reports whether the full menu (items with
// data-menu-item-id, in the panel "See full menu" opens) has rendered.
const fullMenuReadyJS = `() => !!document.querySelector('[data-menu-item-id]')`

// menuPhotoClickJS opens the first menu photo, which navigates to its source page.
const menuPhotoClickJS = `() => {
	const img = document.querySelector('a[role=listitem] img');
	if (!img) return false;
	img.click();
	return true;
}`

type MenuJobOptions func(*MenuJob)

// MenuOutcome is how a MenuJob ended for its place.
type MenuOutcome string

const (
	// MenuFound means menu data was extracted.
	MenuFound MenuOutcome = "found"
	// MenuNotFound means the place's panel was found but it has no menu.
	MenuNotFound MenuOutcome = "no_menu"
	// MenuMismatch means the search showed a different place.
	MenuMismatch MenuOutcome = "mismatch"
	// MenuBlocked means Google Search answered with a captcha.
	MenuBlocked MenuOutcome = "blocked"
	// MenuNoPanel means the results had no knowledge panel (likely rate-limited).
	MenuNoPanel MenuOutcome = "no_panel"
	// MenuFetchFailed means the search page could not be loaded.
	MenuFetchFailed MenuOutcome = "fetch_failed"
	// MenuParseFailed means the search page could not be parsed.
	MenuParseFailed MenuOutcome = "parse_failed"
	// MenuSkipped means the breaker had tripped, so Google was not searched.
	MenuSkipped MenuOutcome = "skipped"
)

// Retryable reports whether searching the place again later may succeed.
func (o MenuOutcome) Retryable() bool {
	switch o {
	case MenuBlocked, MenuNoPanel, MenuFetchFailed, MenuParseFailed, MenuSkipped:
		return true
	case MenuFound, MenuNotFound, MenuMismatch:
		return false
	default:
		return false
	}
}

// MenuJob looks a place up on Google Search and extracts its menu panel
// (menu sections with prices, popular dishes and menu photos) into Entry.
type MenuJob struct {
	scrapemate.Job

	Entry                   *Entry
	ExtractEmail            bool
	UsageInResults          bool
	Breaker                 *MenuBreaker
	ExitMonitor             exiter.Exiter
	WriterManagedCompletion bool
	OnOutcome               func(*Entry, MenuOutcome)
	// Cookies seeds the browser with a real Google session and saves it back.
	Cookies *SearchCookies
	// Pacer spaces searches out across workers.
	Pacer *SearchPacer
	// HumanSearch types the query on the Google home page instead of opening
	// the results URL directly.
	HumanSearch bool
	// DwellMin and DwellMax bound the time spent "reading" the results (with
	// scrolling) before clicking, when HumanSearch is set.
	DwellMin time.Duration
	DwellMax time.Duration
}

// NewMenuJob creates a job that searches Google for the entry and reads its
// menu panel in langCode.
func NewMenuJob(parentID, langCode string, entry *Entry, opts ...MenuJobOptions) *MenuJob {
	const (
		defaultPrio       = scrapemate.PriorityHigh
		defaultMaxRetries = 0
	)

	job := MenuJob{
		Job: scrapemate.Job{
			ID:       uuid.NewV4().String(),
			ParentID: parentID,
			Method:   requestMethodGet,
			URL:      googleSearchURL,
			URLParams: map[string]string{
				"q":                buildMenuSearchQuery(entry),
				languageQueryParam: langCode,
			},
			MaxRetries: defaultMaxRetries,
			Priority:   defaultPrio,
		},
		Entry:          entry,
		UsageInResults: true,
	}

	for _, opt := range opts {
		opt(&job)
	}

	return &job
}

// WithMenuJobEmail chains an email extraction job after the menu job.
func WithMenuJobEmail() MenuJobOptions {
	return func(j *MenuJob) {
		j.ExtractEmail = true
	}
}

// WithMenuJobBreaker shares a breaker that stops menu extraction once Google
// Search keeps blocking requests.
func WithMenuJobBreaker(b *MenuBreaker) MenuJobOptions {
	return func(j *MenuJob) {
		j.Breaker = b
	}
}

func WithMenuJobExitMonitor(exitMonitor exiter.Exiter) MenuJobOptions {
	return func(j *MenuJob) {
		j.ExitMonitor = exitMonitor
	}
}

func WithMenuJobWriterManagedCompletion() MenuJobOptions {
	return func(j *MenuJob) {
		j.WriterManagedCompletion = true
	}
}

// WithMenuJobOutcome calls fn with the job's outcome once it is processed.
func WithMenuJobOutcome(fn func(*Entry, MenuOutcome)) MenuJobOptions {
	return func(j *MenuJob) {
		j.OnOutcome = fn
	}
}

// WithMenuJobCookies shares a Google cookie store (see SearchCookies).
func WithMenuJobCookies(c *SearchCookies) MenuJobOptions {
	return func(j *MenuJob) {
		j.Cookies = c
	}
}

// WithMenuJobPacer shares a pacer that spaces searches out.
func WithMenuJobPacer(p *SearchPacer) MenuJobOptions {
	return func(j *MenuJob) {
		j.Pacer = p
	}
}

// WithMenuJobHumanSearch types the query on the Google home page instead of
// opening the results URL directly.
func WithMenuJobHumanSearch() MenuJobOptions {
	return func(j *MenuJob) {
		j.HumanSearch = true
	}
}

// WithMenuJobDwell makes a human-like search "read" the results for a random
// time in [lo, hi] before opening the menu.
func WithMenuJobDwell(lo, hi time.Duration) MenuJobOptions {
	return func(j *MenuJob) {
		j.DwellMin = lo
		j.DwellMax = hi
	}
}

func (j *MenuJob) UseInResults() bool {
	return j.UsageInResults
}

func (j *MenuJob) ProcessOnFetchError() bool {
	return true
}

// Process attaches the parsed menu to the entry. Menu data is best effort: it
// never returns an error, because scrapemate drops the result of a failed job
// and the place itself must still be written.
func (j *MenuJob) Process(ctx context.Context, resp *scrapemate.Response) (any, []scrapemate.IJob, error) {
	defer func() {
		resp.Document = nil
		resp.Body = nil
		resp.Meta = nil
	}()

	outcome := j.applyMenu(ctx, resp)
	j.Entry.MenuOutcome = string(outcome)

	if j.OnOutcome != nil {
		j.OnOutcome(j.Entry, outcome)
	}

	if j.ExtractEmail && j.Entry.IsWebsiteValidForEmail() {
		opts := []EmailExtractJobOptions{}
		if j.ExitMonitor != nil {
			opts = append(opts, WithEmailJobExitMonitor(j.ExitMonitor))
		}

		if j.WriterManagedCompletion {
			opts = append(opts, WithEmailJobWriterManagedCompletion())
		}

		emailJob := NewEmailJob(j.ID, j.Entry, opts...)

		j.UsageInResults = false

		return nil, []scrapemate.IJob{emailJob}, nil
	}

	if j.ExitMonitor != nil && !j.WriterManagedCompletion {
		j.ExitMonitor.IncrPlacesCompleted(1)
	}

	return j.Entry, nil, nil
}

func (j *MenuJob) applyMenu(ctx context.Context, resp *scrapemate.Response) MenuOutcome {
	logger := scrapemate.GetLoggerFromContext(ctx)

	if errors.Is(resp.Error, errMenuDisabled) {
		return MenuSkipped
	}

	body := string(resp.Body)

	if errors.Is(resp.Error, errMenuSearchBlocked) || isSearchBlocked(resp.URL, body) {
		if j.Breaker.RecordBlocked() {
			logger.Warn("menu extraction disabled: google search blocked repeatedly")
		} else {
			logger.Info("menu: google search blocked", "title", j.Entry.Title)
		}

		return MenuBlocked
	}

	if resp.Error != nil {
		logger.Info("menu: fetch failed", "title", j.Entry.Title, "error", resp.Error)

		return MenuFetchFailed
	}

	if !hasKnowledgePanel(body) {
		if j.Breaker.RecordNoPanel() {
			logger.Warn("menu extraction disabled: google search keeps returning results without a knowledge panel (likely rate-limited)")
		} else {
			logger.Info("menu: no knowledge panel in search results", "title", j.Entry.Title)
		}

		return MenuNoPanel
	}

	j.Breaker.RecordOK()

	if !pageMatchesPlace(body, j.Entry.DataID, j.Entry.Cid) {
		logger.Info("menu: search result does not match place", "title", j.Entry.Title)

		return MenuMismatch
	}

	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(resp.Body))
	if err != nil {
		logger.Info("menu: could not parse search page", "title", j.Entry.Title, "error", err)

		return MenuParseFailed
	}

	menu := parseSearchMenu(doc)
	if menu.IsEmpty() {
		return MenuNotFound
	}

	// The Search panel carries prices, so it supersedes the Maps menu.
	if len(menu.Sections) > 0 {
		j.Entry.MenuItems = menu.Sections
	}

	j.Entry.PopularDishes = menu.PopularDishes
	j.Entry.MenuPhotos = menu.Photos

	if source, ok := resp.Meta[menuPhotosSourceMetaKey].(string); ok {
		j.Entry.MenuPhotos.Source = source
	}

	return MenuFound
}

func (j *MenuJob) BrowserActions(ctx context.Context, page scrapemate.BrowserPage) scrapemate.Response {
	var resp scrapemate.Response

	// Jobs queued before the breaker tripped must not keep hitting Google.
	if !j.Breaker.Allow() {
		resp.Error = errMenuDisabled

		return resp
	}

	// Space searches out; the breaker may trip while waiting.
	if err := j.Pacer.Wait(ctx); err != nil {
		resp.Error = err

		return resp
	}

	if !j.Breaker.Allow() {
		resp.Error = errMenuDisabled

		return resp
	}

	logger := scrapemate.GetLoggerFromContext(ctx)

	restoreUA := overrideSearchUserAgent(page, j.URLParams[languageQueryParam])
	defer restoreUA()

	pwPage, _ := page.Unwrap().(playwright.Page)
	if pwPage != nil && j.Cookies != nil {
		if err := j.Cookies.Apply(pwPage.Context()); err != nil {
			logger.Warn("menu: could not apply cookies", "error", err)
		}

		// Keep what Google set (consent, session, rate-limit state) for later
		// searches and runs, whatever the outcome of this one.
		defer func() {
			if err := j.Cookies.Update(pwPage.Context()); err != nil {
				logger.Warn("menu: could not save cookies", "error", err)
			}
		}()
	}

	// Simulated user: trusted mouse events, irregular typing, reading pauses.
	var human *humanActor
	if j.HumanSearch {
		human = newHumanActor(pwPage)
	}

	if errResp, ok := j.openSearchPage(ctx, page, human, &resp); !ok {
		return errResp
	}

	clickRejectCookiesIfRequired(page)

	// Google Search first serves a JavaScript shell that renders the results
	// (and the knowledge panel) afterwards.
	waitForEval(ctx, page, searchResultsReadyJS, searchResultsTimeout)

	resp.URL = page.URL()
	resp.Meta = map[string]any{}

	if isSearchBlocked(page.URL(), "") {
		resp.URL = page.URL()
		resp.Error = errMenuSearchBlocked

		return resp
	}

	if human != nil {
		human.dwell(ctx, j.DwellMin, j.DwellMax)
	}

	// The panel shows only "menu highlights" until "See full menu" is clicked.
	// That button is on the overview tab or appears once the "Menu" tab opens.
	clicked := expandFullMenu(ctx, page, human)
	if !clicked && clickAsyncButton(ctx, page, human, isMenuButtonLabel) {
		clicked = true

		waitForEval(ctx, page, menuPanelReadyJS, menuPanelTimeout)
		expandFullMenu(ctx, page, human)
	}

	body, err := page.Content()
	if err != nil {
		resp.Error = err

		return resp
	}

	resp.URL = page.URL()
	resp.Body = []byte(body)

	if os.Getenv("GMAPS_DEBUG_DUMP_RAW") == "1" {
		logger.Info("menu: debug page", "url", resp.URL, "clicked", clicked)
		dumpMenuDebug(logger, j.ID, resp.Body)
	}

	if clicked && strings.Contains(body, `role="listitem"`) {
		if source := menuPhotosSource(ctx, page, human); source != "" {
			resp.Meta[menuPhotosSourceMetaKey] = source
		}
	}

	return resp
}

// openSearchPage loads the search results of the job, typing the query on
// the Google home page when HumanSearch is set (falling back to opening the
// results URL directly). It returns false with the response to return when
// the page could not be loaded.
func (j *MenuJob) openSearchPage(ctx context.Context, page scrapemate.BrowserPage, human *humanActor, resp *scrapemate.Response) (scrapemate.Response, bool) {
	logger := scrapemate.GetLoggerFromContext(ctx)

	if human != nil {
		err := typeSearch(ctx, page, human, j.URLParams["q"], j.URLParams[languageQueryParam])
		if err == nil {
			resp.StatusCode = http.StatusOK

			return scrapemate.Response{}, true
		}

		if isSearchBlocked(human.page.URL(), "") {
			// Reported as blocked by the caller.
			resp.StatusCode = http.StatusOK

			return scrapemate.Response{}, true
		}

		logger.Info("menu: typing the search failed, opening the results URL", "error", err)
	}

	before := page.URL()

	pageResponse, err := page.Goto(j.GetFullURL(), scrapemate.WaitUntilDOMContentLoaded)

	switch {
	case err == nil:
		resp.StatusCode = pageResponse.StatusCode
		resp.Headers = pageResponse.Headers
	case isSearchNavigation(before, page.URL(), j.URLParams["q"]):
		// The adapter reads the navigation response body after loading, which
		// fails when Google Search replaces that response right away. The page
		// itself is loaded and is read below with page.Content().
		resp.StatusCode = http.StatusOK
	default:
		resp.Error = err

		return *resp, false
	}

	return scrapemate.Response{}, true
}

// typeSearch searches query like a visitor: from the Google home page (or the
// current Google page), it clicks the search box with the mouse, replaces its
// text by typing the query key by key and presses Enter, then waits for the
// results page.
func typeSearch(ctx context.Context, smPage scrapemate.BrowserPage, human *humanActor, query, langCode string) error {
	const (
		searchBoxQuery  = `textarea[name=q], input[name=q]`
		searchBoxWaitMs = 5000
	)

	page := human.page

	if !onGoogleSearchUI(page.URL()) {
		home := "https://www.google.com/"
		if langCode != "" {
			home += "?hl=" + url.QueryEscape(langCode)
		}

		if _, err := page.Goto(home, playwright.PageGotoOptions{
			WaitUntil: playwright.WaitUntilStateDomcontentloaded,
		}); err != nil && !isGoogleURL(page.URL()) {
			return fmt.Errorf("open google home: %w", err)
		}

		if isSearchBlocked(page.URL(), "") {
			return errMenuSearchBlocked
		}

		clickRejectCookiesIfRequired(smPage)
	}

	box := page.Locator(searchBoxQuery).First()

	if err := box.WaitFor(playwright.LocatorWaitForOptions{Timeout: playwright.Float(searchBoxWaitMs)}); err != nil {
		return fmt.Errorf("find search box: %w", err)
	}

	if err := human.click(ctx, box); err != nil {
		return fmt.Errorf("focus search box: %w", err)
	}

	// Select the previous query, if any, so typing replaces it.
	if err := page.Keyboard().Press("ControlOrMeta+a"); err != nil {
		return fmt.Errorf("select search box text: %w", err)
	}

	if err := human.typeText(ctx, query); err != nil {
		return fmt.Errorf("type query: %w", err)
	}

	if err := human.press(ctx, "Enter"); err != nil {
		return fmt.Errorf("submit query: %w", err)
	}

	deadline := time.Now().Add(searchResultsTimeout)

	for time.Now().Before(deadline) {
		current := page.URL()
		if isSearchBlocked(current, "") {
			return errMenuSearchBlocked
		}

		if u, err := url.Parse(current); err == nil && u.Path == "/search" && u.Query().Get("q") != "" {
			return nil
		}

		if !sleepCtx(ctx, menuPollInterval) {
			return ctx.Err()
		}
	}

	return errors.New("search results did not open")
}

// onGoogleSearchUI reports whether the page is a Google home or results page,
// which both have the search box.
func onGoogleSearchUI(rawURL string) bool {
	if !isGoogleURL(rawURL) {
		return false
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}

	return u.Path == "/" || u.Path == "" || u.Path == "/search" || u.Path == "/webhp"
}

// sleepCtx sleeps for d and reports false when ctx ended first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// expandFullMenu clicks the "See full menu" button, when present, and waits
// for the full menu panel to render its items.
func expandFullMenu(ctx context.Context, page scrapemate.BrowserPage, human *humanActor) bool {
	if !clickAsyncButton(ctx, page, human, isFullMenuButtonLabel) {
		return false
	}

	waitForEval(ctx, page, fullMenuReadyJS, menuPanelTimeout)

	return true
}

// clickAsyncButton clicks the first knowledge-panel async button whose text
// matches: with the simulated mouse when human is set (trusted events),
// otherwise, or if that fails, from JavaScript.
func clickAsyncButton(ctx context.Context, page scrapemate.BrowserPage, human *humanActor, match func(string) bool) bool {
	textsI, err := page.Eval(menuButtonsJS)
	if err != nil {
		return false
	}

	texts, ok := textsI.([]any)
	if !ok {
		return false
	}

	for i, textI := range texts {
		text, _ := textI.(string)
		if !match(text) {
			continue
		}

		if human != nil {
			err := human.click(ctx, human.page.Locator(asyncButtonSelector).Nth(i))
			if err == nil {
				return true
			}

			scrapemate.GetLoggerFromContext(ctx).Info("menu: mouse click failed, clicking from javascript", "button", text, "error", err)
		}

		res, err := page.Eval(menuButtonClickJS, i)
		if err != nil {
			return false
		}

		clicked, _ := res.(bool)

		return clicked
	}

	return false
}

// waitForEval polls the boolean JS expression until it is true or timeout
// ends. Evaluation errors (e.g. while the page navigates) are retried.
func waitForEval(ctx context.Context, page scrapemate.BrowserPage, js string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)

	for time.Now().Before(deadline) {
		if res, err := page.Eval(js); err == nil {
			if ready, _ := res.(bool); ready {
				return
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(menuPollInterval):
		}
	}
}

// menuPhotosSource clicks the first menu photo and returns the non-Google page
// it navigates to, or "" when nothing happens in time.
func menuPhotosSource(ctx context.Context, page scrapemate.BrowserPage, human *humanActor) string {
	before := page.URL()

	if human == nil || human.click(ctx, human.page.Locator(menuPhotoSelector).First()) != nil {
		res, err := page.Eval(menuPhotoClickJS)
		if err != nil {
			return ""
		}

		if clicked, _ := res.(bool); !clicked {
			return ""
		}
	}

	deadline := time.Now().Add(menuPhotoSourceTimeout)

	for time.Now().Before(deadline) {
		if current := page.URL(); current != before {
			if isGoogleURL(current) {
				return ""
			}

			return current
		}

		select {
		case <-ctx.Done():
			return ""
		case <-time.After(menuPollInterval):
		}
	}

	return ""
}

// overrideSearchUserAgent switches the page to a current Chrome user agent,
// with an Accept-Language matching langCode, for the duration of a menu job
// and returns a func restoring the original.
// scrapemate's default user agent is Chrome 91, which Google Search treats as
// outdated: it answers with a reduced results page without the knowledge
// panel (Google Maps still accepts it, so the place scrape is unaffected).
// Any failure leaves the page untouched.
func overrideSearchUserAgent(page scrapemate.BrowserPage, langCode string) func() {
	noop := func() {}

	pwPage, ok := page.Unwrap().(playwright.Page)
	if !ok || pwPage == nil {
		return noop
	}

	originalI, err := pwPage.Evaluate("() => navigator.userAgent")
	if err != nil {
		return noop
	}

	original, _ := originalI.(string)

	version := ""
	if browser := pwPage.Context().Browser(); browser != nil {
		version = browser.Version()
	}

	session, err := pwPage.Context().NewCDPSession(pwPage)
	if err != nil {
		return noop
	}

	if _, err := session.Send("Network.setUserAgentOverride", searchUserAgentOverride(version, langCode)); err != nil {
		_ = session.Detach()

		return noop
	}

	return func() {
		if original != "" {
			_, _ = session.Send("Network.setUserAgentOverride", map[string]any{"userAgent": original})
		}

		_ = session.Detach()
	}
}

// searchUserAgentOverride builds Network.setUserAgentOverride params for a
// desktop Linux Chrome matching browserVersion (e.g. "141.0.7390.37"), with
// consistent client hints and an Accept-Language for langCode. Falls back to
// fallbackChromeVersion.
func searchUserAgentOverride(browserVersion, langCode string) map[string]any {
	const fallbackChromeVersion = "140.0.0.0"

	if browserVersion == "" || !strings.Contains(browserVersion, ".") {
		browserVersion = fallbackChromeVersion
	}

	major, _, _ := strings.Cut(browserVersion, ".")

	brand := func(name, version string) map[string]any {
		return map[string]any{"brand": name, "version": version}
	}

	return map[string]any{
		"userAgent": fmt.Sprintf(
			"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%s.0.0.0 Safari/537.36",
			major,
		),
		"acceptLanguage": searchAcceptLanguage(langCode),
		"platform":       "Linux x86_64",
		"userAgentMetadata": map[string]any{
			"brands": []map[string]any{
				brand("Chromium", major),
				brand("Google Chrome", major),
				brand("Not=A?Brand", "24"),
			},
			"fullVersion":     browserVersion,
			"platform":        "Linux",
			"platformVersion": "",
			"architecture":    "x86",
			"model":           "",
			"mobile":          false,
		},
	}
}

// searchAcceptLanguage returns the Accept-Language header for langCode (the
// hl parameter), with English as the fallback.
func searchAcceptLanguage(langCode string) string {
	const english = "en-US,en;q=0.9"

	lang := strings.TrimSpace(langCode)
	if lang == "" || strings.EqualFold(lang, "en") || strings.EqualFold(lang, "en-US") {
		return english
	}

	return lang + ",en;q=0.8"
}

// isSearchNavigation reports whether the page moved from before to the Google
// Search page of query, or to Google's captcha page. A page that is still on
// before (e.g. the previous job's search, as pages are reused) was not
// loaded for this job.
func isSearchNavigation(before, current, query string) bool {
	if current == before || !isGoogleURL(current) {
		return false
	}

	if isSearchBlocked(current, "") {
		return true
	}

	u, err := url.Parse(current)
	if err != nil {
		return false
	}

	return u.Path == "/search" && u.Query().Get("q") == query
}

// isGoogleURL reports whether rawURL points to a Google host.
func isGoogleURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}

	host := strings.ToLower(u.Hostname())

	return host == "google.com" || strings.HasPrefix(host, "google.") || strings.Contains(host, ".google.")
}

// dumpMenuDebug writes the Google Search page holding the menu panel to
// <dir>/menu-<jobID>.html, so selectors can be fixed quickly when Google
// changes the panel. Callers enable it with GMAPS_DEBUG_DUMP_RAW=1; dir is
// GMAPS_DEBUG_DIR, or /out (the Docker volume) when unset.
func dumpMenuDebug(logger logging.Logger, jobID string, body []byte) {
	dir := os.Getenv("GMAPS_DEBUG_DIR")
	if dir == "" {
		dir = "/out"
	}

	path := filepath.Join(dir, "menu-"+jobID+".html")
	if err := os.WriteFile(path, body, 0o644); err != nil { //nolint:gosec // debug dump meant to be readable on the host
		logger.Warn("menu: failed to write debug dump", "path", path, "error", err)
	}
}
