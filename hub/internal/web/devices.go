package web

import "strings"

// pushDeviceName turns a browser's User-Agent into a short, friendly device name for the Account page's list of subscribed
// devices. It is deliberately small: enough for the common browsers and platforms, with "Unknown browser" as the fallback.
func pushDeviceName(userAgent string) string {
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	if ua == "" {
		return "Unknown browser"
	}
	browser := ""
	switch {
	case strings.Contains(ua, "edg/") || strings.Contains(ua, "edga/") || strings.Contains(ua, "edgios/"):
		browser = "Edge"
	case strings.Contains(ua, "opr/") || strings.Contains(ua, "opera"):
		browser = "Opera"
	case strings.Contains(ua, "samsungbrowser/"):
		browser = "Samsung Internet"
	case strings.Contains(ua, "crios/"):
		browser = "Chrome"
	case strings.Contains(ua, "fxios/"):
		browser = "Firefox"
	case strings.Contains(ua, "firefox/"):
		browser = "Firefox"
	case strings.Contains(ua, "chrome/") || strings.Contains(ua, "chromium/"):
		browser = "Chrome"
	case strings.Contains(ua, "safari/") && strings.Contains(ua, "version/"):
		browser = "Safari"
	}
	// An unknown string (a script, a bot, a bare Mozilla/5.0) is not given a guessed browser.
	if browser == "" {
		return "Unknown browser"
	}
	platform := ""
	switch {
	case strings.Contains(ua, "android"):
		platform = "Android"
	case strings.Contains(ua, "iphone"):
		platform = "iPhone"
	case strings.Contains(ua, "ipad"):
		platform = "iPad"
	case strings.Contains(ua, "cros"):
		platform = "ChromeOS"
	case strings.Contains(ua, "windows"):
		platform = "Windows"
	case strings.Contains(ua, "macintosh") || strings.Contains(ua, "mac os x"):
		// iPadOS Safari asks for desktop sites by default and presents a Macintosh User-Agent with Mobile in it.
		if strings.Contains(ua, "mobile/") && browser == "Safari" {
			platform = "iPad"
		} else {
			platform = "macOS"
		}
	case strings.Contains(ua, "linux"):
		platform = "Linux"
	}
	if platform == "" {
		return browser
	}
	return browser + " on " + platform
}
