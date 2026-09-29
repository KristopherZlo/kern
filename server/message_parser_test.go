package main

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestParseProviderMessageSanitizesHTML(t *testing.T) {
	htmlBody := `<style>body{display:none}</style><p onclick="steal()">Hello <strong>world</strong>.</p>` +
		`<script>steal()</script><img src="https://tracker.invalid/pixel" onerror="steal()">` +
		`<a href="javascript:steal()">bad</a><a href="https://example.com">safe</a>`
	message := ProviderMessage{
		ID: "message-1", ThreadID: "thread-1", InternalDate: "1700000000000", LabelIDs: []string{"INBOX", "UNREAD"},
		Payload: ProviderPart{MimeType: "multipart/alternative", Headers: []ProviderHeader{
			{Name: "From", Value: `=?UTF-8?Q?Alex_Example?= <alex@example.com>`},
			{Name: "To", Value: `owner@example.com, Other <other@example.com>`},
			{Name: "Subject", Value: `=?UTF-8?Q?Project_update?=`},
			{Name: "Date", Value: "Tue, 14 Nov 2023 22:13:20 +0000"},
			{Name: "Message-ID", Value: "<message-1@example.com>"},
			{Name: "List-Unsubscribe", Value: "<https://example.com/unsubscribe>"},
		}, Parts: []ProviderPart{
			{MimeType: "text/html", Body: ProviderPartBody{Data: base64.RawURLEncoding.EncodeToString([]byte(htmlBody)), Size: int64(len(htmlBody))}},
			{MimeType: "application/pdf", Filename: "report.pdf", Body: ProviderPartBody{AttachmentID: "attachment-1", Size: 125}},
		}},
	}
	parsed, err := ParseProviderMessage(message)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.SenderName != "Alex Example" || parsed.SenderAddress != "alex@example.com" || parsed.Subject != "Project update" {
		t.Fatalf("headers were parsed as %#v", parsed)
	}
	if parsed.SentAt.UTC() != time.Unix(1700000000, 0).UTC() || !parsed.Automated || len(parsed.Attachments) != 1 {
		t.Fatalf("message metadata is %#v", parsed)
	}
	if parsed.UnsubscribeURL != "https://example.com/unsubscribe" || parsed.OneClick {
		t.Fatalf("unsubscribe metadata is %#v", parsed)
	}
	for _, unsafe := range []string{"<script", "<style", "onclick", "onerror", "javascript:", ` src="https://`} {
		if strings.Contains(strings.ToLower(parsed.HTML), unsafe) {
			t.Fatalf("sanitized HTML contains %q: %s", unsafe, parsed.HTML)
		}
	}
	if !strings.Contains(parsed.HTML, `data-kern-remote-src="https://tracker.invalid/pixel"`) ||
		!strings.Contains(parsed.HTML, `href="https://example.com"`) || parsed.Text != "Hello world.\nbadsafe" {
		t.Fatalf("sanitized content is HTML %q and text %q", parsed.HTML, parsed.Text)
	}
}

func TestParseProviderMessageAcceptsSignedOneClickUnsubscribe(t *testing.T) {
	headers := []ProviderHeader{
		{Name: "List-Unsubscribe", Value: "<mailto:list@example.com>, <HTTPS://example.com/unsubscribe/opaque>"},
		{Name: "List-Unsubscribe-Post", Value: "List-Unsubscribe=One-Click"},
		{Name: "Authentication-Results", Value: "mx.google.com; dkim=pass header.i=@example.com"},
		{Name: "DKIM-Signature", Value: "v=1; h=From:To:Subject:List-Unsubscribe:List-Unsubscribe-Post; b=signature"},
	}
	address, oneClick := parseUnsubscribe(headers)
	if address != "https://example.com/unsubscribe/opaque" || !oneClick {
		t.Fatalf("got address %q and one-click %t", address, oneClick)
	}
	headers[2].Value = "mx.google.com; dkim=fail header.i=@example.com"
	if _, oneClick = parseUnsubscribe(headers); oneClick {
		t.Fatal("one-click unsubscribe accepted a failed DKIM result")
	}
	headers[0].Value = "<http://example.com/unsubscribe>, <mailto:list@example.com>"
	if address, _ = parseUnsubscribe(headers); address != "" {
		t.Fatalf("accepted unsafe unsubscribe URL %q", address)
	}
}

