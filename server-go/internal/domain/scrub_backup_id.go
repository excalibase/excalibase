package domain

import (
	"regexp"
	"strconv"
	"strings"
)

// backupID is a backup id that carries a project's id, as the backup list shows
// it: a CNPG backup (manual or scheduled) or a manual MOCO backup Job.
var backupID = regexp.MustCompile(`moco-backup-[a-z0-9-]+-manual-\d{14}|[a-z0-9][a-z0-9-]*-backup-(?:\d{8}-\d{6}|\d{14})`)

// keepBackupIDs takes the backup ids out of text, so that scrubbing leaves the
// copy a customer is told to restore as the restore route takes it (EXC-1280).
// restore puts them back. An id that is only part of a longer name (a pod, a
// host, a path) stays in the text and is scrubbed with it.
func keepBackupIDs(text string) (kept string, restore func(string) string) {
	var out strings.Builder
	var back []string
	end := 0
	for _, found := range backupID.FindAllStringIndex(text, -1) {
		if !standsAlone(text, found[0], found[1]) {
			continue
		}
		mark := "\x00" + strconv.Itoa(len(back)/2) + "\x00"
		back = append(back, mark, text[found[0]:found[1]])
		out.WriteString(text[end:found[0]] + mark)
		end = found[1]
	}
	out.WriteString(text[end:])
	return out.String(), strings.NewReplacer(back...).Replace
}

// standsAlone is whether text[start:end] is a whole word; a dot after it may
// end the sentence but not join it to another label.
func standsAlone(text string, start, end int) bool {
	if start > 0 && (isNameByte(text[start-1]) || strings.IndexByte("./", text[start-1]) >= 0) {
		return false
	}
	if end == len(text) {
		return true
	}
	if text[end] == '.' {
		return end+1 == len(text) || !isNameByte(text[end+1])
	}
	return !isNameByte(text[end]) && text[end] != '/'
}

func isNameByte(b byte) bool {
	return b == '-' || b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
