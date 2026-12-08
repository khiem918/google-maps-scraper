package gmaps

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/require"
)

const cookieEditorJSON = `[
  {"domain": ".google.com", "expirationDate": 4102444800, "hostOnly": false, "httpOnly": true,
   "name": "NID", "path": "/", "sameSite": "no_restriction", "secure": true, "session": false, "value": "abc"},
  {"domain": ".google.com.vn", "expirationDate": 4102444800, "httpOnly": false,
   "name": "SOCS", "path": "/", "sameSite": "lax", "secure": true, "value": "consent"},
  {"domain": ".youtube.com", "expirationDate": 4102444800, "name": "VISITOR", "path": "/", "value": "x"},
  {"domain": ".google.com", "expirationDate": 1000, "name": "OLD", "path": "/", "value": "expired"}
]`

const netscapeCookies = "# Netscape HTTP Cookie File\n" +
	"#HttpOnly_.google.com\tTRUE\t/\tTRUE\t4102444800\tNID\tabc\n" +
	".google.com\tTRUE\t/\tTRUE\t0\tAEC\tsession\n" +
	".facebook.com\tTRUE\t/\tTRUE\t4102444800\tfr\tx\n"

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

func TestLoadSearchCookiesJSONKeepsGoogleOnly(t *testing.T) {
	store, _, err := LoadSearchCookies(writeTemp(t, "c.json", cookieEditorJSON))
	require.NoError(t, err)
	require.Equal(t, 3, store.Len())

	cookies := store.playwrightCookies(time.Unix(2000, 0))
	require.Len(t, cookies, 2, "expired cookie is not applied")

	byName := map[string]playwright.OptionalCookie{}
	for _, c := range cookies {
		byName[c.Name] = c
	}

	nid := byName["NID"]
	require.Equal(t, "abc", nid.Value)
	require.Equal(t, ".google.com", *nid.Domain)
	require.True(t, *nid.HttpOnly)
	require.Equal(t, playwright.SameSiteAttributeNone, nid.SameSite)
	require.InDelta(t, 4102444800, *nid.Expires, 0)

	require.Equal(t, playwright.SameSiteAttributeLax, byName["SOCS"].SameSite)
}

func TestLoadSearchCookiesStorageState(t *testing.T) {
	state := `{"cookies":[{"name":"NID","value":"v","domain":".google.com","path":"/","expires":-1,"httpOnly":true,"secure":true,"sameSite":"Lax"}],"origins":[]}`

	store, _, err := LoadSearchCookies(writeTemp(t, "state.json", state))
	require.NoError(t, err)

	cookies := store.playwrightCookies(time.Now())
	require.Len(t, cookies, 1)
	require.Nil(t, cookies[0].Expires, "expires -1 is a session cookie")
}

func TestLoadSearchCookiesNetscape(t *testing.T) {
	store, _, err := LoadSearchCookies(writeTemp(t, "cookies.txt", netscapeCookies))
	require.NoError(t, err)
	require.Equal(t, cookieFormatNetscape, store.format)

	cookies := store.playwrightCookies(time.Now())
	require.Len(t, cookies, 2)

	for _, c := range cookies {
		if c.Name == "NID" {
			require.True(t, *c.HttpOnly)
		}
	}
}

func TestLoadSearchCookiesErrors(t *testing.T) {
	_, _, err := LoadSearchCookies(filepath.Join(t.TempDir(), "missing.json"))
	require.Error(t, err)

	_, _, err = LoadSearchCookies(writeTemp(t, "other.json", `[{"name":"a","value":"b","domain":".example.com","path":"/"}]`))
	require.ErrorContains(t, err, "no usable google.com cookies")

	_, _, err = LoadSearchCookies(writeTemp(t, "bad.txt", "not\ta\tcookie\n"))
	require.Error(t, err)
}

func TestSearchCookiesSaveRoundTrip(t *testing.T) {
	for name, content := range map[string]string{"c.json": cookieEditorJSON, "cookies.txt": netscapeCookies} {
		t.Run(name, func(t *testing.T) {
			path := writeTemp(t, name, content)

			store, _, err := LoadSearchCookies(path)
			require.NoError(t, err)

			store.mu.Lock()
			require.NoError(t, store.saveLocked())
			store.mu.Unlock()

			info, err := os.Stat(path)
			require.NoError(t, err)
			require.Equal(t, os.FileMode(cookieFilePerm), info.Mode().Perm())

			reloaded, _, err := LoadSearchCookies(path)
			require.NoError(t, err)
			require.Equal(t, store.format, reloaded.format)
			require.Equal(t, store.playwrightCookies(time.Now()), reloaded.playwrightCookies(time.Now()))
		})
	}
}

// signedInExport is a Cookie-Editor export of a signed-in profile.
const signedInExport = `[
  {"domain": ".google.com", "expirationDate": 4102444800, "name": "NID", "path": "/", "value": "nid"},
  {"domain": ".google.com", "expirationDate": 4102444800, "name": "SOCS", "path": "/", "value": "consent"},
  {"domain": ".google.com", "expirationDate": 4102444800, "name": "SID", "path": "/", "value": "secret"},
  {"domain": ".google.com", "expirationDate": 4102444800, "name": "HSID", "path": "/", "value": "secret"},
  {"domain": ".google.com", "expirationDate": 4102444800, "name": "SAPISID", "path": "/", "value": "secret"},
  {"domain": ".google.com", "expirationDate": 4102444800, "name": "__Secure-1PSID", "path": "/", "value": "secret"},
  {"domain": ".google.com", "expirationDate": 4102444800, "name": "__Secure-3PSIDTS", "path": "/", "value": "secret"},
  {"domain": ".google.com", "expirationDate": 4102444800, "name": "SIDCC", "path": "/", "value": "secret"},
  {"domain": "accounts.google.com", "expirationDate": 4102444800, "name": "__Host-GAPS", "path": "/", "value": "secret"},
  {"domain": "accounts.google.com", "expirationDate": 4102444800, "name": "ACCOUNT_CHOOSER", "path": "/", "value": "secret"}
]`

