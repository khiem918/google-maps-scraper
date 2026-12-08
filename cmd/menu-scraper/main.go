// Command menu-scraper adds the Google Search menu panel (menu sections with
// prices, popular dishes and menu photos) to places from a google-maps-scraper
// JSON results file, so menus can be collected separately from the Maps crawl.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gosom/kit/logging"
	"github.com/gosom/scrapemate"

	"github.com/gosom/google-maps-scraper/exiter"
	"github.com/gosom/google-maps-scraper/gmaps"
	"github.com/gosom/google-maps-scraper/internal/proxyconfig"
	"github.com/gosom/google-maps-scraper/runner"
)

const (
	// menuBlockedThreshold is how many consecutive captcha pages from Google
	// Search stop the run from searching further places.
	menuBlockedThreshold = 3
	// menuNoPanelThreshold is how many consecutive result pages without a
	// knowledge panel (a sign of rate limiting) stop further searches.
	menuNoPanelThreshold = 5
	defaultInactivity    = 3 * time.Minute
	// defaultDelay spaces searches out so a run looks less like a burst.
	defaultDelay = "15s-40s"
	// defaultDwell is how long a search "reads" the results before clicking.
	defaultDwell = "2s-5s"
	// defaultBreakEvery and defaultBreak pause the run like a person
	// stepping away: 2-5 minutes every 10-20 searches.
	defaultBreakEvery = "10-20"
	defaultBreak      = "2m-5m"
	// inactivityMargin is added to the longest pause when raising
	// -exit-on-inactivity, so scrapemate does not stop during a break.
	inactivityMargin = 2 * time.Minute
)

type config struct {
	input            string
	results          string
	failed           string
	json             bool
	lang             string
	concurrency      int
	proxies          string
	proxiesFile      string
	debug            bool
	disablePageReuse bool
	exitOnInactivity time.Duration
	overwrite        bool
	cookies          string
	delay            string
	humanSearch      bool
	dwell            string
	breakEvery       string
	breakDuration    string
	hardened         bool
	browserChannel   string
	locale           string
}

