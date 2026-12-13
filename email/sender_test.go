package email

import (
	"strings"
	"testing"
)

// Club names and notes arrive from a public form and are mailed to the admins,
// so markup in them has to come out as text.
func TestClubApplicationEmailEscapesUserText(t *testing.T) {
	evil := `<a href="https://evil.example">Click</a> & "more" 'x'`
	body := text(esc(evil))

	if strings.Contains(body, "<a href") || strings.Contains(body, "evil.example\"") {
		t.Fatalf("markup survived escaping: %s", body)
	}

	// The text/plain alternative must read as the original, not as entities.
	plain := plainText(emailTemplate("t", body))
	if !strings.Contains(plain, evil) {
		t.Fatalf("plain text lost the original text.\nwant substring: %s\ngot:\n%s", evil, plain)
	}
}

func TestPlainTextLeavesUnrelatedEntitiesAlone(t *testing.T) {
	// "&copy=1" inside a URL must not be rewritten (see the comment on entities).
	got := plainText(`<p>x</p><a href="https://x.example/?a=1&copy=1">go</a>`)
	if !strings.Contains(got, "&copy=1") {
		t.Fatalf("URL was rewritten: %q", got)
	}
}
