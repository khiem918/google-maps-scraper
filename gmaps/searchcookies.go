package gmaps

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// cookieFileFormat is the format a cookie file was read in, and is written back in.
type cookieFileFormat int

const (
	cookieFormatJSON cookieFileFormat = iota
	cookieFormatNetscape
)

// netscapeHTTPOnlyPrefix marks HttpOnly cookies in Netscape cookie files.
const netscapeHTTPOnlyPrefix = "#HttpOnly_"

// cookieFilePerm keeps cookie files private: they hold a Google session.
const cookieFilePerm = 0o600

// SearchCookies is a Google cookie store shared by menu jobs. It seeds every
// browser context with cookies exported from a real browser, so Google Search
// sees an established visitor instead of a blank profile, and saves back the
// cookies Google sets so the session carries over to the next run.
// A nil *SearchCookies does nothing.
type SearchCookies struct {
	mu      sync.Mutex
	path    string
	format  cookieFileFormat
	cookies map[string]jsonCookie
}

// jsonCookie is a cookie in the JSON formats of Playwright (storage state),
// Cookie-Editor and EditThisCookie.
type jsonCookie struct {
	Name           string   `json:"name"`
	Value          string   `json:"value"`
	Domain         string   `json:"domain"`
	Path           string   `json:"path"`
	Expires        *float64 `json:"expires,omitempty"`
	ExpirationDate *float64 `json:"expirationDate,omitempty"`
	HTTPOnly       bool     `json:"httpOnly"`
	Secure         bool     `json:"secure"`
	SameSite       string   `json:"sameSite,omitempty"`
}

func (c jsonCookie) key() string {
	return c.Name + "|" + c.Domain + "|" + c.Path
}

// expiry returns the Unix expiry time, or 0 for a session cookie.
func (c jsonCookie) expiry() float64 {
	for _, v := range []*float64{c.Expires, c.ExpirationDate} {
		if v != nil && *v > 0 {
			return *v
		}
	}

	return 0
}

func (c jsonCookie) expired(now time.Time) bool {
	exp := c.expiry()

	return exp > 0 && exp < float64(now.Unix())
}

// LoadSearchCookies reads the Google cookies of a JSON or Netscape
// (cookies.txt) cookie file. Cookies of other sites and Google account
// cookies are ignored; dropped reports how many account cookies were found.
func LoadSearchCookies(path string) (store *SearchCookies, dropped int, err error) {
	store, dropped, err = loadSearchCookies(path)
	if err != nil {
		return nil, dropped, err
	}

	if dropped > 0 {
		// Rewrite the file at once, so the account session does not stay on disk.
		store.mu.Lock()
		err = store.saveLocked()
		store.mu.Unlock()

		if err != nil {
			return nil, dropped, err
		}
	}

	return store, dropped, nil
}

func loadSearchCookies(path string) (*SearchCookies, int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, fmt.Errorf("read cookies: %w", err)
	}

	store := &SearchCookies{path: path, cookies: map[string]jsonCookie{}}

	var list []jsonCookie

	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && (trimmed[0] == '[' || trimmed[0] == '{') {
		store.format = cookieFormatJSON
		list, err = parseJSONCookies(trimmed)
	} else {
		store.format = cookieFormatNetscape
		list, err = parseNetscapeCookies(raw)
	}

	if err != nil {
		return nil, 0, fmt.Errorf("parse cookies %s: %w", path, err)
	}

	dropped := 0

	for _, c := range list {
		switch {
		case !isGoogleCookieDomain(c.Domain):
		case isAccountCookie(c.Name, c.Domain):
			dropped++
		default:
			store.cookies[c.key()] = c
		}
	}

	if len(store.cookies) == 0 {
		return nil, dropped, fmt.Errorf("no usable google.com cookies in %s (account cookies are never used)", path)
	}

	return store, dropped, nil
}

