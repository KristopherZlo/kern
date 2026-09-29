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
	UnsubscribeURL   string
	OneClick         bool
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
	parsed.UnsubscribeURL, parsed.OneClick = parseUnsubscribe(message.Payload.Headers)
	return parsed, nil
}

func parseUnsubscribe(headers []ProviderHeader) (string, bool) {
	value := headerValue(headers, "List-Unsubscribe")
	for {
		start := strings.IndexByte(value, '<')
		if start < 0 {
			return "", false
		}
		value = value[start+1:]
		end := strings.IndexByte(value, '>')
		if end < 0 {
			return "", false
		}
		candidate := strings.TrimSpace(value[:end])
		value = value[end+1:]
		parsed, err := url.Parse(candidate)
		if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" || parsed.User != nil || len(candidate) > 4096 {
			continue
		}
		parsed.Scheme = "https"
		oneClick := strings.EqualFold(strings.TrimSpace(headerValue(headers, "List-Unsubscribe-Post")), "List-Unsubscribe=One-Click") && trustedOneClickHeaders(headers)
		return parsed.String(), oneClick
	}
}

func trustedOneClickHeaders(headers []ProviderHeader) bool {
	authenticated := false
	covered := false
	for _, header := range headers {
		value := strings.ToLower(strings.TrimSpace(header.Value))
		switch {
		case strings.EqualFold(header.Name, "Authentication-Results"):
			authenticated = authenticated || strings.HasPrefix(value, "mx.google.com;") && strings.Contains(value, "dkim=pass")
		case strings.EqualFold(header.Name, "DKIM-Signature"):
			for _, parameter := range strings.Split(value, ";") {
				name, fields, found := strings.Cut(parameter, "=")
				if !found || strings.TrimSpace(name) != "h" {
					continue
				}
				coveredHeaders := make(map[string]bool)
				for _, field := range strings.Split(fields, ":") {
					coveredHeaders[strings.TrimSpace(field)] = true
				}
				covered = covered || coveredHeaders["list-unsubscribe"] && coveredHeaders["list-unsubscribe-post"]
			}
		}
	}
	return authenticated && covered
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
			if emailFillerText(node.Data) {
				return
			}
			output.WriteString(html.EscapeString(node.Data))
		case xhtml.ElementNode:
			tag := strings.ToLower(node.Data)
			if blockedEmailElements[tag] || hiddenEmailElement(node.Attr) {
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

func hiddenEmailElement(attributes []xhtml.Attribute) bool {
	for _, attribute := range attributes {
		name := strings.ToLower(attribute.Key)
		value := strings.ToLower(strings.TrimSpace(attribute.Val))
		if name == "hidden" || name == "aria-hidden" && value == "true" {
			return true
		}
		if name != "style" {
			continue
		}
		for _, declaration := range strings.Split(value, ";") {
			property, setting, found := strings.Cut(declaration, ":")
			if !found {
				continue
			}
			property = strings.TrimSpace(property)
			setting = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(setting), "!important"))
			if property == "display" && setting == "none" || property == "visibility" && (setting == "hidden" || setting == "collapse") || property == "mso-hide" && setting == "all" {
				return true
			}
		}
	}
	return false
}

func emailFillerText(value string) bool {
	hasMarker := false
	for _, character := range value {
		switch character {
		case '\u00ad', '\u034f', '\u200b', '\u200c', '\u200d', '\u2060', '\ufeff':
			hasMarker = true
		default:
			if !unicode.IsSpace(character) {
				return false
			}
		}
	}
	return hasMarker
}

