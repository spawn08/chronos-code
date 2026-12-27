package tui

import (
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/spawn08/chronos-code/internal/browser"
)

// HTML previews are a text projection, not a browser: nothing is executed,
// loaded, or fetched. Only explicit clicks can open a visible link target.
func renderDocumentHTML(text string, width int) string {
	root, err := html.Parse(strings.NewReader(text))
	if err != nil {
		return wrapTranscriptText(text, width)
	}
	var h htmlPreview
	h.render(root, false, false)
	return wrapTranscriptText(strings.TrimRight(h.out.String(), "\n"), width)
}

type htmlPreview struct {
	out    strings.Builder
	breaks int
	space  bool
}

func (h *htmlPreview) newline(n int) {
	h.breaks = max(h.breaks, n)
	h.space = false
}

func (h *htmlPreview) write(text string) {
	if text == "" {
		return
	}
	if h.out.Len() > 0 {
		if h.breaks > 0 {
			h.out.WriteString(strings.Repeat("\n", h.breaks))
		} else if h.space {
			h.out.WriteByte(' ')
		}
	}
	h.breaks, h.space = 0, false
	h.out.WriteString(text)
}

func (h *htmlPreview) render(n *html.Node, pre, heading bool) {
	if n.Type == html.TextNode {
		text := cleanDocumentText(n.Data)
		if pre {
			h.write(strings.ReplaceAll(text, "\t", "    "))
		} else {
			h.space = h.space || strings.TrimLeftFunc(text, unicode.IsSpace) != text
			words := strings.Join(strings.Fields(text), " ")
			if heading && words != "" {
				words = styleHeader.Render(words)
			}
			h.write(words)
			h.space = h.space || strings.TrimRightFunc(text, unicode.IsSpace) != text
		}
		return
	}
	if n.Type != html.DocumentNode && n.Type != html.ElementNode {
		return
	}
	var href, alt string
	for _, a := range n.Attr {
		switch a.Key {
		case "hidden":
			return
		case "href":
			href = a.Val
		case "alt":
			alt = a.Val
		}
	}
	block := 0
	switch n.DataAtom {
	case atom.Head, atom.Script, atom.Style, atom.Template, atom.Iframe, atom.Object, atom.Svg:
		return
	case atom.Br:
		h.newline(1)
		return
	case atom.Hr:
		h.newline(1)
		h.write("───")
		h.newline(1)
		return
	case atom.Img:
		h.write(strings.Join(strings.Fields(cleanDocumentText(alt)), " "))
		return
	case atom.P, atom.Div, atom.Section, atom.Article, atom.Blockquote, atom.Ul, atom.Ol:
		block = 2
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		block, heading = 2, true
	case atom.Pre:
		block, pre = 2, true
	case atom.Tr, atom.Li:
		block = 1
	}
	if block > 0 {
		h.newline(block)
	}
	if n.DataAtom == atom.Li {
		h.write("•")
		h.space = true
	}
	if n.DataAtom == atom.Td || n.DataAtom == atom.Th {
		if n.PrevSibling != nil && (n.PrevSibling.DataAtom == atom.Td || n.PrevSibling.DataAtom == atom.Th) {
			h.space = true
			h.write("│")
			h.space = true
		}
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		h.render(child, pre, heading)
	}
	if n.DataAtom == atom.A && len(href) <= 4096 && (browser.WebURL(href) ||
		(!strings.HasPrefix(href, "//") && !strings.ContainsAny(href, `\<>`) && documentTarget(href))) {
		h.space = true
		h.write(documentLinkStyle.Render("‹" + href + "›"))
	}
	if block > 0 {
		h.newline(block)
	}
}