func parseFlags() config {
	var cfg config

	flag.StringVar(&cfg.input, "input", "", "google-maps-scraper JSON results file (one place per line), or stdin")
	flag.StringVar(&cfg.results, "results", "stdout", "path to the results file")
	flag.BoolVar(&cfg.overwrite, "overwrite", false, "replace an existing, non-empty -results file")
	flag.StringVar(&cfg.failed, "failed", "", "path for places to search again, in -input format (default: <results>.failed.json)")
	flag.BoolVar(&cfg.json, "json", false, "write results as JSON lines instead of CSV")
	flag.StringVar(&cfg.lang, "lang", "en", "language code for Google Search (e.g. 'vi')")
	flag.IntVar(&cfg.concurrency, "c", 1, "number of places searched in parallel (keep low to avoid Google captchas)")
	flag.StringVar(&cfg.proxies, "proxies", "", "comma separated list of proxies to use (e.g. 'socks5://host:port,http://user:pass@host:port')")
	flag.StringVar(&cfg.proxiesFile, "proxies-file", "", "file with one proxy URL per line")
	flag.BoolVar(&cfg.debug, "debug", false, "show the browser window")
	flag.BoolVar(&cfg.disablePageReuse, "disable-page-reuse", false, "disable page reuse in playwright")
	flag.DurationVar(&cfg.exitOnInactivity, "exit-on-inactivity", defaultInactivity, "exit after inactivity duration (e.g. '5m')")
	flag.StringVar(&cfg.cookies, "cookies", "", "Google cookies (JSON or cookies.txt) exported from a signed-out browser profile; account cookies are removed; updated after each search")
	flag.StringVar(&cfg.delay, "delay", defaultDelay, "random delay between searches, e.g. '20s-60s', '30s' or '0' for none")
	flag.BoolVar(&cfg.humanSearch, "human-search", true, "act like a person: mouse moves and real clicks, irregular typing on the Google home page, reading pauses")
	flag.StringVar(&cfg.dwell, "dwell", defaultDwell, "time spent reading the results (scrolling) before opening the menu, with -human-search; '0' for none")
	flag.StringVar(&cfg.breakEvery, "break-every", defaultBreakEvery, "take a long break after this many searches, e.g. '10-20'; '0' for no breaks")
	flag.StringVar(&cfg.breakDuration, "break", defaultBreak, "length of the long breaks, e.g. '2m-5m'")
	flag.BoolVar(&cfg.hardened, "hardened", true, "launch the browser without automation-revealing flags (WebGL on, no --disable-web-security…)")
	flag.StringVar(&cfg.browserChannel, "browser-channel", "chromium", "browser build: 'chromium' (full Chromium), 'chrome' (installed Google Chrome) or '' (Playwright headless shell); used with -hardened")
	flag.StringVar(&cfg.locale, "locale", "", "browser locale, e.g. 'vi-VN' (default: derived from -lang)")

	flag.Parse()

	return cfg
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	cfg := parseFlags()

	err := run(ctx, &cfg)

	cancel()

	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg *config) error {
	if cfg.input == "" {
		return errors.New("-input is required")
	}

	if cfg.concurrency < 1 {
		return errors.New("-c must be greater than 0")
	}

	proxies, err := proxyconfig.Resolve(cfg.proxies, cfg.proxiesFile)
	if err != nil {
		return err
	}

	failedPath := cfg.failed
	if failedPath == "" {
		failedPath = defaultFailedPath(cfg.results)
	}

	if failedPath != "" && filepath.Clean(failedPath) == filepath.Clean(cfg.results) {
		return errors.New("-failed must differ from -results")
	}

	if err := checkResultsPath(cfg.results, cfg.input, cfg.overwrite); err != nil {
		return err
	}

	entries, err := loadEntries(cfg.input)
	if err != nil {
		return err
	}

	// Same logger and component as scrapemate, so all lines share one format.
	logger := logging.Get().With("component", "scrapemate")

	jobOpts, err := searchOptions(cfg, logger)
	if err != nil {
		return err
	}

	exitMonitor := exiter.New()
	breaker := gmaps.NewMenuBreaker(menuBlockedThreshold, menuNoPanelThreshold)
	report := newRunReport()

	jobs, skipped := menuJobs(entries, cfg.lang, breaker, exitMonitor, report, jobOpts...)
	if skipped > 0 {
		logger.Warn("menu: places without a title were skipped", "skipped", skipped)
	}

	if len(jobs) == 0 {
		return errors.New("no places with a title in the input")
	}

	out, closeOut, err := openResults(cfg.results)
	if err != nil {
		return err
	}
	defer closeOut()

	app, err := runner.NewScrapemateApp(&runner.Config{
		Concurrency:              cfg.concurrency,
		ExitOnInactivityDuration: cfg.exitOnInactivity,
		Proxies:                  proxies,
		Debug:                    cfg.debug,
		DisablePageReuse:         cfg.disablePageReuse,
		HardenedBrowser:          cfg.hardened,
		BrowserChannel:           cfg.browserChannel,
		BrowserLocale:            browserLocale(cfg.locale, cfg.lang),
	}, []scrapemate.ResultWriter{runner.NewResultWriter(out, cfg.json)})
	if err != nil {
		return err
	}
	defer app.Close()

	logger.Info("menu: searching menus", "places", len(jobs))

	// Each MenuJob reports itself completed, so the run ends after the last one.
	exitMonitor.IncrPlacesFound(len(jobs))

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	exitMonitor.SetCancelFunc(cancel)

	go exitMonitor.Run(ctx)

	err = app.Start(ctx, jobs...)

	// Report even when the run was interrupted, so unreached places can be retried.
	if reportErr := reportRun(logger, report, entries, failedPath); reportErr != nil {
		return errors.Join(err, reportErr)
	}

	return err
}