func writeSafeEmailAttributes(output *strings.Builder, tag string, attributes []xhtml.Attribute) {
	for _, attribute := range attributes {
		name := strings.ToLower(attribute.Key)
		value := strings.TrimSpace(attribute.Val)
		switch {
		case name == "style":
			if style := safeEmailStyle(value); style != "" {
				writeHTMLAttribute(output, "style", style)
			}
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
		case (tag == "img" || tag == "table" || tag == "td" || tag == "th") &&
			(name == "width" || name == "height") && safeDimension(value):
			writeHTMLAttribute(output, name, value)
		case (tag == "td" || tag == "th") && (name == "colspan" || name == "rowspan") && safeEmailInteger(value, 20):
			writeHTMLAttribute(output, name, value)
		case tag == "table" && (name == "cellpadding" || name == "cellspacing" || name == "border") &&
			safeEmailInteger(value, 64):
			writeHTMLAttribute(output, name, value)
		case (tag == "table" || tag == "td" || tag == "th" || tag == "div" || tag == "p") &&
			name == "align" && (value == "left" || value == "right" || value == "center"):
			writeHTMLAttribute(output, name, value)
		case (tag == "td" || tag == "th") && name == "valign" &&
			(value == "top" || value == "middle" || value == "bottom"):
			writeHTMLAttribute(output, name, value)
		case tag == "img" && name == "src" && strings.HasPrefix(strings.ToLower(value), "cid:"):
			contentID := strings.TrimSpace(value[4:])
			if safeContentID(contentID) {
				writeHTMLAttribute(output, "data-kern-content-id", contentID)
			}
		case tag == "img" && name == "data-kern-content-id" && safeContentID(value):
			writeHTMLAttribute(output, "data-kern-content-id", value)
		case tag == "img" && name == "data-kern-remote-src" && safeRemoteImage(value):
			writeHTMLAttribute(output, "data-kern-remote-src", value)
		case tag == "img" && name == "src" && safeRemoteImage(value):
			writeHTMLAttribute(output, "data-kern-remote-src", value)
		}
	}
}

func safeEmailStyle(source string) string {
	styles := make([]string, 0, 4)
	for _, declaration := range strings.Split(source, ";") {
		property, value, found := strings.Cut(declaration, ":")
		if !found {
			continue
		}
		property, value = strings.ToLower(strings.TrimSpace(property)), strings.ToLower(strings.TrimSpace(value))
		if len(value) > 64 {
			continue
		}
		safe := false
		switch property {
		case "width", "height", "max-width", "min-width":
			safe = value == "auto" || safeEmailLength(value, 4096)
		case "margin", "margin-left", "margin-right", "margin-top", "margin-bottom",
			"padding", "padding-left", "padding-right", "padding-top", "padding-bottom":
			parts := strings.Fields(value)
			if len(parts) > 0 && len(parts) <= 4 {
				safe = true
				for _, part := range parts {
					safe = safe && (part == "auto" && strings.HasPrefix(property, "margin") || safeEmailLength(part, 64))
				}
			}
		case "font-size":
			safe = safeEmailFontSize(value)
		case "text-align":
			safe = value == "left" || value == "right" || value == "center" || value == "justify"
		case "vertical-align":
			safe = value == "top" || value == "middle" || value == "bottom" || value == "baseline"
		case "border-collapse":
			safe = value == "collapse" || value == "separate"
		}
		if safe {
			styles = append(styles, property+":"+value)
		}
	}
	return strings.Join(styles, ";")
}

func safeEmailLength(value string, maxValue float64) bool {
	if value == "0" {
		return true
	}
	for _, unit := range []string{"px", "%", "em", "rem", "pt"} {
		if !strings.HasSuffix(value, unit) {
			continue
		}
		number := strings.TrimSuffix(value, unit)
		if number == "" || strings.ContainsAny(number, "+-eE ") {
			return false
		}
		amount, err := strconv.ParseFloat(number, 64)
		limit := maxValue
		if unit == "%" {
			limit = min(limit, 100)
		} else if unit == "em" || unit == "rem" {
			limit = min(limit, 64)
		}
		return err == nil && amount >= 0 && amount <= limit &&
			len(number) <= 7 && !strings.ContainsAny(number, "abcdefghijklmnopqrstuvwxyz")
	}
	return false
}

func safeEmailFontSize(value string) bool {
	for _, unit := range []string{"px", "%", "em", "rem", "pt"} {
		if !strings.HasSuffix(value, unit) {
			continue
		}
		amount, err := strconv.ParseFloat(strings.TrimSuffix(value, unit), 64)
		if err != nil {
			return false
		}
		switch unit {
		case "px":
			return amount >= 12 && amount <= 48
		case "%":
			return amount >= 80 && amount <= 250
		case "pt":
			return amount >= 9 && amount <= 36
		default:
			return amount >= 0.8 && amount <= 2.5
		}
	}
	return false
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
	if strings.HasSuffix(value, "%") {
		value = strings.TrimSuffix(value, "%")
		return safeEmailInteger(value, 100) && strings.TrimLeft(value, "0") != ""
	}
	return safeEmailInteger(value, 4096) && strings.TrimLeft(value, "0") != ""
}

func safeEmailInteger(value string, maximum int) bool {
	if value == "" || len(value) > 4 {
		return false
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	number, err := strconv.Atoi(value)
	return err == nil && number <= maximum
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