func parseJSONCookies(raw []byte) ([]jsonCookie, error) {
	if raw[0] == '{' {
		var state struct {
			Cookies []jsonCookie `json:"cookies"`
		}

		if err := json.Unmarshal(raw, &state); err != nil {
			return nil, err
		}

		return state.Cookies, nil
	}

	var list []jsonCookie

	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}

	return list, nil
}

// parseNetscapeCookies reads "domain flag path secure expiry name value" lines.
func parseNetscapeCookies(raw []byte) ([]jsonCookie, error) {
	const (
		netscapeFields = 7
		maxLine        = 1 << 20
	)

	var list []jsonCookie

	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), maxLine)

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")

		httpOnly := strings.HasPrefix(line, netscapeHTTPOnlyPrefix)
		if httpOnly {
			line = strings.TrimPrefix(line, netscapeHTTPOnlyPrefix)
		}

		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}

		fields := strings.Split(line, "\t")
		if len(fields) < netscapeFields {
			return nil, fmt.Errorf("invalid cookie line %q", line)
		}

		exp, err := strconv.ParseFloat(fields[4], 64)
		if err != nil {
			return nil, fmt.Errorf("invalid cookie expiry %q", fields[4])
		}

		c := jsonCookie{
			Domain:   fields[0],
			Path:     fields[2],
			Secure:   strings.EqualFold(fields[3], "TRUE"),
			Name:     fields[5],
			Value:    strings.Join(fields[6:], "\t"),
			HTTPOnly: httpOnly,
		}

		if exp > 0 {
			c.Expires = &exp
		}

		list = append(list, c)
	}

	return list, scanner.Err()
}

// accountCookieNames are Google sign-in cookies whose names do not contain
// "SID" (see isAccountCookie).
var accountCookieNames = map[string]bool{
	"__Host-GAPS":     true,
	"ACCOUNT_CHOOSER": true,
	"LOGIN_INFO":      true,
}

// isAccountCookie reports whether a cookie belongs to a signed-in Google
// account session (SID, HSID, SSID, APISID, SAPISID, LSID, SIDCC,
// __Secure-1PSID, __Secure-3PSIDTS…, or any accounts.google.com cookie).
// Those are never used: automated searches would be tied to the account and
// a session reused from another browser can get the account locked.
func isAccountCookie(name, domain string) bool {
	host := strings.ToLower(strings.TrimPrefix(domain, "."))

	return strings.Contains(name, "SID") || accountCookieNames[name] || host == "accounts.google.com"
}

// isGoogleCookieDomain reports whether a cookie domain belongs to Google
// (google.com, .google.com.vn, www.google.de…).
func isGoogleCookieDomain(domain string) bool {
	host := strings.ToLower(strings.TrimPrefix(domain, "."))

	return host == "google.com" || strings.HasPrefix(host, "google.") || strings.Contains(host, ".google.")
}

// Len returns the number of stored cookies.
func (s *SearchCookies) Len() int {
	if s == nil {
		return 0
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.cookies)
}

// Apply adds the stored, unexpired cookies to a browser context.
func (s *SearchCookies) Apply(bctx playwright.BrowserContext) error {
	if s == nil || bctx == nil {
		return nil
	}

	s.mu.Lock()
	cookies := s.playwrightCookies(time.Now())
	s.mu.Unlock()

	if len(cookies) == 0 {
		return nil
	}

	return bctx.AddCookies(cookies)
}

func (s *SearchCookies) playwrightCookies(now time.Time) []playwright.OptionalCookie {
	out := make([]playwright.OptionalCookie, 0, len(s.cookies))

	for _, c := range s.sorted() {
		if c.expired(now) || c.Name == "" {
			continue
		}

		path := c.Path
		if path == "" {
			path = "/"
		}

		oc := playwright.OptionalCookie{
			Name:     c.Name,
			Value:    c.Value,
			Domain:   playwright.String(c.Domain),
			Path:     playwright.String(path),
			HttpOnly: playwright.Bool(c.HTTPOnly),
			Secure:   playwright.Bool(c.Secure),
		}

		if exp := c.expiry(); exp > 0 {
			oc.Expires = playwright.Float(exp)
		}

		if ss := sameSiteAttribute(c.SameSite); ss != nil {
			oc.SameSite = ss
		}

		out = append(out, oc)
	}

	return out
}

