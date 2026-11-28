package message

import "testing"

func TestHeaderCaseInsensitive(t *testing.T) {
	m := &Message{Headers: []Header{{"From", "A <a@example.org>"}, {"subject", "Hi"}}}
	if m.Header("from") != "A <a@example.org>" || m.Header("SUBJECT") != "Hi" || m.Header("Date") != "" {
		t.Fatalf("headers: %q %q", m.Header("from"), m.Header("SUBJECT"))
	}
}

func TestBodyPrefersPlain(t *testing.T) {
	m := &Message{TextPlain: "plain body", TextHTML: "<p>html</p>"}
	if m.Body() != "plain body" {
		t.Fatalf("body = %q", m.Body())
	}
}

func TestBodyStripsHTML(t *testing.T) {
	m := &Message{TextHTML: `<style>p{x}</style><p>Hello&nbsp;<b>world</b> &amp; &quot;you&quot; &#39;x&#39; &lt;y&gt;</p><script>evil()</script>
	<div>next   line</div>`}
	if got := m.Body(); got != `Hello world & "you" 'x' <y> next line` {
		t.Fatalf("body = %q", got)
	}
}

func TestBodyEmpty(t *testing.T) {
	if (&Message{}).Body() != "" {
		t.Fatal("empty message has a body")
	}
}

func TestHeaderMatchesLikeJS(t *testing.T) {
	// toLowerCase() comparison: "ſ" (long s) does not match "s".
	m := &Message{Headers: []Header{{Name: "ſubject", Value: "no"}, {Name: "SUBJECT", Value: "yes"}}}
	if got := m.Header("Subject"); got != "yes" {
		t.Fatalf("got %q", got)
	}
}

func TestBodyCollapsesUnicodeSpaceLikeJS(t *testing.T) {
	m := &Message{TextHTML: "<p>a\u00a0\u2003b</p>\u3000"}
	if got := m.Body(); got != "a b" {
		t.Fatalf("got %q", got)
	}
}
