package main

import (
	"bytes"
	"encoding/base64"
	"html"
	"mime"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	xhtml "golang.org/x/net/html"
)

const maxStoredBodyBytes = 5 << 20

type ParsedAttachment struct {
	ProviderID string
	Name       string
	Type       string
	Size       int64
	ContentID  string
	Inline     bool
}

type ParsedMessage struct {
	ProviderID       string
	ProviderThreadID string
	Labels           []string
	SenderName       string
	SenderAddress    string
	Recipients       []string
	CC               []string
	BCC              []string
	Subject          string
	MessageID        string
	InReplyTo        string
	References       []string
	SentAt           time.Time
	ReceivedAt       time.Time
	Text             string
	HTML             string
	Attachments      []ParsedAttachment
	Automated        bool
}

func ParseProviderMessage(message ProviderMessage) (ParsedMessage, error) {
	parsed := ParsedMessage{
		ProviderID: message.ID, ProviderThreadID: message.ThreadID, Labels: append([]string(nil), message.LabelIDs...),
		ReceivedAt: message.ReceivedAt(), Subject: decodeHeader(headerValue(message.Payload.Headers, "Subject")),
		MessageID:  strings.TrimSpace(headerValue(message.Payload.Headers, "Message-ID")),
		InReplyTo:  strings.TrimSpace(headerValue(message.Payload.Headers, "In-Reply-To")),
		References: strings.Fields(headerValue(message.Payload.Headers, "References")),
	}
	if parsed.ReceivedAt.IsZero() {
		return ParsedMessage{}, errInvalid
	}
	from := parseAddresses(headerValue(message.Payload.Headers, "From"))
	if len(from) == 0 {
		return ParsedMessage{}, errInvalid
	}
	parsed.SenderName = from[0].Name
	parsed.SenderAddress = from[0].Address
	parsed.Recipients = addressValues(parseAddresses(headerValue(message.Payload.Headers, "To")))
	parsed.CC = addressValues(parseAddresses(headerValue(message.Payload.Headers, "Cc")))
	parsed.BCC = addressValues(parseAddresses(headerValue(message.Payload.Headers, "Bcc")))
	parsed.SentAt = parsed.ReceivedAt
	if date := headerValue(message.Payload.Headers, "Date"); date != "" {
		if value, err := mail.ParseDate(date); err == nil {
			parsed.SentAt = value.UTC()
		}
	}
	plainParts, htmlParts := make([]string, 0), make([]string, 0)
	collectMessageParts(message.Payload, &plainParts, &htmlParts, &parsed.Attachments)
	parsed.Text = trimBody(strings.Join(plainParts, "\n\n"))
	if len(htmlParts) > 0 {
		parsed.HTML = sanitizeEmailHTML(strings.Join(htmlParts, "\n"))
		if parsed.Text == "" {
			parsed.Text = htmlText(parsed.HTML)
		}
	}
	if parsed.Subject == "" {
		parsed.Subject = "(no subject)"
	}
	parsed.Automated = isAutomatedMessage(message.Payload.Headers)
	return parsed, nil
}

func headerValue(headers []ProviderHeader, name string) string {
	for _, header := range headers {
		if strings.EqualFold(header.Name, name) {
			return strings.TrimSpace(header.Value)
		}
	}
	return ""
}

func decodeHeader(value string) string {
	decoded, err := new(mime.WordDecoder).DecodeHeader(value)
	if err != nil {
		return strings.TrimSpace(value)
	}
	return strings.TrimSpace(decoded)
}

func parseAddresses(value string) []mail.Address {
	addresses, err := mail.ParseAddressList(value)
	if err != nil {
		return nil
	}
	result := make([]mail.Address, 0, len(addresses))
	for _, address := range addresses {
		normalized := strings.ToLower(strings.TrimSpace(address.Address))
		if normalized == "" {
			continue
		}
		result = append(result, mail.Address{Name: decodeHeader(address.Name), Address: normalized})
	}
	return result
}

func addressValues(addresses []mail.Address) []string {
	result := make([]string, 0, len(addresses))
	for _, address := range addresses {
		result = append(result, address.Address)
	}
	return result
}

