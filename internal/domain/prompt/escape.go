package prompt

import "strings"

// XMLEscape escapes the three characters that are unsafe in XML element
// content. Order matters: the ampersand must be replaced first, or the
// escapes introduced for '<' and '>' would themselves be escaped.
//
// This is a direct port of xml_escape in domain/prompt.gleam @ v0.4.0.
func XMLEscape(text string) string {
	text = strings.ReplaceAll(text, "&", "&amp;")
	text = strings.ReplaceAll(text, "<", "&lt;")
	text = strings.ReplaceAll(text, ">", "&gt;")
	return text
}

// XMLEscapeAttribute escapes text for use inside a double-quoted XML
// attribute: the element-content escapes first, then the two quote
// characters.
//
// This is a direct port of xml_escape_attribute in domain/prompt.gleam.
func XMLEscapeAttribute(text string) string {
	text = XMLEscape(text)
	text = strings.ReplaceAll(text, `"`, "&quot;")
	text = strings.ReplaceAll(text, "'", "&apos;")
	return text
}
