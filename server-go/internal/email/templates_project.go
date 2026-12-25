package email

import (
	"strings"
	"unicode"
)

// projectNameRunes is the longest project name a mail carries.
const projectNameRunes = 40

// PlainProjectName is a project's name as our mail shows it: letters, digits,
// spaces, "-" and "_", and short.
func PlainProjectName(name string) string {
	plain := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			return r
		}
		return ' '
	}, name)
	short := []rune(strings.Join(strings.Fields(plain), " "))
	if len(short) > projectNameRunes {
		short = short[:projectNameRunes]
	}
	return strings.TrimSpace(string(short))
}

// ForProject names a verification or password-reset mail for the project it is
// sent for, in the sender and the subject.
func ForProject(msg Message, project string) Message {
	msg.FromName = senderName(project)
	if project != "" {
		msg.Subject += " for " + project
	}
	return msg
}
