package runner

import (
	"encoding/csv"
	"io"
	"os"

	"github.com/gosom/scrapemate"
	"github.com/gosom/scrapemate/adapters/writers/csvwriter"
	"github.com/gosom/scrapemate/adapters/writers/jsonwriter"
	"github.com/gosom/scrapemate/scrapemateapp"
)

// OpenInput opens the input file, or returns os.Stdin when path is "stdin".
func OpenInput(path string) (io.Reader, error) {
	if path == "stdin" {
		return os.Stdin, nil
	}

	return os.Open(path)
}

// NewResultWriter returns a JSON lines writer when jsonOutput is set, and a
// CSV writer otherwise.
func NewResultWriter(w io.Writer, jsonOutput bool) scrapemate.ResultWriter {
	if jsonOutput {
		return jsonwriter.NewJSONWriter(w)
	}

	return csvwriter.NewCsvWriter(csv.NewWriter(w))
}

// ScrapemateOptions returns the scrapemate app options for a file based run:
// concurrency, proxies, the browser (or stealth HTTP client in fast mode) and
// page/browser reuse limits.
func ScrapemateOptions(cfg *Config) []func(*scrapemateapp.Config) error {
	opts := []func(*scrapemateapp.Config) error{
		// scrapemateapp.WithCache("leveldb", "cache"),
		scrapemateapp.WithConcurrency(cfg.Concurrency),
		scrapemateapp.WithExitOnInactivity(cfg.ExitOnInactivityDuration),
	}

	if len(cfg.Proxies) > 0 {
		opts = append(opts,
			scrapemateapp.WithProxies(cfg.Proxies),
		)
	}

	if !cfg.FastMode {
		opts = append(opts, scrapemateapp.WithJS(jsOptions(cfg)...))
	} else {
		opts = append(opts, scrapemateapp.WithStealth("firefox"))
	}

	opts = AppendBrowserCapacityOptions(opts, cfg)

	if !cfg.DisablePageReuse {
		opts = append(opts,
			scrapemateapp.WithPageReuseLimit(2),
			scrapemateapp.WithBrowserReuseLimit(200),
		)
	}

	return opts
}

// jsOptions returns the browser options of cfg. Images stay disabled for
// speed, except in a hardened browser where blocked images are one more
// automation signal.
func jsOptions(cfg *Config) []func(*scrapemateapp.JSOptions) {
	var opts []func(*scrapemateapp.JSOptions)

	if cfg.Debug {
		opts = append(opts, scrapemateapp.Headfull())
	}

	if !cfg.HardenedBrowser {
		return append(opts, scrapemateapp.DisableImages())
	}

	opts = append(opts, scrapemateapp.HardenedBrowser())

	if cfg.BrowserChannel != "" {
		opts = append(opts, scrapemateapp.WithBrowserChannel(cfg.BrowserChannel))
	}

	if cfg.BrowserLocale != "" {
		opts = append(opts, scrapemateapp.WithLocale(cfg.BrowserLocale))
	}

	return opts
}

// NewScrapemateApp builds a scrapemate app from ScrapemateOptions that writes
// its results to writers.
func NewScrapemateApp(cfg *Config, writers []scrapemate.ResultWriter) (*scrapemateapp.ScrapemateApp, error) {
	matecfg, err := scrapemateapp.NewConfig(
		writers,
		ScrapemateOptions(cfg)...,
	)
	if err != nil {
		return nil, err
	}

	return scrapemateapp.NewScrapeMateApp(matecfg)
}
