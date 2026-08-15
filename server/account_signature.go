package main

import (
	"html"
	"strings"
)

const maxAccountSignatureBytes = 10_000

func normalizeAccountSignature(text, rich string) (string, string, error) {
	text = strings.TrimSpace(text)
	if len(text) > maxAccountSignatureBytes || len(rich) > maxAccountSignatureBytes {
		return "", "", errInvalid
	}
	if text == "" {
		return "", "", nil
	}
	rich = sanitizeEmailHTML(rich)
	if len(rich) > maxAccountSignatureBytes {
		return "", "", errInvalid
	}
	return text, rich, nil
}

func appendAccountSignature(outgoing *OutgoingMessage, signature, signatureHTML string) error {
	if signature == "" {
		return nil
	}
	outgoing.Body += "\n\n-- \n" + signature
	if outgoing.HTML != "" {
		if signatureHTML == "" {
			signatureHTML = strings.ReplaceAll(html.EscapeString(signature), "\n", "<br>")
		}
		outgoing.HTML = sanitizeEmailHTML(outgoing.HTML + `<div data-kern-section="signature"><br>-- <br>` + signatureHTML + `</div>`)
	}
	if len(outgoing.Body) > 1_000_000 || len(outgoing.HTML) > 1_000_000 {
		return errInvalid
	}
	return nil
}
