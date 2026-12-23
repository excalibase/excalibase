package helpdocs

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/helpbot"
)

// Built in two parts, so no scanner reads the test as a leaked key.
var demoKey = "esk_pub_" + "live_" + strings.Repeat("a", 24)

const page = `<html><body><main><nav><a>Breadcrumb</a></nav><aside><p>Sidebar</p></aside><div>
<h1>Made-up page</h1><p>An intro with a <code>word</code>.</p>
<h2>Set up</h2><pre><code>KEY=%KEY%
PROJECT=proj-abcde12345
</code></pre><ul><li>first</li></ul>
<h3>Limits</h3><table><tr><th>Name</th><th>Value</th></tr></table><button>Copy</button>
</div></main></body></html>`

// serve answers a site map of two docs pages and one other page.
func serve(t *testing.T, pages map[string]string) string {
	t.Helper()
	var address string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sitemap.xml" {
			_, _ = io.WriteString(w, `<urlset><url><loc>`+address+`/pricing/</loc></url>`)
			for path := range pages {
				_, _ = io.WriteString(w, `<url><loc>`+address+path+`</loc></url>`)
			}
			_, _ = io.WriteString(w, `</urlset>`)
			return
		}
		body, ok := pages[r.URL.Path]
		if !ok || body == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	address = server.URL
	return address
}

func TestFetchCutsPagesIntoSectionsWithoutDemoValues(t *testing.T) {
	address := serve(t, map[string]string{"/docs/a/": strings.Replace(page, "%KEY%", demoKey, 1)})
	got, err := Fetch(context.Background(), http.DefaultClient, Site{URL: address, MinPages: 1})
	if err != nil {
		t.Fatal(err)
	}
	url := address + "/docs/a/"
	want := []helpbot.Section{
		{Title: "Made-up page", URL: url, Text: "An intro with a word."},
		{Title: "Made-up page", Heading: "Set up", URL: url, Text: "```\nKEY=YOUR_API_KEY\nPROJECT=YOUR_PROJECT_ID\n```\n- first"},
		{Title: "Made-up page", Heading: "Limits", URL: url, Text: "Name | Value"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d sections: %+v", len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("section %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestFetchSplitsALongSection(t *testing.T) {
	long := "<main><div><h1>T</h1>" + strings.Repeat("<p>"+strings.Repeat("word ", 100)+"</p>", 12) + "</div></main>"
	got, err := Fetch(context.Background(), http.DefaultClient, Site{URL: serve(t, map[string]string{"/docs/a/": long}), MinPages: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) < 3 {
		t.Fatalf("got %d pieces", len(got))
	}
	for _, s := range got {
		if len(s.Text) > maxSectionBytes {
			t.Errorf("a piece of %d bytes", len(s.Text))
		}
	}
}

func TestFetchRefusesAPartialCopy(t *testing.T) {
	good := "<main><div><h1>T</h1><p>text</p></div></main>"
	cases := map[string]struct {
		pages map[string]string
		min   int
	}{
		"too few pages":     {map[string]string{"/docs/a/": good}, 2},
		"a missing page":    {map[string]string{"/docs/a/": good, "/docs/b/": ""}, 1},
		"a page unreadable": {map[string]string{"/docs/a/": "<main><div>loading</div></main>"}, 1},
		"an empty page":     {map[string]string{"/docs/a/": "<main><div><h1>T</h1></div></main>"}, 1},
	}
	for name, c := range cases {
		if got, err := Fetch(context.Background(), http.DefaultClient, Site{URL: serve(t, c.pages), MinPages: c.min}); err == nil {
			t.Errorf("%s: accepted %d sections", name, len(got))
		}
	}
	if _, err := Fetch(context.Background(), http.DefaultClient, Site{URL: serve(t, nil) + "/absent"}); err == nil {
		t.Error("a missing site map was accepted")
	}
}

// The reader only ever talks to the docs site, and takes no more than its limits.
func TestFetchKeepsToItsHostAndLimits(t *testing.T) {
	good := "<main><div><h1>T</h1><p>text</p></div></main>"
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, good)
	}))
	t.Cleanup(elsewhere.Close)
	redirect := httptest.NewServer(nil)
	t.Cleanup(redirect.Close)
	redirect.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sitemap.xml" {
			_, _ = io.WriteString(w, `<urlset><url><loc>`+redirect.URL+`/docs/a/</loc></url></urlset>`)
			return
		}
		http.Redirect(w, r, elsewhere.URL+"/docs/a/", http.StatusFound)
	})
	many := map[string]string{}
	for i := range maxPages + 1 {
		many["/docs/"+strconv.Itoa(i)+"/"] = good
	}
	for name, address := range map[string]string{
		"a redirect to another host": redirect.URL,
		"an oversized page":          serve(t, map[string]string{"/docs/a/": good + strings.Repeat(" ", maxPageBytes)}),
		"too many pages":             serve(t, many),
	} {
		if got, err := Fetch(context.Background(), NewClient(), Site{URL: address, MinPages: 1}); err == nil {
			t.Errorf("%s: accepted %d sections", name, len(got))
		}
	}
}

// The docs are never read over a downgraded connection.
func TestNewClientRefusesARedirectToPlainHTTP(t *testing.T) {
	check := NewClient().CheckRedirect
	from, err := http.NewRequest(http.MethodGet, "https://excalibase.io/docs/a/", nil)
	if err != nil {
		t.Fatal(err)
	}
	for target, allowed := range map[string]bool{
		"https://excalibase.io/docs/b/": true,
		"http://excalibase.io/docs/b/":  false,
		"https://elsewhere.test/docs/":  false,
	} {
		to, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := check(to, []*http.Request{from}) == nil; got != allowed {
			t.Errorf("%s: followed=%t, want %t", target, got, allowed)
		}
	}
}