// sameSiteAttribute maps the sameSite values of the supported formats
// ("Lax", "no_restriction", "unspecified"…) to Playwright's, or nil.
func sameSiteAttribute(v string) *playwright.SameSiteAttribute {
	switch strings.ToLower(v) {
	case "strict":
		return playwright.SameSiteAttributeStrict
	case "lax":
		return playwright.SameSiteAttributeLax
	case "none", "no_restriction":
		return playwright.SameSiteAttributeNone
	default:
		return nil
	}
}

// Update stores the Google cookies of a browser context, replacing the stored
// ones, and saves them to the cookie file.
func (s *SearchCookies) Update(bctx playwright.BrowserContext) error {
	if s == nil || bctx == nil {
		return nil
	}

	cookies, err := bctx.Cookies()
	if err != nil {
		return err
	}

	fresh := map[string]jsonCookie{}

	for _, c := range cookies {
		if !isGoogleCookieDomain(c.Domain) || isAccountCookie(c.Name, c.Domain) {
			continue
		}

		jc := jsonCookie{
			Name:     c.Name,
			Value:    c.Value,
			Domain:   c.Domain,
			Path:     c.Path,
			HTTPOnly: c.HttpOnly,
			Secure:   c.Secure,
		}

		if c.Expires > 0 {
			exp := c.Expires
			jc.Expires = &exp
		}

		if c.SameSite != nil {
			jc.SameSite = string(*c.SameSite)
		}

		fresh[jc.key()] = jc
	}

	// A context that lost its cookies (e.g. recreated) must not wipe the store.
	if len(fresh) == 0 {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.cookies = fresh

	return s.saveLocked()
}

func (s *SearchCookies) sorted() []jsonCookie {
	list := make([]jsonCookie, 0, len(s.cookies))
	for _, c := range s.cookies {
		list = append(list, c)
	}

	sort.Slice(list, func(i, j int) bool { return list[i].key() < list[j].key() })

	return list
}

// saveLocked writes the cookies atomically (temp file + rename), in the
// format the file was read in.
func (s *SearchCookies) saveLocked() error {
	var buf bytes.Buffer

	switch s.format {
	case cookieFormatNetscape:
		writeNetscapeCookies(&buf, s.sorted())
	case cookieFormatJSON:
		enc := json.NewEncoder(&buf)
		enc.SetIndent("", "  ")

		if err := enc.Encode(s.sorted()); err != nil {
			return err
		}
	default:
		return errors.New("unknown cookie file format")
	}

	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".cookies-*")
	if err != nil {
		return fmt.Errorf("save cookies: %w", err)
	}

	defer os.Remove(tmp.Name())

	if err := tmp.Chmod(cookieFilePerm); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("save cookies: %w", err)
	}

	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("save cookies: %w", err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("save cookies: %w", err)
	}

	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return fmt.Errorf("save cookies: %w", err)
	}

	return nil
}

func writeNetscapeCookies(buf *bytes.Buffer, cookies []jsonCookie) {
	buf.WriteString("# Netscape HTTP Cookie File\n")

	boolStr := func(b bool) string {
		if b {
			return "TRUE"
		}

		return "FALSE"
	}

	for _, c := range cookies {
		prefix := ""
		if c.HTTPOnly {
			prefix = netscapeHTTPOnlyPrefix
		}

		fmt.Fprintf(buf, "%s%s\t%s\t%s\t%s\t%d\t%s\t%s\n",
			prefix, c.Domain, boolStr(strings.HasPrefix(c.Domain, ".")), c.Path,
			boolStr(c.Secure), int64(c.expiry()), c.Name, c.Value)
	}
}