func collectMessageParts(part ProviderPart, plain, rich *[]string, attachments *[]ParsedAttachment) {
	if part.Filename != "" || part.Body.AttachmentID != "" {
		if part.Body.AttachmentID != "" {
			contentID := strings.Trim(headerValue(part.Headers, "Content-ID"), "<>")
			disposition := strings.ToLower(headerValue(part.Headers, "Content-Disposition"))
			*attachments = append(*attachments, ParsedAttachment{ProviderID: part.Body.AttachmentID,
				Name: decodeHeader(part.Filename), Type: part.MimeType, Size: part.Body.Size, ContentID: contentID,
				Inline: strings.HasPrefix(disposition, "inline") || contentID != ""})
		}
		return
	}
	if len(part.Parts) > 0 {
		for _, child := range part.Parts {
			collectMessageParts(child, plain, rich, attachments)
		}
		return
	}
	if part.Body.Data == "" || part.Body.Size > maxStoredBodyBytes {
		return
	}
	data, err := decodeBase64URL(part.Body.Data)
	if err != nil || len(data) > maxStoredBodyBytes || !utf8.Valid(data) {
		return
	}
	switch strings.ToLower(part.MimeType) {
	case "text/plain":
		*plain = append(*plain, string(data))
	case "text/html":
		*rich = append(*rich, string(data))
	}
}

func decodeBase64URL(value string) ([]byte, error) {
	if data, err := base64.RawURLEncoding.DecodeString(value); err == nil {
		return data, nil
	}
	return base64.URLEncoding.DecodeString(value)
}

func trimBody(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	if len(value) > maxStoredBodyBytes {
		value = value[:maxStoredBodyBytes]
		for !utf8.ValidString(value) {
			value = value[:len(value)-1]
		}
	}
	return strings.TrimSpace(value)
}

var allowedEmailElements = map[string]bool{
	"a": true, "b": true, "blockquote": true, "br": true, "code": true, "div": true, "em": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "hr": true, "i": true,
	"img": true, "li": true, "ol": true, "p": true, "pre": true, "span": true, "strong": true,
	"table": true, "tbody": true, "td": true, "th": true, "thead": true, "tr": true, "u": true, "ul": true,
}

var blockedEmailElements = map[string]bool{
	"applet": true, "audio": true, "button": true, "canvas": true, "embed": true, "form": true, "head": true,
	"iframe": true, "input": true, "link": true, "meta": true, "object": true, "script": true, "select": true,
	"source": true, "style": true, "svg": true, "textarea": true, "video": true,
}

func sanitizeEmailHTML(source string) string {
	document, err := xhtml.Parse(strings.NewReader(source))
	if err != nil {
		return ""
	}
	var output strings.Builder
	output.Grow(min(len(source), maxStoredBodyBytes))
	var render func(*xhtml.Node)
	render = func(node *xhtml.Node) {
		if output.Len() >= maxStoredBodyBytes {
			return
		}
		switch node.Type {
		case xhtml.TextNode:
			output.WriteString(html.EscapeString(node.Data))
		case xhtml.ElementNode:
			tag := strings.ToLower(node.Data)
			if blockedEmailElements[tag] {
				return
			}
			if allowedEmailElements[tag] {
				output.WriteByte('<')
				output.WriteString(tag)
				writeSafeEmailAttributes(&output, tag, node.Attr)
				output.WriteByte('>')
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				render(child)
			}
			if allowedEmailElements[tag] && tag != "br" && tag != "hr" && tag != "img" {
				output.WriteString("</")
				output.WriteString(tag)
				output.WriteByte('>')
			}
		default:
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				render(child)
			}
		}
	}
	render(document)
	return strings.TrimSpace(output.String())
}

