package jshttp

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLaunchArgsDefaultUnchanged(t *testing.T) {
	args := launchArgs(true, LaunchOptions{})

	require.Contains(t, args, "--disable-webgl")
	require.Contains(t, args, "--blink-settings=imagesEnabled=false")
}

func TestLaunchArgsHardened(t *testing.T) {
	args := launchArgs(false, LaunchOptions{Hardened: true})

	for _, revealing := range []string{
		"--disable-webgl", "--disable-web-security", "--single-process", "--no-zygote",
		"--disable-gpu", "--ignore-certificate-errors", "--disable-extensions",
	} {
		require.NotContains(t, args, revealing)
	}

	require.Contains(t, args, "--disable-blink-features=AutomationControlled")
	require.NotContains(t, args, "--blink-settings=imagesEnabled=false")
}

func TestHardenedUserAgent(t *testing.T) {
	ua := hardenedUserAgent("149.0.7827.55")

	require.Equal(t, "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/149.0.0.0 Safari/537.36", ua)
	require.NotContains(t, ua, "Headless")
	require.Contains(t, hardenedUserAgent(""), "Chrome/140.0.0.0")
}

func TestLaunchArgsDoesNotAliasBase(t *testing.T) {
	_ = launchArgs(true, LaunchOptions{Hardened: true})

	require.NotContains(t, hardenedLaunchArgs, "--blink-settings=imagesEnabled=false")
}