func TestParseProviderMessagePrefersPlainText(t *testing.T) {
	plain := "Plain message\r\nSecond line"
	message := ProviderMessage{ID: "m", ThreadID: "t", InternalDate: "1700000000000", Payload: ProviderPart{
		Headers: []ProviderHeader{{Name: "From", Value: "alex@example.com"}, {Name: "Subject", Value: "Test"}},
		Parts:   []ProviderPart{{MimeType: "text/plain", Body: ProviderPartBody{Data: base64.URLEncoding.EncodeToString([]byte(plain)), Size: int64(len(plain))}}},
	}}
	parsed, err := ParseProviderMessage(message)
	if err != nil || parsed.Text != "Plain message\nSecond line" {
		t.Fatalf("text is %q, error is %v", parsed.Text, err)
	}
}

func TestSanitizeEmailHTMLKeepsSafeContentID(t *testing.T) {
	fromSource := sanitizeEmailHTML(`<p>Diagram</p><img src="cid:diagram@example.com" alt="Diagram">`)
	if !strings.Contains(fromSource, `data-kern-content-id="diagram@example.com"`) || strings.Contains(fromSource, `src="cid:`) {
		t.Fatalf("sanitized source is %q", fromSource)
	}
	if sanitizedAgain := sanitizeEmailHTML(fromSource); sanitizedAgain != fromSource {
		t.Fatalf("second sanitization changed %q to %q", fromSource, sanitizedAgain)
	}
	unsafe := sanitizeEmailHTML(`<img data-kern-content-id="bad value"><img data-kern-content-id="bad&quot;value">`)
	if strings.Contains(unsafe, "data-kern-content-id") {
		t.Fatalf("unsafe content identifier remains in %q", unsafe)
	}
}

func TestSanitizeEmailHTMLMarksQuotedTextAndSignatures(t *testing.T) {
	source := `<p>New text</p><div class="gmail_signature">Regards</div><div class="gmail_quote">Old text</div>`
	sanitized := sanitizeEmailHTML(source)
	if !strings.Contains(sanitized, `data-kern-section="signature"`) ||
		!strings.Contains(sanitized, `data-kern-section="quoted"`) || strings.Contains(sanitized, `class=`) {
		t.Fatalf("email sections are not marked safely: %q", sanitized)
	}
	if sanitizedAgain := sanitizeEmailHTML(sanitized); sanitizedAgain != sanitized {
		t.Fatalf("second sanitization changed %q to %q", sanitized, sanitizedAgain)
	}
}

func TestSanitizeEmailHTMLKeepsLayoutWithoutRemoteCSS(t *testing.T) {
	source := `<table width="100%" cellpadding="8" style="width:100%; border-collapse:collapse; background-image:url(https://tracker.invalid/a)">` +
		`<tr><td colspan="2" align="center" style="padding:12px; text-align:center; color:#312a24; font-size:2px">` +
		`<img width="120" height="80" style="width:120px;height:80px;position:fixed" src="cid:logo@example.com"></td></tr></table>`
	sanitized := sanitizeEmailHTML(source)
	for _, wanted := range []string{`<table width="100%" cellpadding="8" style="width:100%;border-collapse:collapse">`,
		`<td colspan="2" align="center" style="padding:12px;text-align:center">`,
		`style="padding:12px;text-align:center"`, `width="120" height="80" style="width:120px;height:80px"`,
		`data-kern-content-id="logo@example.com"`} {
		if !strings.Contains(sanitized, wanted) {
			t.Fatalf("sanitized HTML lost %q: %s", wanted, sanitized)
		}
	}
	for _, unsafe := range []string{"tracker.invalid", "background-image", "color:", "font-size", "position:"} {
		if strings.Contains(sanitized, unsafe) {
			t.Fatalf("sanitized HTML kept %q: %s", unsafe, sanitized)
		}
	}
	if again := sanitizeEmailHTML(sanitized); again != sanitized {
		t.Fatalf("second sanitization changed %q to %q", sanitized, again)
	}
}

func TestSanitizeEmailHTMLRemovesHiddenPreheaderFiller(t *testing.T) {
	source := `<div style="display: none !important; max-height: 0">Preview that must stay hidden</div>` +
		"<span>\u034f \u200c \u00a0 \u2007 \ufeff \u034f \u200c \u00a0 \u2007 \ufeff</span><table><tr><td>Visible message</td></tr></table>"
	sanitized := sanitizeEmailHTML(source)
	if sanitized != `<span></span><table><tbody><tr><td>Visible message</td></tr></tbody></table>` {
		t.Fatalf("hidden preheader remains in %q", sanitized)
	}
	if again := sanitizeEmailHTML(sanitized); again != sanitized {
		t.Fatalf("second sanitization changed %q to %q", sanitized, again)
	}
}
