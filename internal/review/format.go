package review

import (
	"fmt"
	"net/url"
	"strings"
)

// Comments are posted in the format of the Pullpo Conventional Comments
// extension the team uses, so they look like hand-written ones and the
// extension recognises (and can re-edit) them.

// Colours of the extension (src/content/badges.js), so our badges look
// identical to the ones teammates insert by hand.
var (
	labelColors = map[string]string{
		"praise":     "28A745",
		"nitpick":    "F59E0B",
		"suggestion": "3B82F6",
		"todo":       "E879F9",
		"issue":      "EF4444",
		"question":   "8B5CF6",
		"thought":    "6B7280",
		"chore":      "F97316",
	}
	decorationColors = map[string]string{
		"non-blocking": "9CA3AF",
		"blocking":     "374151",
		"if-minor":     "14B8A6",
	}
)

// defaultLabelColor is used for labels the extension doesn't know.
const defaultLabelColor = "6B7280"

// LabelColor is the badge colour of a label, as a hex code without "#".
func LabelColor(label string) string {
	if color, ok := labelColors[label]; ok {
		return color
	}
	return defaultLabelColor
}

// RenderComment formats a comment the way the extension does:
//
//	badge: [![issue(blocking)](https://img.shields.io/badge/...)](https://pullpo.io/cc?l=issue&d=blocking) \nsubject
//	plain: issue(blocking): subject
//
// followed by a blank line and the discussion.
func RenderComment(c Comment, plain bool) string {
	var body string
	if plain {
		prefix := c.Label
		if c.Decoration != "" {
			prefix += "(" + c.Decoration + ")"
		}
		body = prefix + ": " + c.Subject
	} else {
		body = badge(c.Label, c.Decoration) + "\n" + c.Subject
	}
	if strings.TrimSpace(c.Discussion) != "" {
		body += "\n\n" + c.Discussion
	}
	return body
}

// badge returns the markdown of a shields.io badge that links to the extension.
func badge(label, decoration string) string {
	// shields.io reads "-" and "_" as separators, so literal ones are doubled.
	escape := func(s string) string {
		s = strings.ReplaceAll(s, "-", "--")
		s = strings.ReplaceAll(s, "_", "__")
		return url.PathEscape(s)
	}
	color := LabelColor(label)

	alt := label
	img := fmt.Sprintf("https://img.shields.io/badge/%s-%s", escape(label), color)
	link := "https://pullpo.io/cc?l=" + url.QueryEscape(label)
	if decoration != "" {
		alt += "(" + decoration + ")"
		img = fmt.Sprintf("https://img.shields.io/badge/%s-%s-%s?labelColor=%s",
			escape(label), escape(decoration), decorationColors[decoration], color)
		link += "&d=" + url.QueryEscape(decoration)
	}
	return fmt.Sprintf("[![%s](%s)](%s) ", alt, img, link)
}
