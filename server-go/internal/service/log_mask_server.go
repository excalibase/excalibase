package service

import (
	"regexp"
	"slices"
	"strings"
)

var (
	// serverFile is a file or socket of the database server's own installation.
	serverFile = regexp.MustCompile(`(^|[\s"'=(])(?:/var/lib/(?:postgresql|mysql[a-z-]*)|/(?:var/)?run/(?:postgresql|mysqld[a-z.]*)` +
		`|/usr/(?:lib|share|local)/(?:postgresql|mysql[a-z-]*)|/etc/(?:postgresql|mysql[a-z-]*|excalibase|my\.cnf)` +
		`|/tmp/mysql[a-z]*\.sock(?:\.lock)?)\b(?:/(?:[^\s"':,;]*[^\s"':,;.])?)?`)
	// serverRule quotes the access rule a refused connection matched, and the file that holds it.
	serverRule = regexp.MustCompile(`Connection matched [^\n]*?line \d+: "[^\n]*"`)
	// customerWriting starts what the customer wrote: a statement, its values, a row's values or their own notice.
	customerWriting = regexp.MustCompile(`STATEMENT:|QUERY:|AUDIT: |NOTICE:|\b[Ss]tatement: |\bSQL statement "` +
		`|\b(?:parse|bind|execute|execute fetch from) [^\s:]*: |\b[Pp]arameters: |\bKey \(|Failing row contains`)
	// ownDetails are how the platform's own DETAIL or CONTEXT reads; any other may quote the customer.
	ownDetails = []string{"Connection matched", "a platform command", "the platform's archive command failed"}
)

// serverPatterns are the names, logins, admin port and addresses of a MySQL cluster, and the settings and clients the
// Postgres operator keeps in a database.
var serverPatterns = []struct {
	pattern *regexp.Regexp
	replace string
}{
	{regexp.MustCompile(`\bmoco-[a-z0-9]+(?:-[a-z0-9]+)*-mysql(?:-(?:\d+|primary|replica))?\b`), "[database instance]"},
	{regexp.MustCompile(`'moco-(?:admin|agent|backup|clone-donor|exporter|readonly|repl|writable)'`), "'[platform role]'"},
	{regexp.MustCompile(`\bport: 33062\b`), "port: [internal port]"},
	{regexp.MustCompile(`"cnpg\.[a-z0-9_]+" changed to "[^"]*"`), `"[platform setting]" changed to "[hidden]"`},
	{regexp.MustCompile(`\bcnpg[._][a-z0-9_]+\b`), "[platform setting]"},
	{regexp.MustCompile(`(resolves to '|on IP: ')` + privateAddress), "${1}" + addressMark},
}

// customerStart is where the customer's writing starts in a line, or its length when the line has none.
func customerStart(line string) int {
	end := len(line)
	if found := customerWriting.FindStringIndex(line); found != nil {
		end = found[0]
	}
	for _, label := range entryLabel.FindAllStringIndex(line[:end], -1) {
		said := line[label[1]:]
		ours := func(start string) bool { return strings.HasPrefix(said, start) }
		if !strings.HasPrefix(line[label[0]:], "STATEMENT") && !slices.ContainsFunc(ownDetails, ours) {
			return label[0]
		}
	}
	return end
}

// hideServerWords masks the database server's names and files in its own words only. What the customer wrote stays
// as written; a line that starts with a tab carries on an entry, most often their statement, and is left whole.
func hideServerWords(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "\t") {
			continue
		}
		end := customerStart(line)
		head := line[:end]
		for _, step := range serverPatterns {
			head = step.pattern.ReplaceAllString(head, step.replace)
		}
		head = serverRule.ReplaceAllString(head, "Connection matched a server rule")
		lines[i] = serverFile.ReplaceAllString(head, "${1}[server file]") + line[end:]
	}
	return strings.Join(lines, "\n")
}
