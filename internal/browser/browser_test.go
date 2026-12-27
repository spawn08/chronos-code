package browser

import "testing"

func TestWebURL(t *testing.T) {
	for _, raw := range []string{"https://example.org/docs?q=1&where=a%20b#L3", "http://localhost:8080/", "http://[::1]/a_b_c"} {
		if !WebURL(raw) {
			t.Errorf("rejected %q", raw)
		}
	}
	for _, raw := range []string{"file:///etc/passwd", "ssh://example.org", "javascript:alert(1)", "https://", "https:///file", "https://good.example@bad.example", "https://x\nflag", "https://x/\u202ebad", "https://x/a b", `https://x\y`, "https://x/%zz", "https://:8000"} {
		if WebURL(raw) {
			t.Errorf("accepted %q", raw)
		}
	}
}
