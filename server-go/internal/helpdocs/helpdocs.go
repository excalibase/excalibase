// Package helpdocs reads the published docs site into the sections the help
// assistant answers from. The server runs it while the assistant is on.
package helpdocs

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/helpbot"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// PublicSite is the only site the server reads docs from.
const PublicSite = "https://excalibase.io"

const (
	requestTimeout  = 20 * time.Second
	maxPages        = 200
	maxSectionBytes = 2500
	maxPageBytes    = 4 << 20
	userAgent       = "excalibase-helpdocs"
)

// The docs print the public demo project's id and publishable key; the assistant
// must not hand them to a customer as their own.
var demoValues = []struct {
	pattern     *regexp.Regexp
	placeholder string
}{
	{regexp.MustCompile(`esk_[A-Za-z0-9_\-]{12,}`), "YOUR_API_KEY"},
	{regexp.MustCompile(`\bproj-[a-z0-9]{10}\b`), "YOUR_PROJECT_ID"},
}

// NewClient makes requests that are bounded in time and never leave the host they were sent to.
func NewClient() *http.Client {
	return &http.Client{
		Timeout: requestTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme || len(via) > 3 {
				return errors.New("redirect refused: " + req.URL.Redacted())
			}
			return nil
		},
	}
}

// Site says where the docs are and how many pages make a believable copy.
type Site struct {
	// URL is the site's address, without a trailing slash.
	URL      string
	MinPages int
}

// Fetch reads every docs page the site map lists. It fails rather than return a
// partial copy: a page that is missing or has no text fails the whole read.
func Fetch(ctx context.Context, client *http.Client, site Site) ([]helpbot.Section, error) {
	pages, err := docsPages(ctx, client, site.URL)
	if err != nil {
		return nil, err
	}
	if len(pages) < site.MinPages {
		return nil, fmt.Errorf("the site map lists %d docs pages, want at least %d", len(pages), site.MinPages)
	}
	if len(pages) > maxPages {
		return nil, fmt.Errorf("the site map lists %d docs pages, more than %d", len(pages), maxPages)
	}
	var sections []helpbot.Section
	for _, page := range pages {
		body, err := get(ctx, client, page)
		if err != nil {
			return nil, err
		}
		found, err := pageSections(page, body)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", page, err)
		}
		sections = append(sections, found...)
	}
	return sections, nil
}

func get(ctx context.Context, client *http.Client, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: status %d", address, res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxPageBytes+1))
	if err == nil && len(body) > maxPageBytes {
		err = fmt.Errorf("%s: larger than %d bytes", address, maxPageBytes)
	}
	return body, err
}

func docsPages(ctx context.Context, client *http.Client, site string) ([]string, error) {
	raw, err := get(ctx, client, site+"/sitemap.xml")
	if err != nil {
		return nil, err
	}
	var siteMap struct {
		Locations []string `xml:"url>loc"`
	}
	if err := xml.Unmarshal(raw, &siteMap); err != nil {
		return nil, fmt.Errorf("read the site map: %w", err)
	}
	var pages []string
	for _, location := range siteMap.Locations {
		if strings.HasPrefix(location, site+"/docs/") {
			pages = append(pages, location)
		}
	}
	return pages, nil
}

// pageSections cuts the article (what stands beside the page's first heading) at its h2 and h3.
func pageSections(address string, body []byte) ([]helpbot.Section, error) {
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	title := find(find(doc, atom.Main), atom.H1)
	if title == nil {
		return nil, errors.New("no heading in the page body")
	}
	page := &pageText{url: address, title: inlineText(title)}
	for node := title.Parent.FirstChild; node != nil; node = node.NextSibling {
		if node != title {
			page.add(node)
		}
	}
	page.flush()
	if len(page.sections) == 0 {
		return nil, errors.New("no text in the page")
	}
	return page.sections, nil
}

type pageText struct {
	url, title, heading string
	blocks              []string
	sections            []helpbot.Section
}

func (p *pageText) add(node *html.Node) {
	if node.Type == html.TextNode {
		p.block(clean(node.Data))
		return
	}
	switch node.DataAtom {
	case atom.Nav, atom.Aside, atom.Button, atom.Svg, atom.Script, atom.Style:
	case atom.H2, atom.H3:
		p.flush()
		p.heading = inlineText(node)
	case atom.Pre:
		p.block("```\n" + strings.TrimRight(rawText(node), "\n") + "\n```")
	case atom.P, atom.H4:
		p.block(inlineText(node))
	case atom.Li:
		p.block("- " + inlineText(node))
	case atom.Tr:
		p.block(row(node))
	default:
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			p.add(child)
		}
	}
}

func (p *pageText) block(text string) {
	if text != "" {
		p.blocks = append(p.blocks, text)
	}
}

// flush closes the current section, in pieces no longer than maxSectionBytes.
func (p *pageText) flush() {
	text := strings.Join(p.blocks, "\n")
	p.blocks = nil
	for _, value := range demoValues {
		text = value.pattern.ReplaceAllString(text, value.placeholder)
	}
	for _, piece := range pieces(text) {
		p.sections = append(p.sections, helpbot.Section{Title: p.title, Heading: p.heading, URL: p.url, Text: piece})
	}
}

// pieces cuts a long text at line ends.
func pieces(text string) []string {
	var out []string
	current := ""
	for _, line := range strings.SplitAfter(text, "\n") {
		if current != "" && len(current)+len(line) > maxSectionBytes {
			out = append(out, strings.TrimSpace(current))
			current = ""
		}
		current += line
	}
	if rest := strings.TrimSpace(current); rest != "" {
		out = append(out, rest)
	}
	return out
}

func find(node *html.Node, tag atom.Atom) *html.Node {
	if node == nil || node.DataAtom == tag {
		return node
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if found := find(child, tag); found != nil {
			return found
		}
	}
	return nil
}

func rawText(node *html.Node) string {
	if node.Type == html.TextNode {
		return node.Data
	}
	var out strings.Builder
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		out.WriteString(rawText(child))
	}
	return out.String()
}

func clean(text string) string { return strings.Join(strings.Fields(text), " ") }

func inlineText(node *html.Node) string { return clean(rawText(node)) }

func row(node *html.Node) string {
	var cells []string
	for cell := node.FirstChild; cell != nil; cell = cell.NextSibling {
		if cell.Type == html.ElementNode {
			cells = append(cells, inlineText(cell))
		}
	}
	return strings.Join(cells, " | ")
}