// searchOptions returns the MenuJob options that make searches look less
// automated: a real Google session (-cookies), pacing (-delay) and typing the
// query (-human-search).
func searchOptions(cfg *config, logger logging.Logger) ([]gmaps.MenuJobOptions, error) {
	var opts []gmaps.MenuJobOptions

	minDelay, maxDelay, err := gmaps.ParseDelayRange(cfg.delay)
	if err != nil {
		return nil, err
	}

	everyMin, everyMax, err := gmaps.ParseCountRange(cfg.breakEvery)
	if err != nil {
		return nil, fmt.Errorf("-break-every: %w", err)
	}

	minBreak, maxBreak, err := gmaps.ParseDelayRange(cfg.breakDuration)
	if err != nil {
		return nil, fmt.Errorf("-break: %w", err)
	}

	if everyMin == 0 {
		maxBreak = 0
	}

	// scrapemate stops after exitOnInactivity without a finished job, which a
	// long pause must not trigger.
	if longest := maxDelay + maxBreak; longest > 0 && cfg.exitOnInactivity > 0 && cfg.exitOnInactivity < longest+inactivityMargin {
		cfg.exitOnInactivity = longest + inactivityMargin
		logger.Info("menu: raised -exit-on-inactivity to cover the pauses", "exit_on_inactivity", cfg.exitOnInactivity.String())
	}

	if pacer := gmaps.NewSearchPacer(minDelay, maxDelay).WithBreaks(everyMin, everyMax, minBreak, maxBreak); pacer != nil {
		opts = append(opts, gmaps.WithMenuJobPacer(pacer))
	}

	if cfg.cookies != "" {
		cookies, dropped, err := gmaps.LoadSearchCookies(cfg.cookies)
		if dropped > 0 {
			logger.Warn("menu: removed google account (sign-in) cookies from the cookie file; export cookies from a signed-out browser profile",
				"file", cfg.cookies, "removed", dropped)
		}

		if err != nil {
			return nil, err
		}

		logger.Info("menu: using google cookies", "file", cfg.cookies, "cookies", cookies.Len())

		opts = append(opts, gmaps.WithMenuJobCookies(cookies))
	}

	if cfg.humanSearch {
		minDwell, maxDwell, err := gmaps.ParseDelayRange(cfg.dwell)
		if err != nil {
			return nil, fmt.Errorf("-dwell: %w", err)
		}

		opts = append(opts, gmaps.WithMenuJobHumanSearch(), gmaps.WithMenuJobDwell(minDwell, maxDwell))
	}

	return opts, nil
}

// browserLocale returns locale, or a full locale for the -lang code
// ("vi" -> "vi-VN"), so navigator.language matches Accept-Language.
func browserLocale(locale, lang string) string {
	if locale != "" {
		return locale
	}

	switch strings.ToLower(lang) {
	case "", "en":
		return "en-US"
	case "vi":
		return "vi-VN"
	default:
		return lang
	}
}

// loadEntries reads the places of a google-maps-scraper JSON results file.
func loadEntries(path string) ([]*gmaps.Entry, error) {
	input, err := runner.OpenInput(path)
	if err != nil {
		return nil, err
	}

	if closer, ok := input.(io.Closer); ok && input != os.Stdin {
		defer closer.Close()
	}

	return readEntries(input)
}

// readEntries decodes consecutive JSON place objects, which is the JSON lines
// format written by google-maps-scraper -json.
func readEntries(r io.Reader) ([]*gmaps.Entry, error) {
	var entries []*gmaps.Entry

	dec := json.NewDecoder(r)

	for {
		var entry gmaps.Entry

		err := dec.Decode(&entry)
		if errors.Is(err, io.EOF) {
			return entries, nil
		}

		if err != nil {
			return nil, fmt.Errorf("place %d: %w (the input must be a -json results file)", len(entries)+1, err)
		}

		entries = append(entries, &entry)
	}
}

// menuJobs creates one MenuJob per entry that has a title to search for,
// recording each job's outcome in report, and returns how many entries were
// skipped.
func menuJobs(entries []*gmaps.Entry, lang string, breaker *gmaps.MenuBreaker, exitMonitor exiter.Exiter, report *runReport, extra ...gmaps.MenuJobOptions) (jobs []scrapemate.IJob, skipped int) {
	jobs = make([]scrapemate.IJob, 0, len(entries))

	for _, entry := range entries {
		if entry.Title == "" {
			skipped++

			continue
		}

		opts := append([]gmaps.MenuJobOptions{
			gmaps.WithMenuJobBreaker(breaker),
			gmaps.WithMenuJobExitMonitor(exitMonitor),
			gmaps.WithMenuJobOutcome(report.record),
		}, extra...)

		jobs = append(jobs, gmaps.NewMenuJob("", lang, entry, opts...))
	}

	return jobs, skipped
}

// checkResultsPath refuses results paths whose truncation loses data: the
// input itself (lost if the run stops early) and, unless overwrite is set, an
// existing non-empty file such as the results of an earlier run.
func checkResultsPath(results, input string, overwrite bool) error {
	if results == "stdout" {
		return nil
	}

	if filepath.Clean(results) == filepath.Clean(input) {
		return errors.New("-results must differ from -input")
	}

	if overwrite {
		return nil
	}

	info, err := os.Stat(results)

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("check results file: %w", err)
	case info.Size() > 0:
		return fmt.Errorf("results file %s already exists: choose another -results or pass -overwrite", results)
	default:
		return nil
	}
}

func openResults(path string) (io.Writer, func(), error) {
	if path == "stdout" {
		return os.Stdout, func() {}, nil
	}

	f, err := os.Create(path)
	if err != nil {
		return nil, nil, err
	}

	return f, func() { _ = f.Close() }, nil
}
