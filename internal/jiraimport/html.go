package jiraimport

import (
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// attachmentPath matches Jira attachment and thumbnail URLs and captures the attachment id:
// /secure/attachment/123/a.png, /secure/thumbnail/123/_thumb_.png, /rest/api/3/attachment/content/123.
var attachmentPath = regexp.MustCompile(`/(?:secure/(?:attachment|thumbnail)|attachment/(?:content|thumbnail))/(\d+)`)

// browsePath matches a Jira issue link such as /browse/ENG-42 and captures the key.
var browsePath = regexp.MustCompile(`^/browse/([A-Z][A-Z0-9_]*-\d+)/?$`)

// keptAttrs are the attributes left on imported HTML; Jira's classes, styles and
// data attributes mean nothing in Bureaucat's editor.
var keptAttrs = map[string]bool{"href": true, "src": true, "alt": true, "title": true, "colspan": true, "rowspan": true, "start": true}

// droppedElements are removed with their content.
var droppedElements = map[atom.Atom]bool{atom.Script: true, atom.Style: true, atom.Iframe: true, atom.Object: true, atom.Embed: true, atom.Link: true, atom.Meta: true}

// htmlRewriter turns Jira's rendered HTML into HTML that Bureaucat stores and renders:
// attachment links point at imported uploads, issue links at imported tasks, and
// user mentions become plain text.
type htmlRewriter struct {
	siteURL *url.URL
	// attachmentURL returns the Bureaucat URL of an imported Jira attachment.
	attachmentURL func(jiraID string) (string, bool)
	// taskURL returns the Bureaucat path of an imported issue key.
	taskURL func(key string) (string, bool)
}

// Rewrite returns the cleaned HTML, or "" for empty input. The result always starts
// with a tag, which is how Bureaucat tells stored HTML from legacy markdown.
func (r *htmlRewriter) Rewrite(src string) string {
	if strings.TrimSpace(src) == "" {
		return ""
	}
	body := &html.Node{Type: html.ElementNode, DataAtom: atom.Body, Data: "body"}
	nodes, err := html.ParseFragment(strings.NewReader(src), body)
	if err != nil {
		return "<p>" + html.EscapeString(src) + "</p>"
	}
	for _, n := range nodes {
		body.AppendChild(n)
	}
	r.walk(body)

	var sb strings.Builder
	for c := body.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&sb, c); err != nil {
			return "<p>" + html.EscapeString(textContent(body)) + "</p>"
		}
	}
	out := strings.TrimSpace(sb.String())
	if out == "" {
		return ""
	}
	if !strings.HasPrefix(out, "<") {
		out = "<p>" + out + "</p>"
	}
	return out
}

func (r *htmlRewriter) walk(parent *html.Node) {
	for c := parent.FirstChild; c != nil; {
		next := c.NextSibling
		r.visit(c)
		c = next
	}
}

func (r *htmlRewriter) visit(n *html.Node) {
	switch n.Type {
	case html.CommentNode:
		n.Parent.RemoveChild(n)
		return
	case html.ElementNode:
	default:
		return
	}
	if droppedElements[n.DataAtom] {
		n.Parent.RemoveChild(n)
		return
	}

	switch n.DataAtom {
	case atom.A:
		href := attr(n, "href")
		if isMention(n, href) {
			replaceWithText(n, "@"+strings.TrimPrefix(strings.TrimSpace(textContent(n)), "@"))
			return
		}
		keepAttrs(n)
		if href != "" {
			setAttr(n, "href", r.rewriteURL(href))
		}
	case atom.Img:
		alt := attr(n, "alt")
		if strings.Contains(attr(n, "class"), "emoticon") {
			replaceWithText(n, alt)
			return
		}
		src, ok := r.imageURL(attr(n, "src"))
		if !ok {
			replaceWithText(n, "["+firstNonEmpty(alt, "image")+"]")
			return
		}
		keepAttrs(n)
		setAttr(n, "src", src)
	default:
		keepAttrs(n)
	}
	r.walk(n)
}

// rewriteURL maps Jira links to their Bureaucat equivalents and makes other site links absolute.
func (r *htmlRewriter) rewriteURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	if u.Host != "" && !strings.EqualFold(u.Host, r.siteURL.Host) {
		return raw
	}
	if m := attachmentPath.FindStringSubmatch(u.Path); m != nil {
		if dst, ok := r.attachmentURL(m[1]); ok {
			return dst
		}
	}
	if m := browsePath.FindStringSubmatch(u.Path); m != nil {
		if dst, ok := r.taskURL(m[1]); ok {
			return dst
		}
	}
	if u.Host == "" && strings.HasPrefix(u.Path, "/") {
		return r.siteURL.ResolveReference(u).String()
	}
	return raw
}

// imageURL returns where an image should load from. Jira-hosted images other than
// imported attachments would need a Jira login, so they are reported as not available.
func (r *htmlRewriter) imageURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || raw == "" {
		return "", false
	}
	onSite := u.Host == "" || strings.EqualFold(u.Host, r.siteURL.Host)
	if m := attachmentPath.FindStringSubmatch(u.Path); m != nil && onSite {
		return r.attachmentURL(m[1])
	}
	if onSite {
		return "", false
	}
	return raw, u.Scheme == "https" || u.Scheme == "http"
}

// isMention reports whether a link is a rendered @mention of a Jira user.
func isMention(n *html.Node, href string) bool {
	return strings.Contains(attr(n, "class"), "user-hover") || strings.Contains(href, "ViewProfile.jspa") || attr(n, "data-account-id") != ""
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func setAttr(n *html.Node, key, val string) {
	for i := range n.Attr {
		if n.Attr[i].Key == key {
			n.Attr[i].Val = val
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: val})
}

func keepAttrs(n *html.Node) {
	kept := n.Attr[:0]
	for _, a := range n.Attr {
		if a.Namespace == "" && keptAttrs[a.Key] {
			kept = append(kept, a)
		}
	}
	n.Attr = kept
}

func replaceWithText(n *html.Node, text string) {
	if text != "" {
		n.Parent.InsertBefore(&html.Node{Type: html.TextNode, Data: text}, n)
	}
	n.Parent.RemoveChild(n)
}

func textContent(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var sb strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		sb.WriteString(textContent(c))
	}
	return sb.String()
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