func TestLoadSearchCookiesDropsAccountCookies(t *testing.T) {
	path := writeTemp(t, "signed_in.json", signedInExport)

	store, dropped, err := LoadSearchCookies(path)
	require.NoError(t, err)
	require.Equal(t, 8, dropped)
	require.Equal(t, 2, store.Len())

	for _, c := range store.playwrightCookies(time.Now()) {
		require.Contains(t, []string{"NID", "SOCS"}, c.Name)
	}

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "secret", "account cookies are removed from the file at once")
}

func TestLoadSearchCookiesOnlyAccountCookies(t *testing.T) {
	only := `[{"domain": ".google.com", "name": "SID", "path": "/", "value": "secret"}]`

	_, dropped, err := LoadSearchCookies(writeTemp(t, "sid.json", only))
	require.ErrorContains(t, err, "account cookies are never used")
	require.Equal(t, 1, dropped)
}

func TestIsAccountCookie(t *testing.T) {
	for _, name := range []string{"SID", "HSID", "SSID", "APISID", "SAPISID", "LSID", "SIDCC",
		"__Secure-1PSID", "__Secure-3PSID", "__Secure-1PAPISID", "__Secure-1PSIDTS", "__Secure-3PSIDCC",
		"__Host-1PLSID", "LOGIN_INFO"} {
		require.True(t, isAccountCookie(name, ".google.com"), name)
	}

	for _, name := range []string{"NID", "AEC", "SOCS", "CONSENT", "1P_JAR", "DV", "OTZ", "__Secure-ENID"} {
		require.False(t, isAccountCookie(name, ".google.com"), name)
	}

	require.True(t, isAccountCookie("anything", "accounts.google.com"))
}

func TestSearchCookiesNilIsNoop(t *testing.T) {
	var store *SearchCookies

	require.NoError(t, store.Apply(nil))
	require.NoError(t, store.Update(nil))
	require.Zero(t, store.Len())
}

func TestIsGoogleCookieDomain(t *testing.T) {
	for domain, want := range map[string]bool{
		".google.com":         true,
		"google.com":          true,
		".google.com.vn":      true,
		"www.google.de":       true,
		"accounts.google.com": true,
		".notgoogle.com":      false,
		".youtube.com":        false,
	} {
		require.Equal(t, want, isGoogleCookieDomain(domain), domain)
	}
}

func TestParseDelayRange(t *testing.T) {
	cases := []struct {
		in       string
		min, max time.Duration
		wantErr  bool
	}{
		{in: "", min: 0, max: 0},
		{in: "0", min: 0, max: 0},
		{in: "30s", min: 30 * time.Second, max: 30 * time.Second},
		{in: "20s-1m", min: 20 * time.Second, max: time.Minute},
		{in: " 5s - 10s ", min: 5 * time.Second, max: 10 * time.Second},
		{in: "10s-5s", wantErr: true},
		{in: "abc", wantErr: true},
	}

	for _, tc := range cases {
		minDelay, maxDelay, err := ParseDelayRange(tc.in)
		if tc.wantErr {
			require.Error(t, err, tc.in)

			continue
		}

		require.NoError(t, err, tc.in)
		require.Equal(t, tc.min, minDelay, tc.in)
		require.Equal(t, tc.max, maxDelay, tc.in)
	}
}

func TestSearchPacerSpacesSearches(t *testing.T) {
	p := NewSearchPacer(10*time.Second, 20*time.Second)

	now := time.Unix(1000, 0)
	p.now = func() time.Time { return now }
	p.rand = func(n int64) int64 { return n - 1 } // always the max delay

	require.Equal(t, now, p.reserve(), "first search starts right away")
	require.Equal(t, now.Add(20*time.Second), p.reserve())
	require.Equal(t, now.Add(40*time.Second), p.reserve(), "concurrent callers queue up")

	now = now.Add(time.Hour)
	require.Equal(t, now, p.reserve(), "an idle pacer does not delay")
}

func TestSearchPacerWait(t *testing.T) {
	require.Nil(t, NewSearchPacer(0, 0))
	require.NoError(t, (*SearchPacer)(nil).Wait(context.Background()))

	p := NewSearchPacer(time.Hour, time.Hour)
	require.NoError(t, p.Wait(context.Background()), "first slot is immediate")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	require.ErrorIs(t, p.Wait(ctx), context.Canceled)
}

func TestOnGoogleSearchUI(t *testing.T) {
	require.True(t, onGoogleSearchUI("https://www.google.com/"))
	require.True(t, onGoogleSearchUI("https://www.google.com/search?q=x"))
	require.True(t, onGoogleSearchUI("https://www.google.com.vn/webhp"))
	require.False(t, onGoogleSearchUI("https://www.google.com/sorry/index"))
	require.False(t, onGoogleSearchUI("https://menu.example.com/"))
	require.False(t, onGoogleSearchUI("about:blank"))
}
