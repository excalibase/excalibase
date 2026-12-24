package advisors

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const anonRole = "anon"

// The keys of a permission definition that hold its row expressions.
const (
	filterKey = "filter"
	checkKey  = "check"
)

// ownerFilterExample is the shape of a filter that limits rows to their owner.
const ownerFilterExample = `{"owner_id":{"_eq":"X-Excalibase-User-Id"}}`

// permissionFindings reads the project's API permissions (ADR 0036). A table
// with no permission is unreachable, so the risk is a permission that reaches
// every row for anyone, or one the engine drops.
func permissionFindings(doc *domain.PermissionDocument) []Finding {
	if doc == nil {
		return nil
	}
	var findings []Finding
	for _, entry := range doc.Tables {
		if entry.Role == anonRole {
			findings = append(findings, anonFindings(entry)...)
		} else {
			findings = append(findings, everyRowFindings(entry)...)
		}
		if f, ok := writeWithoutSelect(entry); ok {
			findings = append(findings, f)
		}
	}
	return findings
}

func anonFindings(entry domain.TablePermissions) []Finding {
	var findings []Finding
	selected := openRows(anonRole, entry.Select, filterKey)
	selectOpen := selected >= reachValued
	if selectOpen {
		findings = append(findings, anonFinding(entry.Table, domain.PermissionSelect, LevelWarning,
			"Anyone, with no sign-in or key, can read "+rowsOf(selected)+" of "+entry.Table+": anon's select permission filters nothing out.",
			"Expected for public data such as a product catalogue. Otherwise give anon's select permission a filter, "+
				"or remove it and grant select to the user role with a filter such as "+ownerFilterExample+"."))
	}
	if openInsert(anonRole, entry.Insert) >= reachValued {
		findings = append(findings, anonFinding(entry.Table, domain.PermissionInsert, LevelInfo,
			"Anyone, with no sign-in or key, can add rows to "+entry.Table+": anon's insert permission has no check.",
			"Expected for a public form. Otherwise add a check that new rows must pass, or a column preset, to anon's insert permission."))
	}
	// An update or delete reaches only rows the select filter also reaches.
	for _, write := range []struct {
		op         string
		definition json.RawMessage
		verb       string
	}{
		{domain.PermissionUpdate, entry.Update, "change"},
		{domain.PermissionDelete, entry.Delete, "delete"},
	} {
		written := min(selected, openRows(anonRole, write.definition, filterKey))
		if write.definition != nil && written >= reachValued {
			findings = append(findings, anonFinding(entry.Table, write.op, LevelError,
				fmt.Sprintf("Anyone, with no sign-in or key, can %s %s of %s: anon's %s and select permissions filter nothing out.",
					write.verb, rowsOf(written), entry.Table, write.op),
				fmt.Sprintf("Remove anon's %s permission, or grant it to the user role with a filter such as %s.", write.op, ownerFilterExample)))
		}
	}
	return findings
}

func anonFinding(table, op, level, message, hint string) Finding {
	return Finding{
		Check: CheckAnonUnfiltered, Category: CategorySecurity, Level: level, Object: table,
		Role: anonRole, Operation: op, Message: message, FixHint: hint,
	}
}

// writeWithoutSelect reports a role that may write a table it cannot read.
// Update and delete need select, so the engine drops them; insert alone is a
// write-only table, which a contact form wants and most tables do not.
func writeWithoutSelect(entry domain.TablePermissions) (Finding, bool) {
	if entry.Select != nil {
		return Finding{}, false
	}
	var dropped []string
	if entry.Update != nil {
		dropped = append(dropped, domain.PermissionUpdate)
	}
	if entry.Delete != nil {
		dropped = append(dropped, domain.PermissionDelete)
	}
	f := Finding{Check: CheckWriteWithoutSelect, Category: CategorySecurity, Object: entry.Table, Role: entry.Role}
	switch {
	case len(dropped) > 0:
		ops := strings.Join(dropped, " and ")
		f.Level, f.Operation = LevelWarning, strings.Join(dropped, ",")
		f.Message = fmt.Sprintf("%s has %s permission on %s but no select permission, so the engine ignores it: %s cannot %s any row.",
			entry.Role, ops, entry.Table, entry.Role, ops)
		f.FixHint = fmt.Sprintf("Add a select permission for %s on %s (its filter also limits which rows the %s reaches), or remove the %s permission.",
			entry.Role, entry.Table, ops, ops)
		return f, true
	case entry.Insert != nil:
		f.Level, f.Operation = LevelInfo, domain.PermissionInsert
		f.Message = fmt.Sprintf("%s may insert into %s but not read it: the table is write-only for %s, and an insert answers a count, never the row.",
			entry.Role, entry.Table, entry.Role)
		f.FixHint = fmt.Sprintf("Expected for a form. If %s should read back what it writes, add a select permission whose filter matches those rows.", entry.Role)
		return f, true
	}
	return Finding{}, false
}