func writeSafeEmailAttributes(output *strings.Builder, tag string, attributes []xhtml.Attribute) {
	for _, attribute := range attributes {
		name := strings.ToLower(attribute.Key)
		value := strings.TrimSpace(attribute.Val)
		switch {
		case name == "class":
			if section := emailSection(value); section != "" {
				writeHTMLAttribute(output, "data-kern-section", section)
			}
		case name == "data-kern-section" && (value == "quoted" || value == "signature"):
			writeHTMLAttribute(output, "data-kern-section", value)
		case tag == "a" && name == "href" && safeLink(value):
			writeHTMLAttribute(output, "href", value)
			writeHTMLAttribute(output, "rel", "noopener noreferrer")
		case tag == "a" && name == "title" && len(value) <= 500:
			writeHTMLAttribute(output, "title", value)
		case tag == "img" && name == "alt" && len(value) <= 500:
			writeHTMLAttribute(output, "alt", value)
		case tag == "img" && (name == "width" || name == "height") && safeDimension(value):
			writeHTMLAttribute(output, name, value)
		case tag == "img" && name == "src" && strings.HasPrefix(strings.ToLower(value), "cid:"):
			contentID := strings.TrimSpace(value[4:])
			if safeContentID(contentID) {
				writeHTMLAttribute(output, "data-kern-content-id", contentID)
			}
		case tag == "img" && name == "data-kern-content-id" && safeContentID(value):
			writeHTMLAttribute(output, "data-kern-content-id", value)
		case tag == "img" && name == "src" && safeRemoteImage(value):
			writeHTMLAttribute(output, "data-kern-remote-src", value)
		}
	}
}

func emailSection(className string) string {
	for _, class := range strings.Fields(strings.ToLower(className)) {
		switch class {
		case "gmail_quote", "gmail_extra", "yahoo_quoted", "moz-cite-prefix":
			return "quoted"
		case "gmail_signature", "moz-signature":
			return "signature"
		}
	}
	return ""
}

func writeHTMLAttribute(output *strings.Builder, name, value string) {
	output.WriteByte(' ')
	output.WriteString(name)
	output.WriteString(`="`)
	output.WriteString(html.EscapeString(value))
	output.WriteByte('"')
}

func safeLink(value string) bool {
	if len(value) > 2048 {
		return false
	}
	parsed, err := url.Parse(value)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https" || parsed.Scheme == "mailto")
}

func safeRemoteImage(value string) bool {
	if len(value) > 2048 {
		return false
	}
	parsed, err := url.Parse(value)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
}

func safeDimension(value string) bool {
	number, err := strconv.Atoi(value)
	return err == nil && number > 0 && number <= 4096
}

func safeContentID(value string) bool {
	if value == "" || len(value) > 998 {
		return false
	}
	for _, character := range value {
		if character <= 32 || character == 127 || strings.ContainsRune(`<>"'\\`, character) {
			return false
		}
	}
	return true
}

func htmlText(source string) string {
	document, err := xhtml.Parse(strings.NewReader(source))
	if err != nil {
		return ""
	}
	var output bytes.Buffer
	var visit func(*xhtml.Node)
	visit = func(node *xhtml.Node) {
		if node.Type == xhtml.TextNode {
			output.WriteString(node.Data)
		}
		if node.Type == xhtml.ElementNode && node.Data == "br" {
			output.WriteByte('\n')
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
		if node.Type == xhtml.ElementNode && (node.Data == "p" || node.Data == "div" || node.Data == "li") {
			output.WriteByte('\n')
		}
	}
	visit(document)
	lines := strings.FieldsFunc(output.String(), func(character rune) bool { return character == '\n' || character == '\r' })
	for index := range lines {
		lines[index] = strings.TrimFunc(lines[index], unicode.IsSpace)
	}
	return trimBody(strings.Join(lines, "\n"))
}

func isAutomatedMessage(headers []ProviderHeader) bool {
	if headerValue(headers, "List-Unsubscribe") != "" || headerValue(headers, "X-Auto-Response-Suppress") != "" {
		return true
	}
	autoSubmitted := strings.ToLower(headerValue(headers, "Auto-Submitted"))
	if autoSubmitted != "" && autoSubmitted != "no" {
		return true
	}
	precedence := strings.ToLower(headerValue(headers, "Precedence"))
	return precedence == "bulk" || precedence == "list" || precedence == "junk"
}
