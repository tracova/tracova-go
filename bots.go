package tracova

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// botNames mark a user agent (in lower case) that says it is not a person:
// names that say so themselves, then those that do not. Only whether to
// report is decided here: Tracova has the full list, with who runs each and
// what for. Health checks and the HTTP clients of Go and Node are left out:
// mostly they are your own.
var botNames = []string{
	"bot", "crawl", "spider", "scraper", "scrapy", "slurp",
	"chatgpt-user", "claude-user", "claude-web", "anthropic-ai", "perplexity-user", "mistralai-user", "meta-external", "cohere-ai",
	"googleother", "google-inspectiontool", "mediapartners-google", "chrome-lighthouse", "bingpreview", "yeti/", "qwantify",
	"screaming frog", "ahrefssiteaudit",
	"facebookexternalhit", "skypeuripreview", "slack-imgproxy", "embedly",
	"tracova-uptime", "pingdom", "statuscake", "better uptime", "site24x7", "datadogsynthetics", "gtmetrix",
	"ia_archiver", "headlesschrome", "phantomjs", "python-", "aiohttp", "curl/", "wget/", "libwww-perl",
}

// assets are what a page loads; a bot can ask for thousands of them.
var assets = map[string]bool{
	"js": true, "mjs": true, "css": true, "map": true, "json": true, "png": true, "jpg": true, "jpeg": true, "gif": true, "webp": true,
	"avif": true, "svg": true, "ico": true, "bmp": true, "woff": true, "woff2": true, "ttf": true, "otf": true, "eot": true, "wasm": true,
	"mp4": true, "webm": true, "mp3": true, "webmanifest": true,
}

const maxUserAgent = 512

// isBot tells whether a user agent says that it is not a person. A browser
// always has one.
func isBot(ua string) bool {
	low := strings.ReplaceAll(strings.ToLower(ua), "cubot", "") // a brand of phones
	if ua == "" || strings.HasPrefix(low, "whatsapp/") {        // later in it, a person's browser inside WhatsApp
		return true
	}
	for _, n := range botNames {
		if strings.Contains(low, n) {
			return true
		}
	}
	return false
}

// reportBot tells Tracova about r if a bot sent it. Nothing is said about a
// person's request.
func (c *Client) reportBot(r *http.Request, status int) {
	ua := r.UserAgent()
	dot := strings.LastIndexByte(r.URL.Path, '.')
	if !isBot(ua) || (dot >= 0 && assets[strings.ToLower(r.URL.Path[dot+1:])]) || c.transport.isHeld(catBot) {
		return
	}
	if status == 0 {
		status = http.StatusOK
	}
	p, err := json.Marshal(map[string]any{
		"request_id": newID(), "timestamp": time.Now().UTC(), "seen_by": "server", "user_agent": ua[:min(len(ua), maxUserAgent)],
		"host": r.Host, "page": withoutIDs(r.URL.Path), "method": r.Method, "status": status,
		"environment": c.opts.Environment, "release": c.opts.Release,
	})
	if err != nil {
		c.log.Printf("bot not reported: %v", err)
		return
	}
	c.transport.bots.add(p)
}

// withoutIDs turns "/orders/1234" into "/orders/:id", as the browser's
// package does, so that both speak of the same page.
func withoutIDs(path string) string {
	if path == "" {
		return "/"
	}
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if isID(p) {
			parts[i] = ":id"
		}
	}
	return strings.Join(parts, "/")
}

// isID: a number, a UUID, or a word with a digit that is at least 8 long and
// hexadecimal, or 16 long.
func isID(s string) bool {
	digits, hex := 0, true
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r >= 'a' && r <= 'f', r >= 'A' && r <= 'F':
		case r >= 'g' && r <= 'z', r >= 'G' && r <= 'Z', r == '-', r == '_':
			hex = false
		default:
			return false
		}
	}
	return digits > 0 && (digits == len(s) || hex && len(s) >= 8 || len(s) >= 16)
}