// openRows is what a rule's row expression matches; no rule reaches nothing.
func openRows(role string, definition json.RawMessage, key string) reach {
	if definition == nil {
		return reachNone
	}
	return everyRowFor(role, field(definition, key))
}

// openInsert is openRows for an insert's check. A preset from the caller's session ties each new row to the
// caller, whatever the check says.
func openInsert(role string, definition json.RawMessage) reach {
	var presets map[string]any
	// A definition with no presets, or unreadable ones, ties the row to nobody.
	_ = json.Unmarshal(field(definition, "set"), &presets)
	for _, value := range presets {
		text, _ := value.(string)
		if name := strings.ToLower(text); strings.HasPrefix(name, sessionPrefix) && name != sessionRole && name != sessionProjectID {
			return reachSome
		}
	}
	return openRows(role, definition, checkKey)
}

func rowsOf(matched reach) string {
	if matched == reachValued {
		return "every row that has a value in the matched column (a pattern of only % skips NULL)"
	}
	return "every row"
}

// writableColumns names what an insert may set.
func writableColumns(definition json.RawMessage) string {
	var columns []string
	if json.Unmarshal(field(definition, "columns"), &columns) != nil {
		return "any column"
	}
	if len(columns) == 0 {
		return "no column of its own"
	}
	return "the columns " + strings.Join(columns, ", ")
}

// everyRowFindings lists a signed-in role's rules that match every row. That is often meant, so it is said, not
// refused. An update or delete reaches only the rows the select filter reaches.
func everyRowFindings(entry domain.TablePermissions) []Finding {
	selected := openRows(entry.Role, entry.Select, filterKey)
	hint := "Expected for data every " + entry.Role + " may reach. Otherwise limit the rows with a filter such as " + ownerFilterExample + "."
	var findings []Finding
	add := func(op, level, message, fix string, matched reach) {
		if matched < reachValued {
			return
		}
		findings = append(findings, Finding{
			Check: CheckEveryRow, Category: CategorySecurity, Level: level, Object: entry.Table,
			Role: entry.Role, Operation: op, Message: message, FixHint: fix,
		})
	}
	add(domain.PermissionSelect, LevelInfo,
		fmt.Sprintf("%s can read %s of %s: the select filter filters nothing out.", entry.Role, rowsOf(selected), entry.Table), hint, selected)
	inserted := openInsert(entry.Role, entry.Insert)
	add(domain.PermissionInsert, LevelInfo,
		fmt.Sprintf("%s can add rows to %s with any values in %s: the insert check accepts %s.", entry.Role, entry.Table, writableColumns(entry.Insert), rowsOf(inserted)),
		`Expected when every `+entry.Role+` may add rows. Otherwise add a check new rows must pass, or preset the owner column from the session, such as "set":{"owner_id":"X-Excalibase-User-Id"}.`, inserted)
	for _, write := range []struct {
		op, verb   string
		definition json.RawMessage
	}{{domain.PermissionUpdate, "change", entry.Update}, {domain.PermissionDelete, "delete", entry.Delete}} {
		matched := min(selected, openRows(entry.Role, write.definition, filterKey))
		add(write.op, LevelWarning,
			fmt.Sprintf("%s can %s %s of %s: the %s and select filters filter nothing out.", entry.Role, write.verb, rowsOf(matched), entry.Table, write.op), hint, matched)
	}
	return findings
}

// field is one key of a permission definition; nil when absent.
func field(definition json.RawMessage, key string) json.RawMessage {
	var object map[string]json.RawMessage
	if json.Unmarshal(definition, &object) != nil {
		return nil
	}
	return object[key]
}
